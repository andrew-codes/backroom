package hyperv

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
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

func TestDialPipeMissingHonoursContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := DialPipe(ctx, `\\.\pipe\backroom-test-does-not-exist`); err == nil {
		t.Error("want error for a missing pipe")
	}
}
