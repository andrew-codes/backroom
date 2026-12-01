//go:build windows

package agent

import (
	"context"
	"io"
	"os"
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
