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
	"time"
)

// abortGrace is how long a client that stopped a transfer early waits for the
// agent to answer its abort. It is a variable so tests can shorten it.
var abortGrace = 10 * time.Second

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

	// staged is set while the agent may hold a staging file of this transfer
	// that only an abort removes: from the first chunk sent until the agent
	// ends the transfer itself.
	staged := false
	defer func() {
		if staged {
			c.abort(ctx, xfer)
		}
	}()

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
		staged = true
		resp, err := c.do(ctx, req)
		if err != nil {
			return err
		}
		if resp.Error != "" {
			staged = false // a failed chunk removes the staging file
			return fmt.Errorf("guest put: %s", resp.Error)
		}
		if last {
			staged = false
			return nil
		}
		offset += int64(n)
	}
}

// Get copies the guest's file or directory guestPath to hostPath, with the
// rules of cp: into hostPath when it is an existing directory, else as hostPath.
//
// It returns once the agent has ended the transfer, or has been asked to: a
// stream that ends exactly at a chunk boundary is only done when the agent
// answers one more, empty chunk, and a cp that exited before that would leave
// the agent's staging file behind.
func (c Client) Get(ctx context.Context, guestPath, hostPath string) error {
	xfer, err := newXfer()
	if err != nil {
		return err
	}
	fctx, stop := context.WithCancel(ctx)
	defer stop()
	pr, pw := io.Pipe()
	ended := make(chan bool, 1)
	go func() { ended <- c.fetch(fctx, guestPath, xfer, pw) }()
	err = extractTar(pr, hostPath)
	if err != nil {
		stop() // the chunk in flight would be thrown away
	}
	_ = pr.CloseWithError(err)
	if !<-ended {
		c.abort(ctx, xfer)
	}
	return err
}

// fetch writes the chunks of transfer xfer to pw until the stream ends or
// pw's reader stops, and reports whether the agent ended the transfer itself:
// it sent the last chunk or failed one. Otherwise its staging file is left for
// an abort.
func (c Client) fetch(ctx context.Context, guestPath, xfer string, pw *io.PipeWriter) bool {
	var offset int64
	for {
		resp, err := c.do(ctx, Request{Op: OpGet, Path: guestPath, Xfer: xfer, Offset: offset, Length: ChunkSize})
		if err != nil {
			pw.CloseWithError(cutShort(err))
			return false
		}
		if resp.Error != "" {
			pw.CloseWithError(fmt.Errorf("guest get: %s", resp.Error))
			return true
		}
		if _, err := pw.Write(resp.Data); err != nil {
			return resp.Done // the extractor gave up; its error is the one to report
		}
		if resp.Done {
			_ = pw.Close()
			return true
		}
		offset += int64(len(resp.Data))
	}
}

// cutShort is the error the tar reader of a get receives when a chunk could not
// be fetched. The reader takes io.EOF for the end of the archive, and a
// connection the guest dropped reads as io.EOF, so passing that on would end
// the copy as if it were complete: as "empty archive" on the first chunk, or as
// a success with part of a folder when the drop falls between two files.
func cutShort(err error) error {
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("guest get: lost the connection to the guest agent before the copy finished (%v)", err) //nolint:errorlint // wrapping would let the reader match io.EOF again
	}
	return err
}

// abort asks the agent to drop transfer xfer, which the client stopped before
// the agent ended it. It runs on a context of its own, since ctx ending may be
// what stopped the transfer. Its failure is not reported: an agent that cannot
// be reached, or that predates OpAbort, drops the transfer once it has been
// idle for transferIdle.
func (c Client) abort(ctx context.Context, xfer string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortGrace)
	defer cancel()
	resp, err := c.do(actx, Request{Op: OpAbort, Xfer: xfer})
	if err == nil && resp.Error != "" {
		err = errors.New(resp.Error)
	}
	if err != nil {
		Debugf("abort of transfer %s: %v", xfer, err)
	}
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
