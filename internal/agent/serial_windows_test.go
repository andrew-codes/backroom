//go:build windows

package agent

import (
	"context"
	"errors"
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
