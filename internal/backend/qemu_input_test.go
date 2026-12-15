//go:build linux || darwin

package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// inputQMP serves the QMP protocol on dir/qmp.sock and records each command.
type inputQMP struct {
	mu   sync.Mutex
	cmds []string
	fail map[string]bool
}

func (f *inputQMP) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cmds...)
}

func serveQMP(t *testing.T, dir string, f *inputQMP) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(dir, "qmp.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = c.Write([]byte(`{"QMP":{"version":{}}}` + "\n"))
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var req struct {
						Execute   string         `json:"execute"`
						Arguments map[string]any `json:"arguments"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						return
					}
					f.mu.Lock()
					f.cmds = append(f.cmds, req.Execute)
					fail := f.fail[req.Execute]
					f.mu.Unlock()
					if fail {
						_, _ = c.Write([]byte(`{"error":{"class":"GenericError","desc":"nope"}}` + "\n"))
						continue
					}
					if req.Execute == "screendump" {
						name, _ := req.Arguments["filename"].(string)
						_ = os.WriteFile(name, []byte("P6\n1024 768\n255\n"), 0o600)
					}
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				}
			}()
		}
	}()
}

// runningQEMU seeds a VM whose pid file names a live process that mentions the
// VM directory, which is what livePID checks.
func runningQEMU(t *testing.T, b *qemuBackend, id string) string {
	t.Helper()
	dir := seed(t, b, id, StateRunning)
	proc := exec.Command("sh", "-c", "sleep 60; true", dir)
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	waitCmdlineNames(t, proc.Process.Pid, dir)
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(proc.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestQEMUInput(t *testing.T) {
	old := typePause
	typePause = 0
	t.Cleanup(func() { typePause = old })
	b := newTestBackend(t)
	ctx := context.Background()
	dir := runningQEMU(t, b, "vm1")
	f := &inputQMP{}
	serveQMP(t, dir, f)

	steps := []struct {
		ev   InputEvent
		want []string
	}{
		{InputEvent{Kind: "key", Keys: "ctrl+c"}, []string{"qmp_capabilities", "send-key"}},
		{InputEvent{Kind: "type", Keys: "ab"}, []string{"qmp_capabilities", "send-key", "send-key"}},
		{InputEvent{Kind: "move", X: 5, Y: 6}, []string{"qmp_capabilities", "screendump", "input-send-event"}},
		{InputEvent{Kind: "click", X: 5, Y: 6}, []string{"qmp_capabilities", "screendump", "input-send-event", "input-send-event", "input-send-event"}},
	}
	for _, s := range steps {
		f.mu.Lock()
		f.cmds = nil
		f.mu.Unlock()
		if err := b.Input(ctx, "vm1", s.ev); err != nil {
			t.Fatalf("%+v: %v", s.ev, err)
		}
		if got := strings.Join(f.commands(), ","); got != strings.Join(s.want, ",") {
			t.Errorf("%+v sent %s, want %s", s.ev, got, strings.Join(s.want, ","))
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "size.ppm")); !os.IsNotExist(err) {
		t.Errorf("size.ppm left behind: %v", err)
	}

	for name, ev := range map[string]InputEvent{
		"bad key":      {Kind: "key", Keys: "hyper+a"},
		"bad text":     {Kind: "type", Keys: "café"},
		"off display":  {Kind: "move", X: 5000, Y: 1},
		"bad button":   {Kind: "click", Button: "back"},
		"unknown kind": {Kind: "wiggle"},
		"empty kind":   {},
	} {
		if err := b.Input(ctx, "vm1", ev); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	f.mu.Lock()
	f.fail = map[string]bool{"send-key": true, "screendump": true}
	f.mu.Unlock()
	if err := b.Input(ctx, "vm1", InputEvent{Kind: "key", Keys: "a"}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("send-key failure = %v", err)
	}
	if err := b.Input(ctx, "vm1", InputEvent{Kind: "move"}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("screendump failure = %v", err)
	}
}

func TestQEMUInputErrors(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	if err := b.Input(ctx, "nope", InputEvent{Kind: "key", Keys: "a"}); err == nil {
		t.Error("unknown vm should fail")
	}
	seed(t, b, "idle", StateStopped)
	if err := b.Input(ctx, "idle", InputEvent{Kind: "key", Keys: "a"}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped vm err = %v", err)
	}
	runningQEMU(t, b, "noqmp") // alive, but no QMP socket
	if err := b.Input(ctx, "noqmp", InputEvent{Kind: "key", Keys: "a"}); err == nil || !strings.Contains(err.Error(), "qmp") {
		t.Errorf("no socket err = %v", err)
	}
}

// waitCmdlineNames waits until the stand-in qemu process shows dir in its
// command line, which is how liveness recognises a VM. Start returns once the
// child is forked, but the command line names dir only after the exec of sh:
// under load that comes late, and a fresh VM would read as not running.
func waitCmdlineNames(t *testing.T, pid int, dir string) {
	t.Helper()
	for i := 0; i < 500 && !pidAlive(pid, dir); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !pidAlive(pid, dir) {
		t.Fatal("the stand-in qemu process never showed its command line")
	}
}
