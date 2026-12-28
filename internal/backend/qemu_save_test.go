//go:build linux || darwin

package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/savedstate"
)

// migQMP is a QMP server that answers the save and restore commands the way
// qemu does: migrate writes the state file the URI names, query-migrate walks a
// script, and quit ends the stand-in qemu process.
type migQMP struct {
	mu      sync.Mutex
	cmds    []string
	uris    []string
	migrate []string          // statuses query-migrate returns in turn; the last repeats
	errDesc string            // error-desc reported with a failed status
	fail    map[string]string // command -> error description
	// failURI maps a URI scheme to an error description for migrate.
	failURI map[string]string
	status  []string // statuses query-status returns in turn; the last repeats
	onQuit  func()
}

func (f *migQMP) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cmds...)
}

func (f *migQMP) count(cmd string) int {
	n := 0
	for _, c := range f.commands() {
		if c == cmd {
			n++
		}
	}
	return n
}

var uriPath = regexp.MustCompile(`^(?:file:|exec:cat > ')(.*?)'?$`)

func (f *migQMP) serve(t *testing.T, dir string) {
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
			go f.handle(c)
		}
	}()
}

func (f *migQMP) handle(c net.Conn) {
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
		desc := f.fail[req.Execute]
		reply := `{"return":{}}`
		switch req.Execute {
		case "migrate":
			uri, _ := req.Arguments["uri"].(string)
			f.uris = append(f.uris, uri)
			scheme, _, _ := strings.Cut(uri, ":")
			if d := f.failURI[scheme]; d != "" {
				desc = d
			}
			if desc == "" {
				if m := uriPath.FindStringSubmatch(uri); m != nil {
					_ = os.WriteFile(m[1], []byte("memory"), 0o600)
				}
			}
		case "query-migrate":
			st := "completed"
			if len(f.migrate) > 0 {
				st = f.migrate[0]
				if len(f.migrate) > 1 {
					f.migrate = f.migrate[1:]
				}
			}
			reply = fmt.Sprintf(`{"return":{"status":%q,"error-desc":%q}}`, st, f.errDesc)
		case "query-status":
			st := "paused"
			if len(f.status) > 0 {
				st = f.status[0]
				if len(f.status) > 1 {
					f.status = f.status[1:]
				}
			}
			reply = fmt.Sprintf(`{"return":{"status":%q}}`, st)
		}
		quit := req.Execute == "quit" && f.onQuit != nil
		f.mu.Unlock()
		if desc != "" {
			reply = fmt.Sprintf(`{"error":{"class":"GenericError","desc":%q}}`, desc)
		}
		_, _ = c.Write([]byte(reply + "\n"))
		if quit {
			f.onQuit()
			return
		}
	}
}

func fastMigration(t *testing.T) {
	t.Helper()
	oldPoll, oldMig, oldRes, oldVer := qemuMigratePoll, qemuMigrateTimeout, qemuRestoreTimeout, qemuVersion
	qemuMigratePoll, qemuMigrateTimeout, qemuRestoreTimeout = time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
	qemuVersion = func(string) (string, error) { return "QEMU emulator version 9.9.9", nil }
	t.Cleanup(func() {
		qemuMigratePoll, qemuMigrateTimeout, qemuRestoreTimeout, qemuVersion = oldPoll, oldMig, oldRes, oldVer
	})
}

// savableVM seeds a running VM that the fake qmp can save: a real image bundle,
// a stand-in qemu on PATH and a process that quit ends.
func savableVM(t *testing.T, b *qemuBackend, id string, f *migQMP) string {
	t.Helper()
	fastMigration(t)
	fakeBin(t, "qemu-system-x86_64", `exit 0`)
	dir := b.vmDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := &vmRecord{ID: id, State: StateRunning, CPUs: 1, MemoryMiB: 256, ImagePath: testBundle(t)}
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "disk.qcow2"), []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	proc := exec.Command("sh", "-c", "sleep 60; true", dir)
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	waitCmdlineNames(t, proc.Process.Pid, dir)
	reaped := make(chan struct{})
	go func() { _ = proc.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = proc.Process.Kill(); <-reaped })
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(fmt.Sprint(proc.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.onQuit = func() { _ = proc.Process.Kill() }
	f.serve(t, dir)
	return dir
}

func TestQEMUSaveStopsQEMUAndRecordsWhatItDependsOn(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	f := &migQMP{migrate: []string{"setup", "active", "completed"}}
	dir := savableVM(t, b, "vm1", f)

	if err := b.SaveState(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	// stop first, then migrate, then quit once it is complete.
	want := []string{"qmp_capabilities", "stop", "migrate", "query-migrate", "query-migrate", "query-migrate", "quit"}
	if got := f.commands(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("commands = %v, want %v", got, want)
	}
	st, err := b.Status(ctx, "vm1")
	if err != nil || st.State != StateSaved {
		t.Fatalf("status = %v, %v", st.State, err)
	}
	m, ok, err := savedstate.Read(b.savedDir(dir))
	if err != nil || !ok || m.Driver != "qemu" || m.Extra["method"] != "file" || m.Files["disk.qcow2"].Size != 4 {
		t.Fatalf("manifest %+v %v %v", m, ok, err)
	}
	if b, err := os.ReadFile(filepath.Join(b.savedDir(dir), "state")); err != nil || string(b) != "memory" {
		t.Errorf("state file %q %v", b, err)
	}
	for _, f := range []string{"qemu.pid", "qmp.sock"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s remains after a save: %v", f, err)
		}
	}
	// What needs a running guest, or changes the disk, says the VM is saved.
	for name, call := range map[string]func() error{
		"exec": func() error { _, err := b.Exec(ctx, "vm1", ExecRequest{Command: []string{"true"}}); return err },
		"execstream": func() error {
			_, err := b.ExecStream(ctx, "vm1", ExecRequest{Command: []string{"true"}}, nil, nil)
			return err
		},
		"copy":       func() error { return b.Copy(ctx, "vm1", CopyRequest{}) },
		"screenshot": func() error { _, err := b.Screenshot(ctx, "vm1"); return err },
		"input":      func() error { return b.Input(ctx, "vm1", InputEvent{Kind: "key", Keys: "a"}) },
		"pause":      func() error { return b.Pause(ctx, "vm1") },
		"snapshot":   func() error { _, err := b.Snapshot(ctx, "vm1", "s"); return err },
		"restore":    func() error { return b.Restore(ctx, "vm1", "s") },
		"clone":      func() error { _, err := b.Clone(ctx, "vm1", "b"); return err },
	} {
		if err := call(); !errors.Is(err, ErrSaved) {
			t.Errorf("%s on a saved vm: %v, want ErrSaved", name, err)
		}
	}
	// Saving again is a no-op.
	if err := b.SaveState(ctx, "vm1"); err != nil {
		t.Errorf("second save: %v", err)
	}
	// Stopping discards, and the VM is plain stopped afterwards.
	if err := b.Stop(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status(ctx, "vm1"); st.State != StateStopped || savedstate.Has(b.savedDir(dir)) {
		t.Errorf("after stop: %v, manifest %v", st.State, savedstate.Has(b.savedDir(dir)))
	}
}

func TestQEMUSaveOfAPausedVMDoesNotResumeItOnFailure(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	f := &migQMP{migrate: []string{"failed"}, errDesc: "disk full"}
	dir := savableVM(t, b, "vm1", f)
	rec, _, _ := b.load("vm1")
	rec.State = StatePaused
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	err := b.SaveState(ctx, "vm1")
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("got %v", err)
	}
	if f.count("cont") != 0 {
		t.Error("a paused VM stays paused after a failed save")
	}
}

func TestQEMUSaveFailureContinuesTheGuest(t *testing.T) {
	cases := map[string]struct {
		f    *migQMP
		want string
	}{
		"migration failed":     {&migQMP{migrate: []string{"active", "failed"}, errDesc: "migration is blocked by a 9p mount"}, "9p mount"},
		"migration cancelled":  {&migQMP{migrate: []string{"cancelled"}}, "cancelled"},
		"failed without desc":  {&migQMP{migrate: []string{"failed"}}, "the migration failed"},
		"migrate refused":      {&migQMP{fail: map[string]string{"migrate": "Migration is disabled when VirtFS export path is mounted"}}, "copy mode mount"},
		"stop refused":         {&migQMP{fail: map[string]string{"stop": "no"}}, "no"},
		"query-migrate errors": {&migQMP{fail: map[string]string{"query-migrate": "monitor busy"}}, "monitor busy"},
		"never completes":      {&migQMP{migrate: []string{"active"}}, "timed out"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			b := newTestBackend(t)
			dir := savableVM(t, b, "vm1", c.f)
			err := b.SaveState(ctx, "vm1")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if _, ok := c.f.fail["stop"]; !ok && c.f.count("cont") != 1 {
				t.Errorf("a failed save must continue the guest: %v", c.f.commands())
			}
			if c.f.count("quit") != 0 {
				t.Error("qemu must keep running after a failed save")
			}
			if _, statErr := os.Stat(b.savedDir(dir)); !os.IsNotExist(statErr) {
				t.Errorf("the partial state must be removed: %v", statErr)
			}
			if st, _ := b.Status(ctx, "vm1"); st.State != StateRunning {
				t.Errorf("state = %v, want running", st.State)
			}
		})
	}
}

func TestQEMUSaveFallsBackToExecOnOldQEMU(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	f := &migQMP{failURI: map[string]string{"file": "Unknown migration protocol 'file'"}}
	dir := savableVM(t, b, "vm1", f)
	if err := b.SaveState(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if len(f.uris) != 2 || !strings.HasPrefix(f.uris[0], "file:") || !strings.HasPrefix(f.uris[1], "exec:cat > '") {
		t.Fatalf("uris = %v", f.uris)
	}
	m, _, _ := savedstate.Read(b.savedDir(dir))
	if m.Extra["method"] != "exec" {
		t.Errorf("method = %q", m.Extra["method"])
	}
	uri, err := migrateURI("exec", "/a b/state", true)
	if err != nil || uri != "exec:cat < '/a b/state'" {
		t.Errorf("incoming uri = %q, %v", uri, err)
	}
}

func TestQEMUSaveFailsWhenBothMethodsAreRefused(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	f := &migQMP{failURI: map[string]string{"file": "Unknown migration protocol 'file'", "exec": "Parameter 'uri' is invalid"}}
	savableVM(t, b, "vm1", f)
	err := b.SaveState(ctx, "vm1")
	if err == nil || !strings.Contains(err.Error(), "invalid") || f.count("cont") != 1 {
		t.Fatalf("got %v, commands %v", err, f.commands())
	}
}

func TestMigrateURIRefusesUnsafePathsAndMethods(t *testing.T) {
	for _, p := range []string{"/a'b", "/a\nb", `/a\b`} {
		if _, err := migrateURI("exec", p, false); err == nil {
			t.Errorf("%q must be refused for exec", p)
		}
	}
	if u, err := migrateURI("file", "/a'b", false); err != nil || u != "file:/a'b" {
		t.Errorf("file uri: %q %v", u, err)
	}
	if _, err := migrateURI("tcp", "/x", false); err == nil {
		t.Error("an unknown method must be refused")
	}
}

func TestQEMUSaveRefusals(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	if err := b.SaveState(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
	seed(t, b, "off", StateStopped)
	if err := b.SaveState(ctx, "off"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped vm: %v", err)
	}
	// No image to read: the record has none.
	b2 := newTestBackend(t)
	f := &migQMP{}
	dir := savableVM(t, b2, "vm1", f)
	rec, _, _ := b2.load("vm1")
	rec.ImagePath = filepath.Join(dir, "no-such-image")
	_ = b2.save(dir, rec)
	if err := b2.SaveState(ctx, "vm1"); err == nil {
		t.Error("a VM whose image is gone cannot be saved")
	}
	// No qemu on PATH.
	b3 := newTestBackend(t)
	savableVM(t, b3, "vm1", &migQMP{})
	t.Setenv("PATH", "/usr/bin:/bin") // ps for the liveness check, and no qemu
	if err := b3.SaveState(ctx, "vm1"); err == nil || !strings.Contains(err.Error(), "not found on PATH") {
		t.Errorf("no qemu: %v", err)
	}
}

func TestQEMUSaveWhenQEMUWillNotExit(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	f := &migQMP{}
	dir := savableVM(t, b, "vm1", f)
	f.onQuit = func() {} // quit is acknowledged but the process lives
	old := qemuStopGrace
	qemuStopGrace = 50 * time.Millisecond
	t.Cleanup(func() { qemuStopGrace = old })
	// The stand-in is killed by the SIGKILL fallback, so the save still succeeds.
	if err := b.SaveState(ctx, "vm1"); err != nil {
		t.Fatalf("a qemu that ignores quit is killed: %v", err)
	}
	if !savedstate.Has(b.savedDir(dir)) {
		t.Error("no manifest")
	}
}

// restorableVM makes a saved VM that Start can restore: a stand-in qemu that
// stays up, and the fake qmp and guest agent it would offer.
func restorableVM(t *testing.T, b *qemuBackend, f *migQMP) (string, *fakeAgentGuest) {
	t.Helper()
	savableVM(t, b, "vm1", f)
	if err := b.SaveState(context.Background(), "vm1"); err != nil {
		t.Fatal(err)
	}
	dir := b.vmDir("vm1")
	t.Cleanup(func() { _ = b.Stop(context.Background(), "vm1") })
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)
	return dir, g
}

// serveQMPLate serves f on the VM's qmp socket once the stand-in qemu has
// started (Start removes the old socket first).
func serveQMPLate(t *testing.T, dir string, f *migQMP) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
			if _, err := os.Stat(filepath.Join(dir, "qemu.pid")); err != nil {
				continue
			}
			ln, err := net.Listen("unix", filepath.Join(dir, "qmp.sock"))
			if err != nil {
				continue
			}
			go func() {
				<-done
				_ = ln.Close()
			}()
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go f.handle(c)
			}
		}
	}()
}

func TestQEMUStartRestoresASavedState(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	b := newTestBackend(t)
	dir, g := restorableVM(t, b, &migQMP{})
	f := &migQMP{status: []string{"inmigrate", "paused"}}
	serveQMPLate(t, dir, f)
	argsFile := filepath.Join(dir, "args")
	fakeBin(t, "qemu-system-x86_64", `
echo "$@" > `+argsFile+`
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  shift
done
sh -c ': > "$UP"; sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
while [ ! -e "$UP" ]; do sleep 0.01; done; rm -f "$UP"
`)
	if err := b.Start(ctx, "vm1"); err != nil {
		t.Fatalf("start from saved state: %v", err)
	}
	args, _ := os.ReadFile(argsFile)
	state := filepath.Join(b.savedDir(dir), "state")
	if !strings.Contains(string(args), "-incoming file:"+state) || !strings.Contains(string(args), " -S") {
		t.Errorf("qemu args lack -incoming and -S: %s", args)
	}
	// The saved state is invalidated before the guest is let run.
	cmds := f.commands()
	if cmds[len(cmds)-1] != "cont" || f.count("cont") != 1 {
		t.Errorf("commands = %v", cmds)
	}
	if savedstate.Has(b.savedDir(dir)) {
		t.Error("the saved state must be spent")
	}
	if _, err := os.Stat(b.savedDir(dir)); !os.IsNotExist(err) {
		t.Errorf("saved directory remains: %v", err)
	}
	if st, _ := b.Status(ctx, "vm1"); st.State != StateRunning {
		t.Errorf("state = %v", st.State)
	}
	// A restored guest has its mounts and provisioning in memory: no setup
	// requests. The one exec is the clock step (TestQEMURestoreStepsTheGuestClock).
	if n := len(g.requests("mount")); n != 0 || len(g.requests("exec")) != 1 {
		t.Errorf("setup ran after a restore: %d mounts, %d execs", n, len(g.requests("exec")))
	}
}

func TestQEMUStaleSavedStateIsRefused(t *testing.T) {
	disk := func(b *qemuBackend) string { return filepath.Join(b.vmDir("vm1"), "disk.qcow2") }
	cases := map[string]struct {
		change func(t *testing.T, b *qemuBackend)
		want   string
	}{
		"disk written": {func(t *testing.T, b *qemuBackend) {
			if err := os.WriteFile(disk(b), []byte("changed disk"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "disk.qcow2 changed"},
		"image kernel replaced": {func(t *testing.T, b *qemuBackend) {
			rec, _, _ := b.load("vm1")
			future := time.Now().Add(time.Hour)
			if err := os.Chtimes(filepath.Join(rec.ImagePath, "vmlinuz"), future, future); err != nil {
				t.Fatal(err)
			}
		}, "vmlinuz changed"},
		"machine changed": {func(t *testing.T, b *qemuBackend) {
			rec, dir, _ := b.load("vm1")
			rec.MemoryMiB *= 2
			if err := b.save(dir, rec); err != nil {
				t.Fatal(err)
			}
		}, "machine settings"},
		"qemu upgraded": {func(t *testing.T, b *qemuBackend) {
			qemuVersion = func(string) (string, error) { return "QEMU emulator version 10.0.0", nil }
		}, "machine settings"},
		"state file missing": {func(t *testing.T, b *qemuBackend) {
			if err := os.Remove(filepath.Join(b.savedDir(b.vmDir("vm1")), "state")); err != nil {
				t.Fatal(err)
			}
		}, "state file is missing"},
		"manifest damaged": {func(t *testing.T, b *qemuBackend) {
			if err := os.WriteFile(filepath.Join(b.savedDir(b.vmDir("vm1")), savedstate.ManifestFile), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "unreadable"},
		"unknown method": {func(t *testing.T, b *qemuBackend) {
			dir := b.vmDir("vm1")
			m, _, _ := savedstate.Read(b.savedDir(dir))
			m.Extra = map[string]string{"method": "carrier-pigeon"}
			if err := savedstate.Write(b.savedDir(dir), m); err != nil {
				t.Fatal(err)
			}
		}, "unknown migration method"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			t.Setenv(EnvBootTimeout, "2s")
			b := newTestBackend(t)
			dir, _ := restorableVM(t, b, &migQMP{})
			c.change(t, b)
			err := b.Start(ctx, "vm1")
			if !errors.Is(err, ErrSavedStale) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "up --fresh vm1") {
				t.Fatalf("start = %v, want ErrSavedStale mentioning %q", err, c.want)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "qemu.pid")); statErr == nil {
				t.Error("nothing may be started from a stale state")
			}
			if _, statErr := os.Stat(b.savedDir(dir)); statErr != nil {
				t.Errorf("a stale state is kept for the caller to decide: %v", statErr)
			}
		})
	}
}

func TestQEMUFailedRestoreKeepsTheSavedState(t *testing.T) {
	cases := map[string]struct {
		f    *migQMP
		want string
	}{
		"qemu is not paused afterwards": {&migQMP{status: []string{"running"}}, "running after loading"},
		"stays inmigrate":               {&migQMP{status: []string{"inmigrate"}}, "timed out loading"},
		"status errors":                 {&migQMP{fail: map[string]string{"query-status": "boom"}}, "boom"},
		"cont errors":                   {&migQMP{status: []string{"paused"}, fail: map[string]string{"cont": "cannot continue"}}, "cannot continue"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			t.Setenv(EnvBootTimeout, "2s")
			b := newTestBackend(t)
			dir, _ := restorableVM(t, b, &migQMP{})
			serveQMPLate(t, dir, c.f)
			fakeBin(t, "qemu-system-x86_64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  shift
done
sh -c ': > "$UP"; sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
while [ ! -e "$UP" ]; do sleep 0.01; done; rm -f "$UP"
`)
			err := b.Start(ctx, "vm1")
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "from its saved state") {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			// A failure before the guest ran keeps the state, except where the manifest
			// was already invalidated (cont failed after that point).
			if name != "cont errors" && !savedstate.Has(b.savedDir(dir)) {
				t.Error("the saved state must survive a restore that failed before the guest ran")
			}
			if st, _ := b.Status(ctx, "vm1"); st.State == StateRunning {
				t.Error("a failed restore leaves the VM not running")
			}
		})
	}
}

func TestQEMUInterruptedSaveIsSweptOnStart(t *testing.T) {
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "10s")
	b := newTestBackend(t)
	dir := startableVM(t, b, vmRecord{ID: "vm1"})
	g := &fakeAgentGuest{}
	bootFakeAgentGuest(t, dir, g)
	if err := os.MkdirAll(b.savedDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.savedDir(dir), "state"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status(ctx, "vm1"); st.State == StateSaved {
		t.Fatal("a state without a manifest is not a saved VM")
	}
	if err := b.Start(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.savedDir(dir)); !os.IsNotExist(err) {
		t.Errorf("leftovers must be swept: %v", err)
	}
}

func TestQEMUDeleteRemovesSavedState(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	savableVM(t, b, "vm1", &migQMP{})
	if err := b.SaveState(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.vmDir("vm1")); !os.IsNotExist(err) {
		t.Errorf("vm directory remains: %v", err)
	}
}

// Until decision 0073 a Windows amd64 guest ran with -rtc base=localtime, and a
// saved state records the digest of the command line it was saved with. The
// docs promise that a VM saved to disk survives an upgrade of backroom, so a
// state saved with the local clock still resumes; any other change is stale.
func TestQEMURestoresAWindowsStateSavedWithALocalClock(t *testing.T) {
	ctx := context.Background()
	b := newTestBackend(t)
	fastMigration(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-x86_64", `exit 0`)
	fakeOVMF(t)
	if _, err := b.Create(ctx, CreateSpec{Config: winAMD64Config("w", 4*config.GiB), ImagePath: windowsAMD64Bundle(t)}); err != nil {
		t.Fatal(err)
	}
	rec, dir, err := b.load("w")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := image.LoadManifest(rec.ImagePath)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Fatal(err)
	}
	m, err := b.buildMachine(ctx, "w", rec, dir, manifest, bin, false)
	if err != nil {
		t.Fatal(err)
	}
	earlier := strings.Join(m.Args(), "\x00")
	if !strings.Contains(earlier, "-rtc\x00base=utc") {
		t.Fatalf("the machine has no -rtc base=utc to replace: %v", m.Args())
	}
	earlier = strings.Replace(earlier, "-rtc\x00base=utc", "-rtc\x00base=localtime", 1)
	bigger := strings.Replace(earlier, "-m\x004096", "-m\x008192", 1)
	if bigger == earlier {
		t.Fatalf("the machine has no -m 4096 to replace: %v", m.Args())
	}
	saved := b.savedDir(dir)
	for name, c := range map[string]struct {
		args  string
		stale bool
	}{
		"the local clock":                  {earlier, false},
		"the local clock and other memory": {bigger, true},
	} {
		t.Run(name, func(t *testing.T) {
			// The shape of what an earlier backroom recorded: its command line
			// and the QEMU version fastMigration reports.
			digest, err := savedstate.Digest(struct {
				Args    []string
				Version string
			}{strings.Split(c.args, "\x00"), "QEMU emulator version 9.9.9"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(saved, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(saved, "state"), []byte("stream"), 0o600); err != nil {
				t.Fatal(err)
			}
			files, err := savedstate.Fingerprint(dir, qemuSavedDeps(rec, dir, manifest))
			if err != nil {
				t.Fatal(err)
			}
			if err := savedstate.Write(saved, savedstate.Manifest{
				Driver: qemuDriverName, Created: time.Now().UTC(), Config: digest, Files: files,
				State: "state", Extra: map[string]string{"method": "file"},
			}); err != nil {
				t.Fatal(err)
			}
			r, err := b.savedToRestore(ctx, "w", rec, dir, manifest, bin)
			switch {
			case c.stale && !errors.Is(err, ErrSavedStale):
				t.Errorf("restore = %v, %v; want ErrSavedStale", r, err)
			case !c.stale && (err != nil || r == nil):
				t.Errorf("restore = %v, %v; want the saved state", r, err)
			}
		})
	}
}

func TestQEMUSavedDepsListTheImageAndTPMFiles(t *testing.T) {
	b := newTestBackend(t)
	dir := b.vmDir("w")
	if err := os.MkdirAll(filepath.Join(dir, tpmStateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, tpmStateDir, "tpm2-00.permall"), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	img := testBundle(t)
	rec := &vmRecord{ImagePath: img}
	m := &image.Manifest{Kernel: "vmlinuz", Disk: "base.qcow2", Initrd: "initrd.img"}
	got := qemuSavedDeps(rec, dir, m)
	for _, want := range []string{"disk.qcow2", "vars.fd", filepath.Join(img, "base.qcow2"), filepath.Join(img, "vmlinuz"), filepath.Join(img, "initrd.img"), filepath.Join(dir, tpmStateDir, "tpm2-00.permall")} {
		found := false
		for _, g := range got {
			found = found || g == want
		}
		if !found {
			t.Errorf("deps %v lack %s", got, want)
		}
	}
}

func TestQEMUVersionRunsTheBinary(t *testing.T) {
	fakeBin(t, "qemu-system-x86_64", `echo "QEMU emulator version 8.2.0"; echo "Copyright"`)
	got, err := runQEMUVersion("qemu-system-x86_64")
	if err != nil || got != "QEMU emulator version 8.2.0" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := runQEMUVersion("/no/such/qemu"); err == nil {
		t.Error("a missing binary must fail")
	}
}

func TestQEMUDialAliveGivesUpWhenQEMUDiesOrNeverAnswers(t *testing.T) {
	fastMigration(t)
	b := newTestBackend(t)
	dir := b.vmDir("vm1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A pid that is not a qemu of this VM: the wait ends at once.
	if _, err := b.dialAlive(context.Background(), dir, 999999, time.Second); err == nil || !strings.Contains(err.Error(), "exited while loading") {
		t.Errorf("dead qemu: %v", err)
	}
	// A live qemu that never opens its socket: the wait runs out with the dial error.
	proc := exec.Command("sh", "-c", "sleep 60; true", dir)
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	waitCmdlineNames(t, proc.Process.Pid, dir)
	reaped := make(chan struct{})
	go func() { _ = proc.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = proc.Process.Kill(); <-reaped })
	if _, err := b.dialAlive(context.Background(), dir, proc.Process.Pid, 20*time.Millisecond); err == nil || !strings.Contains(err.Error(), "qmp") {
		t.Errorf("silent qemu: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.dialAlive(ctx, dir, proc.Process.Pid, time.Second); err == nil {
		t.Error("a cancelled context must stop the wait")
	}
}

// bootRestoredQEMU restores vm1 against the fake qemu and guest agent g.
func bootRestoredQEMU(t *testing.T, b *qemuBackend, g *fakeAgentGuest, dir string, f *migQMP) error {
	t.Helper()
	serveQMPLate(t, dir, f)
	fakeBin(t, "qemu-system-x86_64", `
while [ $# -gt 0 ]; do
  if [ "$1" = -pidfile ]; then pf=$2; fi
  shift
done
sh -c ': > "$UP"; sleep 60; :' "$pf" "`+dir+`" >/dev/null 2>&1 &
echo $! > "$pf"
while [ ! -e "$UP" ]; do sleep 0.01; done; rm -f "$UP"
`)
	return b.Start(context.Background(), "vm1")
}

func TestQEMURestoreStepsTheGuestClock(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	realClockCommand(t)
	fixedHostTime(t, 1700000999)
	warns := clockWarnings(t)
	b := newTestBackend(t)
	dir, g := restorableVM(t, b, &migQMP{})
	if err := bootRestoredQEMU(t, b, g, dir, &migQMP{status: []string{"inmigrate", "paused"}}); err != nil {
		t.Fatalf("start from saved state: %v", err)
	}
	execs := g.requests("exec")
	if len(execs) != 1 || strings.Join(execs[0].Command, " ") != "date -s @1700000999" {
		t.Errorf("exec requests after a restore: %+v", execs)
	}
	if len(*warns) != 0 {
		t.Errorf("warnings = %v", *warns)
	}
}

func TestQEMURestoreWarnsWhenTheClockCannotBeSet(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	realClockCommand(t)
	warns := clockWarnings(t)
	b := newTestBackend(t)
	dir, g := restorableVM(t, b, &migQMP{})
	g.answer = func(agent.Request) agent.Response { return agent.Response{Error: "date: not found"} }
	if err := bootRestoredQEMU(t, b, g, dir, &migQMP{status: []string{"inmigrate", "paused"}}); err != nil {
		t.Fatalf("a clock that cannot be set must not fail the start: %v", err)
	}
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "date: not found") {
		t.Errorf("warnings = %v", *warns)
	}
	if st, _ := b.Status(context.Background(), "vm1"); st.State != StateRunning {
		t.Errorf("state = %v", st.State)
	}
}

func TestQEMURestoreWarnsWhenTheAgentNeverAnswersTheClockStep(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	realClockCommand(t)
	old := clockStepTimeout
	clockStepTimeout = 100 * time.Millisecond
	t.Cleanup(func() { clockStepTimeout = old })
	warns := clockWarnings(t)
	b := newTestBackend(t)
	dir, g := restorableVM(t, b, &migQMP{})
	g.answer = func(agent.Request) agent.Response { time.Sleep(2 * time.Second); return agent.Response{} }
	if err := bootRestoredQEMU(t, b, g, dir, &migQMP{status: []string{"inmigrate", "paused"}}); err != nil {
		t.Fatalf("an agent that does not answer the clock step must not fail the start: %v", err)
	}
	if len(*warns) != 1 {
		t.Errorf("warnings = %v", *warns)
	}
}
