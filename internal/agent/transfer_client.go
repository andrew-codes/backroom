package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

func newXfer() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Put copies the file or directory hostPath into the guest at guestPath, with
// the rules of cp: into guestPath when it is an existing directory, else as
// guestPath. The tree is streamed in ChunkSize requests.
func (c Client) Put(ctx context.Context, hostPath, guestPath string) error {
	return c.put(ctx, hostPath, guestPath, "")
}

// PutAs is Put with the copied tree named name instead of after hostPath. With
// an existing guest directory dir it lands at dir/name, so PutAs(host, "/a",
// "b") fills /a/b with the contents of host.
func (c Client) PutAs(ctx context.Context, hostPath, dir, name string) error {
	return c.put(ctx, hostPath, dir, name)
}

func (c Client) put(ctx context.Context, hostPath, guestPath, name string) error {
	if _, err := os.Lstat(hostPath); err != nil {
		return err
	}
	xfer, err := newXfer()
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(packTar(pw, hostPath, name)) }()
	defer func() { _ = pr.Close() }()

	size := c.chunk()
	br := bufio.NewReaderSize(pr, size)
	var offset int64
	for {
		buf := make([]byte, size)
		n, rerr := io.ReadFull(br, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return rerr
		}
		last := rerr != nil
		if !last {
			if _, perr := br.Peek(1); perr != nil {
				if !errors.Is(perr, io.EOF) {
					return perr
				}
				last = true
			}
		}
		req := Request{Op: OpPut, Path: guestPath, Xfer: xfer, Data: buf[:n], Offset: offset, Last: last}
		resp, err := c.do(ctx, req)
		if err != nil {
			return err
		}
		if resp.Error != "" {
			return fmt.Errorf("guest put: %s", resp.Error)
		}
		if last {
			return nil
		}
		offset += int64(n)
	}
}

// Get copies the guest's file or directory guestPath to hostPath, with the
// rules of cp: into hostPath when it is an existing directory, else as hostPath.
func (c Client) Get(ctx context.Context, guestPath, hostPath string) error {
	xfer, err := newXfer()
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() {
		var offset int64
		for {
			resp, err := c.do(ctx, Request{Op: OpGet, Path: guestPath, Xfer: xfer, Offset: offset, Length: ChunkSize})
			if err == nil && resp.Error != "" {
				err = fmt.Errorf("guest get: %s", resp.Error)
			}
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			if _, err := pw.Write(resp.Data); err != nil {
				return // the extractor gave up; its error is the one to report
			}
			if resp.Done {
				_ = pw.Close()
				return
			}
			offset += int64(len(resp.Data))
		}
	}()
	err = extractTar(pr, hostPath)
	_ = pr.CloseWithError(err)
	return err
}

// Mount mounts source on path in the guest.
func (c Client) Mount(ctx context.Context, source, path, fstype, options string, readOnly bool) error {
	resp, err := c.do(ctx, Request{Op: OpMount, Source: source, Path: path, FSType: fstype, Options: options, ReadOnly: readOnly})
	if err != nil {
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("guest mount: %s", resp.Error)
	}
	return nil
}
