//go:build unix

package cli

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPortfwdCommandIsHiddenAndServesUntilSignalled(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Execute([]string{"--help"}, &out, &errb); code != ExitOK || strings.Contains(out.String(), "__portfwd") {
		t.Errorf("the helper shows in --help (code %d):\n%s", code, out.String())
	}
	// Without arguments it fails like any command, with the error on stderr.
	out.Reset()
	errb.Reset()
	if code := Execute([]string{"__portfwd"}, &out, &errb); code != ExitError || !strings.Contains(errb.String(), "required") {
		t.Errorf("no args: code=%d err=%q", code, errb.String())
	}

	guest, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guest.Close() }()
	go func() {
		for {
			c, err := guest.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = c.Close() }(); _, _ = io.Copy(c, c) }()
		}
	}()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	host := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	ready := filepath.Join(t.TempDir(), "ready")
	done := make(chan int, 1)
	go func() {
		done <- Execute([]string{"__portfwd", "-guest", "127.0.0.1", "-ready", ready, "-forward", strconv.Itoa(host) + ":" + strconv.Itoa(guest.Addr().(*net.TCPAddr).Port)}, io.Discard, io.Discard)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host)))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("ok"))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ok" {
		t.Errorf("echo = %q, %v", buf, err)
	}
	_ = c.Close()
	// SIGTERM is how the driver stops it; the command catches it and exits 0.
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != ExitOK {
			t.Errorf("exit code %d after SIGTERM", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper ignored SIGTERM")
	}
}
