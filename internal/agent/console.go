package agent

import (
	"context"
	"io"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

// This file is the part of the Windows pseudo-terminal (ConPTY) support that
// does not touch the Windows API: the session loop and the helpers that build
// what CreateProcess wants. It builds on every OS so unit tests drive it with
// fakes; pty_windows.go supplies the real console and process.

// ptyDrain is how long the output of a finished terminal command is read for
// after the command exited. A background process that kept the terminal open
// cannot hold the final frame back longer.
var ptyDrain = 2 * time.Second

const (
	// defaultRows and defaultCols are the size of a terminal whose request
	// carried none.
	defaultRows = 24
	defaultCols = 80
)

const (
	// consoleEOF ends the input of a console command: Ctrl-Z, which cooked
	// console input treats as end of file once the line is entered.
	consoleEOF = "\x1a\r"
	// consoleInterrupt is Ctrl-C. Cancelling a terminal command types it first,
	// the way a person would, and only terminates the command if it lingers.
	consoleInterrupt = "\x03"
)

// console is the pseudo-console a command runs on.
type console interface {
	// Read returns what the command wrote to the screen, as the terminal
	// escape sequences conhost produced. It ends once HangUp has flushed.
	io.Reader
	// Write types input to the command.
	io.Writer
	// Resize changes the size of the screen.
	Resize(rows, cols uint16) error
	// HangUp closes the pseudo-console after the command exited. The output
	// still in flight is delivered to Read, which then ends. It is safe to
	// call more than once.
	HangUp()
	// Close releases the console and its pipes and unblocks a Read. It is safe
	// to call more than once.
	Close()
}

// consoleProcess is the command running on a console.
type consoleProcess interface {
	// Wait blocks until the command exits and returns its exit code.
	Wait() (int, error)
	// Terminate stops the command and the processes it started.
	Terminate() error
}

// runOnConsole runs one terminal session: it follows resizes, feeds stdin,
// copies output to out until the console ends, and stops the command when ctx
// ends. It returns the exit code and error text of the final frame.
func runOnConsole(ctx context.Context, con console, proc consoleProcess, st *execStream, out io.Writer, ack func(int)) (int, string) {
	defer con.Close()
	st.setResize(func(rows, cols uint16) { _ = con.Resize(rows, cols) })
	if st.stdin != nil {
		defer st.stdin.close()
		go st.stdin.run(con, func() { _, _ = io.WriteString(con, consoleEOF) }, ack)
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(out, con)
	}()

	type result struct {
		code int
		err  error
	}
	exited := make(chan result, 1)
	go func() {
		code, err := proc.Wait()
		exited <- result{code, err}
	}()

	var res result
	select {
	case res = <-exited:
	case <-ctx.Done():
		_, _ = io.WriteString(con, consoleInterrupt)
		select {
		case res = <-exited:
		case <-time.After(killGrace):
			_ = proc.Terminate()
			res = <-exited
		}
	}

	// HangUp may wait for the output to be read, so it runs next to the copy.
	go con.HangUp()
	select {
	case <-copied:
	case <-time.After(ptyDrain):
		con.Close() // a process that kept the console open cannot hold the final frame
		<-copied
	}
	if res.err != nil {
		return 127, res.err.Error()
	}
	return res.code, ""
}

// envBlock encodes env as the UTF-16 environment block CreateProcess takes
// with CREATE_UNICODE_ENVIRONMENT: NAME=value entries each ended by a NUL and
// the list ended by one more. Names match without regard to case, as on
// Windows, and the last entry for a name wins. The block is sorted by name,
// which the CreateProcess documentation asks for. Entries without an "=" and
// entries that contain a NUL are dropped.
func envBlock(env []string) []uint16 {
	type entry struct{ key, value string }
	byName := map[string]entry{}
	for _, kv := range env {
		// A name may start with "=" (the per-drive directories "=C:").
		i := strings.IndexByte(kv[min(1, len(kv)):], '=')
		if i < 0 || strings.IndexByte(kv, 0) >= 0 {
			continue
		}
		i++
		byName[strings.ToUpper(kv[:i])] = entry{kv[:i], kv[i+1:]}
	}
	keys := make([]string, 0, len(byName))
	for k := range byName {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var block []uint16
	for _, k := range keys {
		e := byName[k]
		block = append(block, utf16.Encode([]rune(e.key+"="+e.value))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		block = append(block, 0) // an empty block is still two NULs
	}
	return append(block, 0)
}

// coordOf converts a console dimension to the signed 16-bit value of a Windows
// COORD, clamping what does not fit.
func coordOf(n uint16) int16 {
	if n > math.MaxInt16 {
		return math.MaxInt16
	}
	return int16(n)
}
