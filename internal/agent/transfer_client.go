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

// getTries is how many times a get asks for one chunk before the copy fails:
// the first ask, and the asks again after the answer arrived damaged or the
// connection was lost (getChunk).
const getTries = 4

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
// Each chunk is checked before the extractor sees it, and one that arrived
// damaged is asked for again (getChunk), so the copy either has the guest's
// bytes or fails. For that the agent keeps the stream after its last chunk
// (Keep), and Get ends the transfer with an abort once it has the stream.
//
// It returns once the agent has ended the transfer, or has been asked to: a
// stream that ends exactly at a chunk boundary is only done when the agent
// answers one more, empty chunk, and a cp that exited before that would leave
// the agent's staging file behind.
func (c Client) Get(ctx context.Context, guestPath, hostPath string) error {
	fctx, stop := context.WithCancel(ctx)
	defer stop()
	pr, pw := io.Pipe()
	left := make(chan string, 1)
	go func() { left <- c.fetch(fctx, guestPath, pw) }()
	err := extractTar(pr, hostPath)
	if err != nil {
		stop() // the chunk in flight would be thrown away
	}
	_ = pr.CloseWithError(err)
	if xfer := <-left; xfer != "" {
		c.abort(ctx, xfer)
	}
	return err
}

// fetch writes the chunks of a get of guestPath to pw until the stream ends
// or pw's reader stops, and returns the transfer whose staging file is left
// for an abort, or "" when there is none: before the first chunk, or when the
// agent ended the transfer itself, which it does when it fails a chunk. The
// agent keeps a stream it was asked to keep after its last chunk.
func (c Client) fetch(ctx context.Context, guestPath string, pw *io.PipeWriter) string {
	req := Request{Op: OpGet, Path: guestPath, Length: c.getSize(), Keep: true}
	for {
		resp, err := c.getChunk(ctx, &req)
		if err != nil {
			pw.CloseWithError(cutShort(err))
			return req.Xfer
		}
		if resp.Error != "" {
			pw.CloseWithError(fmt.Errorf("guest get: %s", resp.Error))
			return ""
		}
		if _, err := pw.Write(resp.Data); err != nil {
			return req.Xfer // the extractor gave up; its error is the one to report
		}
		if resp.Done {
			_ = pw.Close()
			return req.Xfer
		}
		req.Offset += int64(len(resp.Data))
	}
}

// getSize is how much one get asks for: COMGetChunk for a guest on a COM port,
// that is with Chunk set, else ChunkSize.
func (c Client) getSize() int {
	if c.Chunk > 0 {
		return COMGetChunk
	}
	return ChunkSize
}

// getChunk asks for the chunk req names until it arrives whole, getTries times
// at most. An answer is whole when it arrived whole (channel.onlyAnswerTo), a
// chunk that is not the last is as long as req asked, and its data matches its
// Sum, which agents built before Sum do not send. It asks again after a
// damaged answer or a lost connection: the agent keeps the transfer until the
// client ends it, so any chunk after the first can be asked for again, the
// last one too with an agent that knows Keep. An answer with Error is returned
// as it is: the agent has ended the transfer. Any other lost answer ends the
// copy, as it ends any request (decision 0060): the agent restarted, or
// nothing came back for minutes.
//
// The first chunk is asked for under a new transfer each time, and getChunk
// aborts the one before. The agent packs the stream on any first chunk, even
// of a transfer it has dropped, so asking again under the same id could stage
// a transfer that had ended. getChunk sets req.Xfer to the transfer it asked
// for last.
func (c Client) getChunk(ctx context.Context, req *Request) (Response, error) {
	var damage error
	for try := 1; ; try++ {
		if req.Offset == 0 {
			if try > 1 {
				c.abort(ctx, req.Xfer)
			}
			xfer, err := newXfer()
			if err != nil {
				return Response{}, err
			}
			req.Xfer = xfer
		}
		resp, err := c.do(ctx, *req)
		if err == nil && resp.Error == "" {
			err = checkChunk(*req, resp)
		}
		switch {
		case err == nil && resp.Error != "" && damage != nil:
			// An agent that predates Keep ended the transfer on the damaged
			// last chunk, so this asking again fails with "already ended".
			return Response{}, fmt.Errorf("guest get: the chunk at offset %d could not be asked for again (%s) after: %w", req.Offset, resp.Error, damage)
		case err == nil:
			return resp, nil
		case ctx.Err() != nil || !errors.Is(err, errDamaged) && !errors.Is(err, io.EOF):
			return Response{}, err
		case try == getTries && errors.Is(err, errDamaged):
			return Response{}, fmt.Errorf("guest get: the chunk at offset %d did not arrive whole in %d tries: %w", req.Offset, try, err)
		case try == getTries:
			return Response{}, err
		}
		damage = err
		Debugf("get of transfer %s, chunk at offset %d, try %d of %d: %v; asking again", req.Xfer, req.Offset, try, getTries, err)
	}
}

// checkChunk reports a get answer whose data is not what the agent sent: a
// chunk short of req.Length that is not the last, or data whose CRC-32C is not
// the answer's Sum.
func checkChunk(req Request, resp Response) error {
	if n := len(resp.Data); !resp.Done && n != req.Length {
		return fmt.Errorf("%w: %d bytes in a chunk of %d that is not the last", errDamaged, n, req.Length)
	}
	if resp.Sum != "" {
		if sum := chunkSum(resp.Data); sum != resp.Sum {
			return fmt.Errorf("%w: its data has CRC-32C %s where the agent sent %s", errDamaged, sum, resp.Sum)
		}
	}
	return nil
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
