//go:build !windows

package remote

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	return p
}

func readN(t *testing.T, c interface{ Read([]byte) (int, error) }, n int) string {
	t.Helper()
	var got []byte
	buf := make([]byte, 256)
	deadline := time.Now().Add(5 * time.Second)
	for len(got) < n && time.Now().Before(deadline) {
		m, err := c.Read(buf)
		got = append(got, buf[:m]...)
		if err != nil {
			break
		}
	}
	return string(got)
}

const testBanner = "printf 'Connected to domain x\\r\\nEscape character is ^] (Ctrl + ])\\r\\n'; "

func consoleLibvirt(t *testing.T, script string) *Libvirt {
	t.Helper()
	f := newFakeVirsh()
	f.domains["backroom-a"] = &fakeDom{xml: "<description>backroom-tags: backroom</description>", state: "running"}
	l := NewLibvirt(libvirtProfile(), f)
	l.attachWait = 3 * time.Second
	l.consoleCmd = func([]string) *exec.Cmd { return exec.Command(script) } //nolint:gosec // test script
	return l
}

func TestLibvirtConsoleRoundTrip(t *testing.T) {
	dir := t.TempDir()
	// The data after the banner is kept, and the escape key never reaches the guest.
	script := writeScript(t, dir, "cat", testBanner+"printf 'early'; exec cat")
	l := consoleLibvirt(t, script)
	conn, err := l.DialAgent(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if got := readN(t, conn, 5); got != "early" {
		t.Fatalf("data after the banner = %q", got)
	}
	if _, err := conn.Write([]byte("he\x1dllo\n")); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn, 6); got != "hello\n" {
		t.Fatalf("echo = %q", got)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal("second close:", err)
	}
}

func TestLibvirtConsoleWritesWaitForTheBanner(t *testing.T) {
	// The script would swallow input that arrives before the banner, like virsh.
	dir := t.TempDir()
	script := writeScript(t, dir, "slow", "sleep 1; "+testBanner+"exec cat")
	conn, err := consoleLibvirt(t, script).DialAgent(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn, 5); got != "ping\n" {
		t.Fatalf("echo = %q", got)
	}
}

func TestLibvirtConsoleAttachFailures(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct{ script, want string }{
		"virsh error": {"echo 'error: Domain is not running'; exit 1", "not running"},
		"no output":   {"exit 1", "no output"},
		"flood":       {"head -c 20000 /dev/zero | tr '\\0' x; sleep 5", "xxxx"},
		"hang":        {"sleep 10", "did not attach within"},
	} {
		t.Run(name, func(t *testing.T) {
			script := writeScript(t, dir, strings.ReplaceAll(name, " ", "_"), tc.script)
			l := consoleLibvirt(t, script)
			l.attachWait = time.Second
			if _, err := l.DialAgent(t.Context(), "a"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLibvirtConsoleAttachHonoursContext(t *testing.T) {
	script := writeScript(t, t.TempDir(), "hang", "sleep 10")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := consoleLibvirt(t, script).DialAgent(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

func TestLibvirtConsoleStartFailure(t *testing.T) {
	f := newFakeVirsh()
	f.domains["backroom-a"] = &fakeDom{xml: "<description>backroom-tags: backroom</description>", state: "running"}
	l := NewLibvirt(libvirtProfile(), f)
	l.consoleCmd = func([]string) *exec.Cmd { return exec.Command("/nonexistent/virsh") }
	if _, err := l.DialAgent(t.Context(), "a"); err == nil {
		t.Fatal("no error")
	}
	if _, err := l.DialAgent(t.Context(), "missing"); err == nil {
		t.Fatal("no error for a missing guest")
	}
}

func TestExecVirsh(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "virsh", `case "$3" in
fail) echo "error: nope" >&2; exit 1;;
silent) exit 3;;
slow) sleep 5;;
env) echo "$LC_ALL";;
*) echo "ok $3";;
esac`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := ExecVirsh()
	out, err := r.Run(t.Context(), []string{"-c", "qemu+ssh://root@secret-host/system", "list"}, nil)
	if err != nil || !bytes.Equal(bytes.TrimSpace(out), []byte("ok list")) {
		t.Fatalf("%q %v", out, err)
	}
	out, _ = r.Run(t.Context(), []string{"-c", "u", "env"}, nil)
	if strings.TrimSpace(string(out)) != "C" {
		t.Fatalf("LC_ALL = %q", out)
	}
	_, err = r.Run(t.Context(), []string{"-c", "qemu+ssh://root@secret-host/system", "fail"}, nil)
	if err == nil || !strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "fail") || strings.Contains(err.Error(), "secret-host") {
		t.Fatalf("error text: %v", err)
	}
	if _, err = r.Run(t.Context(), []string{"-c", "u", "silent"}, nil); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("silent: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err = r.Run(ctx, []string{"-c", "u", "slow"}, nil); err == nil {
		t.Fatal("no error on timeout")
	}
}
