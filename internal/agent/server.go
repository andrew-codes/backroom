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
	"sync"
)

// Serve answers requests read from rw until it fails or reaches EOF. It runs
// inside the guest. Each request is handled concurrently; writes are
// serialized so responses never interleave.
func Serve(ctx context.Context, rw io.ReadWriter) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()

	write := func(resp Response) {
		data, err := json.Marshal(resp)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = rw.Write(append(data, '\n'))
	}

	br := bufio.NewReader(rw)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var req Request
			// Garbage lines (a half-written request, line noise) are dropped.
			if json.Unmarshal(line, &req) == nil && req.Op != "" {
				wg.Add(1)
				go func() {
					defer wg.Done()
					write(handle(ctx, req))
				}()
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
		return Response{ID: req.ID, Error: fmt.Sprintf("unknown op %q", req.Op)}
	}
}

func runExec(ctx context.Context, req Request) Response {
	resp := Response{ID: req.ID}
	if len(req.Command) == 0 {
		resp.Error = "exec: empty command"
		return resp
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, req.Command[0], req.Command[1:]...) //nolint:gosec // running host-supplied commands is the agent's job
	cmd.Dir = req.Dir
	userEnv, err := setUser(cmd, req.User)
	if err != nil {
		resp.Error = err.Error()
		resp.ExitCode = 127
		return resp
	}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Env = append(os.Environ(), userEnv...)
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	err = cmd.Run()
	resp.Stdout, resp.Stderr = stdout.Bytes(), stderr.Bytes()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		resp.ExitCode = exitErr.ExitCode()
		if resp.ExitCode < 0 { // killed by a signal
			resp.ExitCode = 255
		}
	default:
		resp.Error = err.Error()
		resp.ExitCode = 127
	}
	return resp
}

// failed turns an error into the response of a request.
func failed(id uint64, err error) Response {
	if err != nil {
		return Response{ID: id, Error: err.Error()}
	}
	return Response{ID: id}
}
