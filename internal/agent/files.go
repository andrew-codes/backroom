package agent

import (
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
)

// put stores one chunk of a stream and, on the last chunk, unpacks the whole
// stream to req.Path.
func (t *transferTable) put(req Request) error {
	if req.Path == "" {
		return errors.New("put: no path")
	}
	staging, err := t.staging(req.Xfer)
	if err != nil {
		return err
	}
	tr, done := t.use(req.Xfer)
	defer done()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.ended {
		return errEnded(req.Xfer)
	}
	if err := putChunk(staging, req); err != nil || req.Last {
		tr.ended = true
		_ = os.Remove(staging)
		return err
	}
	return nil
}

// putChunk writes req's chunk to the staging file and, after the last chunk,
// unpacks it. Only the first chunk creates the file: a later one that finds
// it gone belongs to a transfer the agent dropped, and writing it would stage
// a stream with a hole at its start.
func putChunk(staging string, req Request) error {
	flags := os.O_WRONLY
	if req.Offset == 0 {
		flags |= os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(staging, flags, 0o600) //nolint:gosec // validated token under the temp dir
	if errors.Is(err, fs.ErrNotExist) && req.Offset > 0 {
		return errNotStaged(req.Xfer)
	}
	if err != nil {
		return err
	}
	_, werr := f.WriteAt(req.Data, req.Offset)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil || !req.Last {
		return werr
	}
	in, err := os.Open(staging) //nolint:gosec // validated token under the temp dir
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return extractTar(in, req.Path)
}

// get packs req.Path on the first chunk (offset 0) and returns the stream
// from req.Offset on, req.Length bytes at a time. The last chunk ends the
// transfer unless req.Keep asks to keep it for the host to check.
func (t *transferTable) get(req Request) Response {
	resp := Response{ID: req.ID}
	fail := func(err error) Response {
		resp.Error = err.Error()
		return resp
	}
	if req.Path == "" {
		return fail(errors.New("get: no path"))
	}
	staging, err := t.staging(req.Xfer)
	if err != nil {
		return fail(err)
	}
	tr, done := t.use(req.Xfer)
	defer done()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.ended {
		return fail(errEnded(req.Xfer))
	}
	data, end, err := getChunk(staging, req)
	if err != nil || (end && !req.Keep) {
		tr.ended = true
		_ = os.Remove(staging)
	}
	if err != nil {
		return fail(err)
	}
	resp.Data, resp.Done, resp.Sum = data, end, chunkSum(data)
	return resp
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// chunkSum is the Sum of a get answer: the CRC-32C of data as 8 hex digits.
func chunkSum(data []byte) string {
	return fmt.Sprintf("%08x", crc32.Checksum(data, castagnoli))
}

// getChunk packs the tree into the staging file on the first chunk and reads
// the chunk req asks for.
func getChunk(staging string, req Request) ([]byte, bool, error) {
	if req.Offset == 0 {
		if err := packToFile(staging, req.Path); err != nil {
			return nil, false, err
		}
	}
	n := req.Length
	if n <= 0 || n > ChunkSize {
		n = ChunkSize
	}
	data, end, err := readStaged(staging, req.Offset, n)
	if errors.Is(err, fs.ErrNotExist) && req.Offset > 0 {
		return nil, false, errNotStaged(req.Xfer)
	}
	return data, end, err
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
