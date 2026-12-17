package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

var xferPattern = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// stagingFile is where the stream of transfer xfer is kept while it crosses the
// channel in chunks.
func stagingFile(xfer string) (string, error) {
	if !xferPattern.MatchString(xfer) {
		return "", fmt.Errorf("invalid transfer id %q", xfer)
	}
	return filepath.Join(os.TempDir(), "backroom-xfer-"+xfer), nil
}

// runPut stores one chunk of a stream and, on the last chunk, unpacks the
// whole stream to req.Path.
func runPut(req Request) error {
	if req.Path == "" {
		return errors.New("put: no path")
	}
	staging, err := stagingFile(req.Xfer)
	if err != nil {
		return err
	}
	flags := os.O_WRONLY | os.O_CREATE
	if req.Offset == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(staging, flags, 0o600) //nolint:gosec // validated token under the temp dir
	if err != nil {
		return err
	}
	_, werr := f.WriteAt(req.Data, req.Offset)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(staging)
		return werr
	}
	if !req.Last {
		return nil
	}
	defer func() { _ = os.Remove(staging) }()
	in, err := os.Open(staging) //nolint:gosec // validated token under the temp dir
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return extractTar(in, req.Path)
}

// runGet packs req.Path on the first chunk (offset 0) and returns the stream
// from req.Offset on, req.Length bytes at a time.
func runGet(req Request) Response {
	resp := Response{ID: req.ID}
	fail := func(err error) Response {
		resp.Error = err.Error()
		return resp
	}
	if req.Path == "" {
		return fail(errors.New("get: no path"))
	}
	staging, err := stagingFile(req.Xfer)
	if err != nil {
		return fail(err)
	}
	if req.Offset == 0 {
		if err := packToFile(staging, req.Path); err != nil {
			_ = os.Remove(staging)
			return fail(err)
		}
	}
	n := req.Length
	if n <= 0 || n > ChunkSize {
		n = ChunkSize
	}
	data, end, err := readStaged(staging, req.Offset, n)
	if err != nil {
		_ = os.Remove(staging)
		return fail(err)
	}
	resp.Data = data
	if end {
		resp.Done = true
		_ = os.Remove(staging)
	}
	return resp
}

// readStaged returns up to n bytes of the staged stream from offset off, and
// whether they reach its end. It closes the file before it returns because
// Windows refuses to delete an open file, and the caller removes it after the
// last chunk.
func readStaged(staging string, off int64, n int) ([]byte, bool, error) {
	f, err := os.Open(staging) //nolint:gosec // validated token under the temp dir
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	read, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	return buf[:read], errors.Is(err, io.EOF), nil
}

func packToFile(staging, src string) error {
	out, err := os.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // validated token under the temp dir
	if err != nil {
		return err
	}
	if err := packTar(out, src, ""); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
