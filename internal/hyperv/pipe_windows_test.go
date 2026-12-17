package hyperv

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/andrew-codes/backroom/internal/agent"
)

var createNamedPipe = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateNamedPipeW")

// serveOnce creates a byte-mode named pipe and returns the server end.
func serveOnce(t *testing.T, name string) *os.File {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	const (
		pipeAccessDuplex = 0x3
		pipeTypeByte     = 0x0
	)
	h, _, callErr := createNamedPipe.Call(uintptr(unsafe.Pointer(p)), pipeAccessDuplex, pipeTypeByte, 1, 4096, 4096, 0, 0)
	if syscall.Handle(h) == syscall.InvalidHandle {
		t.Fatalf("CreateNamedPipe: %v", callErr)
	}
	return os.NewFile(h, name)
}

func TestDialPipeEchoAndCancel(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\backroom-test-%d`, time.Now().UnixNano())
	srv := serveOnce(t, name)
	defer func() { _ = srv.Close() }()

	conn, err := DialPipe(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := srv.Read(buf); err != nil || string(buf) != "ping" {
		t.Fatalf("server read %q, %v", buf, err)
	}

	// A read with no data pending must end when the connection is closed.
	done := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1))
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := conn.Close(); err != nil {
		t.Logf("close: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("blocked Read returned no error after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not unblock Read")
	}
}

// TestDialPipeWritesWhileAReadIsPending is the cause of exec stdin never
// ending on Hyper-V: an exec always has a Read pending on the pipe, and on a
// synchronous handle Windows holds every Write until that Read returns.
func TestDialPipeWritesWhileAReadIsPending(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\backroom-test-%d`, time.Now().UnixNano())
	srv := serveOnce(t, name)
	defer func() { _ = srv.Close() }()
	conn, err := DialPipe(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = conn.Read(make([]byte, 16)) // pends until the server sends a byte
	}()
	time.Sleep(200 * time.Millisecond) // let the Read pend first

	wrote := make(chan error, 1)
	go func() {
		_, err := conn.Write([]byte("stdin\n"))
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
	buf := make([]byte, 6)
	if _, err := io.ReadFull(srv, buf); err != nil || string(buf) != "stdin\n" {
		t.Fatalf("server read %q, %v", buf, err)
	}
	if _, err := srv.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-readDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not return the server's byte")
	}
}

// guestPort creates the named pipe a guest's COM1 is to the host and returns
// its other end, opened overlapped as the guest agent opens its port, so the
// agent can serve on it.
func guestPort(t *testing.T, name string) *os.File {
	t.Helper()
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(p, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), name)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// oneStream hands the client the same connection for every request. The
// guest's COM1 is one byte stream however often the host reconnects, but this
// pipe has one instance, so the test keeps the first connection open.
type oneStream struct{ io.ReadWriter }

func (oneStream) Close() error { return nil }

// TestExecStdinFromAFileEndsOverThePipe runs `backroom exec vm -- sort < file`
// as the Hyper-V driver does: the agent client over a pipe from DialPipe, with
// COM chunks, to the guest agent. sort prints nothing until its input ends, so
// it only answers if the data and the end of input both reach the guest.
func TestExecStdinFromAFileEndsOverThePipe(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\backroom-test-%d`, time.Now().UnixNano())
	port := guestPort(t, name)
	conn, err := DialPipe(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() { _ = agent.Serve(t.Context(), port) }()

	in := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(in, []byte("charlie\nalpha\nbravo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(in) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()

	c := agent.Client{Chunk: agent.COMChunk, Dial: func(context.Context) (io.ReadWriteCloser, error) { return oneStream{conn}, nil }}
	sortExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "sort.exe")
	var out bytes.Buffer
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := c.ExecStreamIO(t.Context(), []string{sortExe}, nil, "", "", agent.StreamIO{Stdin: stdin, Stdout: &out})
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

func TestDialPipeMissingHonoursContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := DialPipe(ctx, `\\.\pipe\backroom-test-does-not-exist`); err == nil {
		t.Error("want error for a missing pipe")
	}
}
