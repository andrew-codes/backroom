//go:build windows

package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// pipePair returns the agent's end of a named pipe, opened with OpenSerial, and
// the other end, standing in for the host.
func pipePair(t *testing.T) (io.ReadWriteCloser, *os.File) {
	t.Helper()
	name := `\\.\pipe\backroom-agent-test-` + t.Name()
	p16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(p16, windows.PIPE_ACCESS_DUPLEX,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	host := os.NewFile(uintptr(h), name)
	t.Cleanup(func() { _ = host.Close() })
	port, err := OpenSerial(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = port.Close() })
	return port, host
}

// TestSerialWriteWhileReadPending is the regression test for exec hanging in
// the Windows arm64 guest: the request loop always has a Read pending, and a
// synchronous handle makes Windows hold every Write until that Read returns.
func TestSerialWriteWhileReadPending(t *testing.T) {
	port, host := pipePair(t)

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 16)
		_, _ = port.Read(buf) // pends until the host sends a byte
	}()
	time.Sleep(200 * time.Millisecond) // let the Read pend first

	wrote := make(chan error, 1)
	go func() {
		_, err := port.Write([]byte("response\n"))
		wrote <- err
	}()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Write blocked behind the pending Read")
	}
	buf := make([]byte, 9)
	if _, err := io.ReadFull(host, buf); err != nil || string(buf) != "response\n" {
		t.Fatalf("host read %q, %v", buf, err)
	}
	if _, err := host.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-readDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not return the host's byte")
	}
}

func TestSerialCloseEndsPendingRead(t *testing.T) {
	port, _ := pipePair(t)
	readErr := make(chan error, 1)
	go func() {
		_, err := port.Read(make([]byte, 8))
		readErr <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if err := port.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("Read returned no error after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close left the Read blocked")
	}
}

func TestSerialServesExecWhileReading(t *testing.T) {
	port, host := pipePair(t)
	go func() { _ = Serve(t.Context(), port) }()
	c := Client{Dial: func(context.Context) (io.ReadWriteCloser, error) { return host, nil }}
	resp, err := c.Exec(t.Context(), []string{"cmd", "/c", "echo hello"}, nil, "", "")
	if err != nil || resp.ExitCode != 0 || len(resp.Stdout) == 0 {
		t.Fatalf("exec = %+v, %v", resp, err)
	}
}

func TestSerialOpenMissingPort(t *testing.T) {
	_, err := OpenSerial(`\\.\pipe\backroom-agent-test-missing`)
	var pe *pathError
	if !errors.As(err, &pe) || !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || pe.Error() == "" {
		t.Fatalf("OpenSerial = %v, want a pathError wrapping ERROR_FILE_NOT_FOUND", err)
	}
	if _, err := OpenSerial("bad\x00path"); err == nil {
		t.Fatal("OpenSerial accepted a path with a NUL")
	}
}

func TestSerialHostCloseIsEOF(t *testing.T) {
	port, host := pipePair(t)
	if n, err := port.Read(nil); n != 0 || err != nil {
		t.Fatalf("empty Read = %d, %v", n, err)
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := port.Read(make([]byte, 8)); !errors.Is(err, io.EOF) {
		t.Fatalf("Read after host close = %v, want io.EOF", err)
	}
}

func TestSerialUseAfterClose(t *testing.T) {
	port, _ := pipePair(t)
	if err := port.Close(); err != nil {
		t.Fatal(err)
	}
	if err := port.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if _, err := port.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Read after Close = %v", err)
	}
	if _, err := port.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Write after Close = %v", err)
	}
}

// TestSerialTraceReportsIO checks what the trace tells about a port: that the
// handle is no comm port (a pipe here), each read and write with the bytes it
// moved, and the totals when it closes.
func TestSerialTraceReportsIO(t *testing.T) {
	trace := captureTrace(t)
	port, host := pipePair(t)
	if _, err := port.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(host, make([]byte, 6)); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if n, err := port.Read(make([]byte, 8)); err != nil || n != 1 {
		t.Fatalf("Read = %d, %v", n, err)
	}
	if err := port.Close(); err != nil {
		t.Fatal(err)
	}
	text := trace.text()
	for _, want := range []string{
		"opened, not a comm port",
		"write want=6B got=6B",
		"read want=8B got=1B",
		"closing, reads=1/1B writes=1/6B",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("trace lacks %q:\n%s", want, text)
		}
	}
}

// TestSerialTraceShowsRawErrors checks that an operation cancelled by Close is
// traced with what Windows reported, although the caller sees io.ErrClosedPipe.
func TestSerialTraceShowsRawErrors(t *testing.T) {
	trace := captureTrace(t)
	port, _ := pipePair(t)
	readErr := make(chan error, 1)
	go func() {
		_, err := port.Read(make([]byte, 8))
		readErr <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if err := port.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-readErr; !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Read = %v, want io.ErrClosedPipe", err)
	}
	if text := trace.text(); !strings.Contains(text, "read want=8B got=0B") || !strings.Contains(text, "closing=true") {
		t.Errorf("the cancelled read is not traced:\n%s", text)
	}
}

func TestCommDescriptions(t *testing.T) {
	if got := commErrors(0x8 | 0x1); got != "0x9 (RXOVER|FRAME)" {
		t.Errorf("commErrors = %q", got)
	}
	if got := commErrors(0x4000); got != "0x4000" {
		t.Errorf("commErrors of an unknown bit = %q", got)
	}
	if got := commHolds(statCtsHold | statXoffHold); got != "cts,xoff" {
		t.Errorf("commHolds = %q", got)
	}
	if got := commHolds(0); got != "none" {
		t.Errorf("commHolds(0) = %q", got)
	}
}

// TestSerialProbeEndsOnANonCommHandle checks that the probe looks at a pending
// read, finds the handle is no comm port, says so once and stops.
func TestSerialProbeEndsOnANonCommHandle(t *testing.T) {
	old := probeEvery
	probeEvery = 50 * time.Millisecond
	t.Cleanup(func() { probeEvery = old })
	trace := captureTrace(t)
	port, _ := pipePair(t)
	go func() { _, _ = port.Read(make([]byte, 8)) }()
	waitFor(t, func() bool { return trace.count("probe stops, ClearCommError") > 0 }, "the probe to look at the pending read")
}

// TestCommLine pins the line settings of a real COM port. The serial driver's
// own defaults are 1200 baud and 7 data bits, and the agent's JSON lines must
// not depend on them.
func TestCommLine(t *testing.T) {
	// What the trace of a freshly opened COM1 showed: flags=0x1011 with the
	// defaults of 1200 baud, 7 bits, and a few flags set that a bare byte
	// stream must not have.
	in := windows.DCB{BaudRate: 1200, ByteSize: 7, Parity: 2, StopBits: 2,
		Flags: 0x1011 | dcbOutxCtsFlow | dcbOutX | dcbInX | dcbAbortOnError | dcbDsrSensitive | (3 << dcbRtsShift)}
	got := commLine(in)
	if got.BaudRate != commBaud || got.ByteSize != 8 || got.Parity != windows.NOPARITY || got.StopBits != windows.ONESTOPBIT {
		t.Fatalf("line = %d baud, %d bits, parity %d, stop %d", got.BaudRate, got.ByteSize, got.Parity, got.StopBits)
	}
	if got.Flags&commLineFlags != 0 {
		t.Fatalf("flow control or error flags left set: %#x", got.Flags)
	}
	if got.Flags&dcbBinary == 0 || (got.Flags>>dcbDtrShift)&3 != 1 || (got.Flags>>dcbRtsShift)&3 != 1 {
		t.Fatalf("flags = %#x, want binary mode with DTR and RTS enabled", got.Flags)
	}
}

// TestCommReadTimeouts pins the combination that makes ReadFile return once a
// byte is available. All zeros, which the driver starts with, makes it wait
// for the whole buffer, so a short request never reached the agent.
func TestCommReadTimeouts(t *testing.T) {
	to := commReadTimeouts()
	if to.ReadIntervalTimeout != 0xFFFFFFFF || to.ReadTotalTimeoutMultiplier != 0xFFFFFFFF {
		t.Fatalf("interval/multiplier = %#x/%#x, want MAXDWORD for both", to.ReadIntervalTimeout, to.ReadTotalTimeoutMultiplier)
	}
	if to.ReadTotalTimeoutConstant == 0 || to.ReadTotalTimeoutConstant == 0xFFFFFFFF {
		t.Fatalf("constant = %d, want a finite wait above 0", to.ReadTotalTimeoutConstant)
	}
	if to.WriteTotalTimeoutMultiplier != 0 || to.WriteTotalTimeoutConstant != 0 {
		t.Fatalf("writes must not time out: %+v", to)
	}
}

// A handle that is not a comm device (here a pipe) is left alone and keeps the
// end-of-file semantics of an empty read.
func TestConfigureCommLeavesPipesAlone(t *testing.T) {
	rw, _ := pipePair(t)
	if rw.(*port).comm {
		t.Fatal("a named pipe was treated as a COM port")
	}
}

// fakeComm records what setupComm asks of the comm driver.
type fakeComm struct {
	getErr, stateErr, timeoutsErr error
	in                            windows.DCB
	state                         *windows.DCB
	timeouts                      *windows.CommTimeouts
}

func (f *fakeComm) calls() commCalls {
	return commCalls{
		getState: func(d *windows.DCB) error {
			if f.getErr != nil {
				return f.getErr
			}
			*d = f.in
			return nil
		},
		setState: func(d *windows.DCB) error {
			c := *d
			f.state = &c
			return f.stateErr
		},
		setTimeouts: func(to *windows.CommTimeouts) error {
			c := *to
			f.timeouts = &c
			return f.timeoutsErr
		},
	}
}

func TestSetupCommNotACommDevice(t *testing.T) {
	f := &fakeComm{getErr: errors.New("not a comm device")}
	comm, err := setupComm(f.calls())
	if comm || err != nil {
		t.Fatalf("setupComm = %v, %v, want false, nil", comm, err)
	}
	if f.state != nil || f.timeouts != nil {
		t.Fatal("a non-comm handle was configured")
	}
}

func TestSetupCommAppliesLineAndTimeouts(t *testing.T) {
	f := &fakeComm{in: windows.DCB{BaudRate: 1200, ByteSize: 7, Parity: 2, StopBits: 2,
		Flags: dcbOutxCtsFlow | dcbOutX | dcbInX | dcbAbortOnError}}
	comm, err := setupComm(f.calls())
	if !comm || err != nil {
		t.Fatalf("setupComm = %v, %v, want true, nil", comm, err)
	}
	if f.state == nil || f.state.BaudRate != 115200 || f.state.ByteSize != 8 ||
		f.state.Parity != windows.NOPARITY || f.state.StopBits != windows.ONESTOPBIT {
		t.Fatalf("line = %+v", f.state)
	}
	if f.state.Flags&commLineFlags != 0 {
		t.Fatalf("flow control bits left set: %#x", f.state.Flags)
	}
	if f.timeouts == nil || *f.timeouts != commReadTimeouts() {
		t.Fatalf("timeouts = %+v, want %+v", f.timeouts, commReadTimeouts())
	}
}

func TestSetupCommSetStateFails(t *testing.T) {
	f := &fakeComm{stateErr: errors.New("boom")}
	comm, err := setupComm(f.calls())
	if !comm || err == nil || !strings.Contains(err.Error(), "SetCommState") {
		t.Fatalf("setupComm = %v, %v", comm, err)
	}
	if f.timeouts != nil {
		t.Fatal("timeouts set after SetCommState failed")
	}
}

func TestSetupCommSetTimeoutsFails(t *testing.T) {
	f := &fakeComm{timeoutsErr: errors.New("boom")}
	comm, err := setupComm(f.calls())
	if !comm || err == nil || !strings.Contains(err.Error(), "SetCommTimeouts") {
		t.Fatalf("setupComm = %v, %v", comm, err)
	}
}

// guestEnd creates the named pipe that stands for a guest's COM1 and returns
// its server end as the agent's port, since the agent reads and writes it at
// the same time, as it does COM1.
func guestEnd(t *testing.T, name string) *port {
	t.Helper()
	p16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(p16, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &port{h: h, name: name, done: make(chan struct{})}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// keepOpen hands the client the same connection for every request. A guest's
// COM1 is one byte stream however often the host reconnects, but this pipe has
// one instance, so the test keeps the first connection open.
type keepOpen struct{ io.ReadWriter }

func (keepOpen) Close() error { return nil }

// TestExecStdinFromAFileEndsOverAPipe runs `backroom exec vm -- sort < file` as
// the Hyper-V driver does on a Windows host: the client with COM chunks over a
// pipe opened by OpenSerial (hyperv.DialPipe), to the agent on the other end.
// sort prints nothing until its input ends, so it only answers if the data and
// the end of input both reach the guest. On a host pipe opened synchronously
// it never answers.
func TestExecStdinFromAFileEndsOverAPipe(t *testing.T) {
	name := `\\.\pipe\backroom-agent-test-` + t.Name()
	guest := guestEnd(t, name)
	host, err := OpenSerial(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	go func() { _ = Serve(t.Context(), guest) }()

	in := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(in, []byte("charlie\nalpha\nbravo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(in) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()

	c := Client{Chunk: COMChunk, Dial: func(context.Context) (io.ReadWriteCloser, error) { return keepOpen{host}, nil }}
	sortExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "sort.exe")
	var out syncBuf
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := c.ExecStreamIO(t.Context(), []string{sortExe}, nil, "", "", StreamIO{Stdin: stdin, Stdout: &out})
		done <- result{code, err}
	}()
	select {
	case r := <-done:
		if r.err != nil || r.code != 0 {
			t.Fatalf("exec: code %d, %v", r.code, r.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("exec with stdin from a file never ended")
	}
	if got := strings.ReplaceAll(out.String(), "\r", ""); got != "alpha\nbravo\ncharlie\n" {
		t.Errorf("stdout = %q", got)
	}
}
