package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// chunkSize caps the output carried by one frame, which also bounds the
// agent's memory per stream: a frame is sent before the next read.
const chunkSize = 32 * 1024

// Serve answers requests read from rw until it fails or reaches EOF. It runs
// inside the guest. Each request is handled concurrently; writes are
// serialized so responses never interleave.
func Serve(ctx context.Context, rw io.ReadWriter) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()

	// A streaming command is stopped when the connection ends or the host
	// cancels it. Waiting for wg comes after the cancel (defers run last in
	// first out).
	sctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	var streams sync.Map // request ID to context.CancelFunc

	write := func(resp Response) error {
		data, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		_, err = rw.Write(append(data, '\n'))
		return err
	}

	br := bufio.NewReader(rw)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var req Request
			// Garbage lines (a half-written request, line noise) are dropped.
			if json.Unmarshal(line, &req) == nil && req.Op != "" {
				switch req.Op {
				case OpCancel:
					if cancel, ok := streams.Load(req.ID); ok {
						cancel.(context.CancelFunc)()
					}
				case OpExecStream:
					// Registered before the next line is read, so a cancel
					// that follows always finds it.
					rctx, cancel := context.WithCancel(sctx)
					streams.Store(req.ID, cancel)
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer streams.Delete(req.ID)
						defer cancel()
						runExecStream(rctx, cancel, req, write)
					}()
				default:
					wg.Add(1)
					go func() {
						defer wg.Done()
						_ = write(handle(ctx, req))
					}()
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func handle(ctx context.Context, req Request) Response {
	switch req.Op {
	case OpPing:
		return Response{ID: req.ID}
	case OpExec:
		return runExec(ctx, req)
	case OpPut:
		return failed(req.ID, runPut(req))
	case OpGet:
		return runGet(req)
	case OpMount:
		return failed(req.ID, runMount(req))
	default:
		return Response{ID: req.ID, Error: fmt.Sprintf("%s %q", errUnknownOpPrefix, req.Op)}
	}
}

// command builds the process for an exec request.
func command(ctx context.Context, req Request) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, req.Command[0], req.Command[1:]...) //nolint:gosec // running host-supplied commands is the agent's job
	cmd.Dir = req.Dir
	userEnv, err := setUser(cmd, req.User)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(os.Environ(), userEnv...)
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}

// exitStatus maps the error of a finished command to the exit code and the
// error text a Response carries.
func exitStatus(cmd *exec.Cmd, err error) (code int, msg string) {
	var exitErr *exec.ExitError
	ran := cmd.ProcessState != nil
	switch {
	case err == nil,
		ran && (errors.Is(err, exec.ErrWaitDelay) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return cmd.ProcessState.ExitCode() & 0xff, ""
	case errors.As(err, &exitErr):
		if code = exitErr.ExitCode(); code < 0 { // killed by a signal
			code = 255
		}
		return code, ""
	default:
		return 127, err.Error()
	}
}

func runExec(ctx context.Context, req Request) Response {
	resp := Response{ID: req.ID}
	if len(req.Command) == 0 {
		resp.Error = "exec: empty command"
		return resp
	}
	var stdout, stderr bytes.Buffer
	cmd, err := command(ctx, req)
	if err != nil {
		resp.Error = err.Error()
		resp.ExitCode = 127
		return resp
	}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	resp.Stdout, resp.Stderr = stdout.Bytes(), stderr.Bytes()
	resp.ExitCode, resp.Error = exitStatus(cmd, err)
	return resp
}

// failed turns an error into the response of a request.
func failed(id uint64, err error) Response {
	if err != nil {
		return Response{ID: id, Error: err.Error()}
	}
	return Response{ID: id}
}

// frameWriter sends everything written to it as output frames of one stream.
// Write returns once the frames are on the wire, so a host that reads slowly
// slows the command down instead of growing a buffer. A failed send means the
// host is gone; it stops the command.
type frameWriter struct {
	id     uint64
	stream string
	send   func(Response) error
	stop   context.CancelFunc
}

func (w frameWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > chunkSize {
			chunk = chunk[:chunkSize]
		}
		if err := w.send(Response{ID: w.id, Stream: w.stream, Data: chunk}); err != nil {
			w.stop()
			return n, err
		}
		n += len(chunk)
		p = p[len(chunk):]
	}
	return n, nil
}

// runExecStream runs an OpExecStream request and sends its output as frames,
// ending with the Done frame. Cancelling ctx stops the command; the output it
// produced up to then has already been sent.
func runExecStream(ctx context.Context, stop context.CancelFunc, req Request, send func(Response) error) {
	final := Response{ID: req.ID, Done: true}
	if len(req.Command) == 0 {
		final.Error = "exec: empty command"
		_ = send(final)
		return
	}
	cmd, err := command(ctx, req)
	if err != nil {
		final.Error, final.ExitCode = err.Error(), 127
		_ = send(final)
		return
	}
	stopOnCancel(cmd)
	cmd.Stdout = frameWriter{id: req.ID, stream: StreamStdout, send: send, stop: stop}
	cmd.Stderr = frameWriter{id: req.ID, stream: StreamStderr, send: send, stop: stop}
	final.ExitCode, final.Error = exitStatus(cmd, cmd.Run())
	_ = send(final)
}

// isUnknownOp reports whether an agent error says the op is not supported.
func isUnknownOp(msg string) bool { return strings.HasPrefix(msg, errUnknownOpPrefix) }
