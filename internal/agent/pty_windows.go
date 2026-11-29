//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// runOnTerminal runs cmd on a ConPTY pseudo-console (Windows 10 version 1809
// and later, which includes Windows 11). The command is started
// directly with CreateProcess rather than through cmd.Start, because os/exec
// cannot attach a process to a pseudo-console; cmd only supplies what
// command() resolved (path, arguments, environment and directory).
func runOnTerminal(ctx context.Context, cmd *exec.Cmd, st *execStream, req Request, out io.Writer, ack func(int)) (int, string) {
	if cmd.Err != nil {
		return 127, cmd.Err.Error()
	}
	rows, cols := req.Rows, req.Cols
	if rows == 0 || cols == 0 {
		rows, cols = defaultRows, defaultCols
	}
	con, proc, err := startOnConsole(cmd, rows, cols)
	if err != nil {
		return 127, err.Error()
	}
	return runOnConsole(ctx, con, proc, st, out, ack)
}

// winConsole is a ConPTY pseudo-console and the two pipes it reads and writes.
type winConsole struct {
	hpc      windows.Handle
	in       windows.Handle // our end of the console's input: we write
	out      windows.Handle // our end of the console's output: we read
	hangOnce sync.Once
	once     sync.Once
}

func (c *winConsole) Read(b []byte) (int, error) {
	var n uint32
	err := windows.ReadFile(c.out, b, &n, nil)
	switch {
	case n > 0:
		return int(n), nil
	case errors.Is(err, windows.ERROR_BROKEN_PIPE), errors.Is(err, windows.ERROR_OPERATION_ABORTED), errors.Is(err, windows.ERROR_INVALID_HANDLE):
		return 0, io.EOF
	case err != nil:
		return 0, err
	}
	return 0, nil
}

func (c *winConsole) Write(b []byte) (int, error) {
	total := 0
	for len(b) > 0 {
		var n uint32
		if err := windows.WriteFile(c.in, b, &n, nil); err != nil {
			return total, err
		}
		total += int(n)
		b = b[n:]
	}
	return total, nil
}

func (c *winConsole) Resize(rows, cols uint16) error {
	return windows.ResizePseudoConsole(c.hpc, windows.Coord{X: coordOf(cols), Y: coordOf(rows)})
}

// HangUp closes the pseudo-console, which flushes what is left of the screen
// to the output pipe and then ends it. Older Windows 10 builds block in
// ClosePseudoConsole until that output has been read, so it must run beside the
// reader.
func (c *winConsole) HangUp() {
	c.hangOnce.Do(func() { windows.ClosePseudoConsole(c.hpc) })
}

func (c *winConsole) Close() {
	c.once.Do(func() {
		// Cancel a Read blocked on the output pipe from another goroutine,
		// otherwise CloseHandle can wait for it.
		_ = windows.CancelIoEx(c.out, nil)
		_ = windows.CancelIoEx(c.in, nil)
		_ = windows.CloseHandle(c.in)
		_ = windows.CloseHandle(c.out)
		c.HangUp()
	})
}

// winProcess is the command, kept in a job object so Terminate also stops what
// it started.
type winProcess struct {
	process windows.Handle
	job     windows.Handle // 0 when the job could not be set up
}

func (p *winProcess) Wait() (int, error) {
	defer func() {
		_ = windows.CloseHandle(p.process)
		if p.job != 0 {
			_ = windows.CloseHandle(p.job)
		}
	}()
	if _, err := windows.WaitForSingleObject(p.process, windows.INFINITE); err != nil {
		return 0, fmt.Errorf("wait for command: %w", err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.process, &code); err != nil {
		return 0, fmt.Errorf("exit code: %w", err)
	}
	return int(code), nil
}

func (p *winProcess) Terminate() error {
	if p.job != 0 {
		return windows.TerminateJobObject(p.job, 1)
	}
	return windows.TerminateProcess(p.process, 1)
}

// startOnConsole creates the pseudo-console and starts cmd attached to it.
func startOnConsole(cmd *exec.Cmd, rows, cols uint16) (*winConsole, *winProcess, error) {
	// Two pipes: input (console reads, we write) and output (console writes,
	// we read). The console duplicates its ends, so ours to close afterwards.
	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, nil, fmt.Errorf("create console input: %w", err)
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, nil, fmt.Errorf("create console output: %w", err)
	}
	con := &winConsole{in: inWrite, out: outRead}
	var hpc windows.Handle
	err := windows.CreatePseudoConsole(windows.Coord{X: coordOf(cols), Y: coordOf(rows)}, inRead, outWrite, 0, &hpc)
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)
	if err != nil {
		con.Close()
		return nil, nil, fmt.Errorf("create pseudo-console (needs Windows 10 version 1809 or later): %w", err)
	}
	con.hpc = hpc
	proc, err := createOnConsole(cmd, hpc)
	if err != nil {
		con.Close()
		return nil, nil, err
	}
	return con, proc, nil
}

func createOnConsole(cmd *exec.Cmd, hpc windows.Handle) (*winProcess, error) {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, fmt.Errorf("attribute list: %w", err)
	}
	defer attrs.Delete()
	// The attribute value is the HPCON itself, not a pointer to it.
	hpcValue := *(*unsafe.Pointer)(unsafe.Pointer(&hpc)) //nolint:gosec // reinterprets the handle as the pointer-sized value the API wants
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, hpcValue, unsafe.Sizeof(hpc)); err != nil {
		return nil, fmt.Errorf("attach pseudo-console: %w", err)
	}
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(cmd.Args))
	if err != nil {
		return nil, err
	}
	app, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return nil, err
	}
	var dir *uint16
	if cmd.Dir != "" {
		if dir, err = windows.UTF16PtrFromString(cmd.Dir); err != nil {
			return nil, err
		}
	}
	env := envBlock(cmd.Env)

	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// Name no standard handles, so the command takes them from the
	// pseudo-console instead of inheriting this process's redirected ones
	// (otherwise its output bypasses the console, as on a CI runner).
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = windows.InvalidHandle, windows.InvalidHandle, windows.InvalidHandle
	var pi windows.ProcessInformation
	// Suspended so the process is in its job before it can start children.
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcess(app, cmdline, nil, nil, false, flags, &env[0], dir, &si.StartupInfo, &pi); err != nil {
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	p := &winProcess{process: pi.Process}
	if job, err := windows.CreateJobObject(nil, nil); err == nil {
		if windows.AssignProcessToJobObject(job, pi.Process) == nil {
			p.job = job
		} else {
			_ = windows.CloseHandle(job)
		}
	}
	_, err = windows.ResumeThread(pi.Thread)
	_ = windows.CloseHandle(pi.Thread)
	if err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_, _ = (&winProcess{process: pi.Process, job: p.job}).Wait()
		return nil, fmt.Errorf("resume %s: %w", cmd.Path, err)
	}
	return p, nil
}
