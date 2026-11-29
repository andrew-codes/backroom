package portfwd

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseForward(t *testing.T) {
	for in, want := range map[string]Forward{
		"8080:80":     {Host: 8080, Guest: 80},
		"53:53/udp":   {Host: 53, Guest: 53, Protocol: "udp"},
		"65535:1/tcp": {Host: 65535, Guest: 1, Protocol: "tcp"},
	} {
		got, err := ParseForward(in)
		if err != nil || got != want {
			t.Errorf("%q = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "80", "a:b", "0:80", "80:0", "70000:80", "80:70000", "80:"} {
		if _, err := ParseForward(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestHelperArgsRoundTrip(t *testing.T) {
	in := []Forward{{Host: 8080, Guest: 80}, {Host: 5353, Guest: 53, Protocol: "udp"}}
	args := HelperArgs("172.16.0.2", "/tmp/ready", in)
	if args[0] != HelperCommand {
		t.Fatalf("args = %v", args)
	}
	var fws forwardFlags
	fs := strings.Join(args[1:], " ")
	for i, a := range args {
		if a == "-forward" {
			if err := fws.Set(args[i+1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !reflect.DeepEqual([]Forward(fws), in) {
		t.Errorf("round trip = %+v from %s", fws, fs)
	}
	if fws.String() == "" {
		t.Error("empty String")
	}
}

func TestRunHelperServesUntilCancelled(t *testing.T) {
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
	host := freePort(t)
	ready := filepath.Join(t.TempDir(), "ready")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	args := []string{"-guest", "127.0.0.1", "-ready", ready, "-forward", strconv.Itoa(host) + ":" + strconv.Itoa(guest.Addr().(*net.TCPAddr).Port)}
	go func() { done <- RunHelper(ctx, args, io.Discard) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host)))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("hi"))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hi" {
		t.Errorf("echo = %q, %v", buf, err)
	}
	_ = c.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("RunHelper = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	if c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host))); err == nil {
		_ = c.Close()
		t.Error("the port is still bound")
	}
}

func TestRunHelperErrors(t *testing.T) {
	ctx := context.Background()
	var stderr bytes.Buffer
	if err := RunHelper(ctx, nil, &stderr); err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("no args: %v", err)
	}
	if err := RunHelper(ctx, []string{"-bogus"}, &stderr); err == nil {
		t.Error("an unknown flag was accepted")
	}
	if err := RunHelper(ctx, []string{"-guest", "127.0.0.1", "-forward", "nope"}, &stderr); err == nil {
		t.Error("a bad forward was accepted")
	}
	taken, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = taken.Close() }()
	busy := strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)
	err := RunHelper(ctx, []string{"-guest", "127.0.0.1", "-forward", busy + ":80"}, &stderr)
	if err == nil || !strings.Contains(err.Error(), busy) {
		t.Errorf("busy port: %v", err)
	}
	// An unwritable ready file is an error, and nothing stays bound.
	free := freePort(t)
	err = RunHelper(ctx, []string{"-guest", "127.0.0.1", "-ready", "/nonexistent-dir/ready", "-forward", strconv.Itoa(free) + ":80"}, &stderr)
	if err == nil {
		t.Error("an unwritable ready file was accepted")
	}
	if c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(free))); err == nil {
		_ = c.Close()
		t.Error("the port stayed bound after the error")
	}
}
