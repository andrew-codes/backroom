//go:build !windows

package backend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzhost"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// fakeGuest is a vzhost.Machine backed by the real guest agent code over pipes.
type fakeGuest struct {
	mu      sync.Mutex
	stopped bool
	keys    int
	agent   bool
	paused  bool
	saveErr error
}

func (g *fakeGuest) State() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.stopped:
		return vzhost.StateStopped
	case g.paused:
		return vzhost.StatePaused
	}
	return vzhost.StateRunning
}
func (g *fakeGuest) Pause() error {
	g.mu.Lock()
	g.paused = true
	g.mu.Unlock()
	return nil
}
func (g *fakeGuest) Resume() error {
	g.mu.Lock()
	g.paused = false
	g.mu.Unlock()
	return nil
}
func (g *fakeGuest) SaveState(path string) error {
	if g.saveErr != nil {
		return g.saveErr
	}
	return os.WriteFile(path, []byte("memory"), 0o600)
}
func (g *fakeGuest) RequestStop() (bool, error) {
	g.mu.Lock()
	g.stopped = true
	g.mu.Unlock()
	return true, nil
}
func (g *fakeGuest) ForceStop() error { return g.err() }
func (g *fakeGuest) err() error       { return nil }
func (g *fakeGuest) Dial(context.Context, uint32) (net.Conn, error) {
	if !g.agent {
		return nil, errors.New("connection refused")
	}
	c, s := net.Pipe()
	go func() { _ = agent.Serve(context.Background(), s); _ = s.Close() }()
	return c, nil
}
func (g *fakeGuest) Stopped() <-chan struct{}     { return nil }
func (g *fakeGuest) Screenshot() ([]byte, error)  { return []byte("\x89PNG"), nil }
func (g *fakeGuest) Key(vzctl.Key, uint64) error  { g.keys++; return nil }
func (g *fakeGuest) Pointer(bool, int, int) error { return nil }

// fakeSys runs the host logic in-process instead of a backroom-vzhost process.
type fakeSys struct {
	t         *testing.T
	mu        sync.Mutex
	next      int
	alive     map[int]bool
	agent     bool
	noHost    bool
	failRun   error
	spawnErr  error
	exitEarly bool
	hang      bool
	stuck     bool
	cloneErr  error
	// saveErr makes the next guest fail SaveState; restoreFail makes a spawn
	// with a saved state log that text and exit early, like a real host process
	// that could not restore it.
	saveErr     error
	restoreFail string
	// restored lists the state files spawns were asked to continue from.
	restored []string
}

func newFakeSys(t *testing.T, agent bool) *fakeSys {
	return &fakeSys{t: t, alive: map[int]bool{}, next: 1000, agent: agent}
}

func (f *fakeSys) Clone(src, dst string) error {
	if f.cloneErr != nil {
		return f.cloneErr
	}
	return copyFile(src, dst)
}
func (f *fakeSys) PIDAlive(pid int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alive[pid]
}
func (f *fakeSys) HostBinary() (string, error) {
	if f.noHost {
		return "", errors.New("backroom-vzhost not found")
	}
	return "fake-host", nil
}

func (f *fakeSys) Spawn(_, dir, restore string, log *os.File) (<-chan error, error) {
	if f.spawnErr != nil {
		return nil, f.spawnErr
	}
	exited := make(chan error, 1)
	if f.exitEarly {
		exited <- errors.New("exit status 1")
		return exited, nil
	}
	if f.hang {
		return exited, nil
	}
	if restore != "" {
		f.mu.Lock()
		f.restored = append(f.restored, restore)
		f.mu.Unlock()
		if f.restoreFail != "" {
			if _, err := log.WriteString(f.restoreFail); err != nil {
				return nil, err
			}
			exited <- errors.New("exit status 1")
			return exited, nil
		}
		// What the real host does once the framework has restored the state:
		// the manifest goes first, then the rest, before the guest runs.
		_ = os.Remove(filepath.Join(vzstore.SavedPath(dir), "saved.json"))
		_ = os.RemoveAll(vzstore.SavedPath(dir))
	}
	f.mu.Lock()
	f.next++
	pid := f.next
	f.alive[pid] = true
	f.mu.Unlock()
	if err := os.WriteFile(filepath.Join(dir, vzstore.PIDFile), []byte(itoa(pid)), 0o600); err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, vzstore.SockFile)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	agentSock := filepath.Join(dir, vzstore.AgentSockFile)
	al, err := net.Listen("unix", agentSock)
	if err != nil {
		return nil, err
	}
	h := &vzhost.Host{M: &fakeGuest{agent: f.agent, saveErr: f.saveErr}, Grace: time.Second, Poll: time.Millisecond}
	go h.Serve(l)
	go h.ServeAgent(al)
	go func() {
		<-h.Done()
		_ = l.Close()
		_ = al.Close()
		_ = os.Remove(sock)
		_ = os.Remove(agentSock)
		f.mu.Lock()
		f.alive[pid] = f.stuck
		f.mu.Unlock()
		exited <- nil
	}()
	return exited, nil
}

func itoa(n int) string { return strconv.Itoa(n) }

func (f *fakeSys) Run(_ context.Context, _ string, args []string, onLine func(string)) ([]byte, error) {
	if f.failRun != nil {
		return nil, f.failRun
	}
	switch args[0] {
	case "newid":
		return nil, os.WriteFile(args[2], []byte("id"), 0o600)
	case "latest":
		return []byte(f.t.Name() + "-unused\n"), nil
	case "install":
		out := args[4]
		for _, n := range []string{vzstore.DiskFile, vzstore.AuxFile, vzstore.HWModelFile, vzstore.MachineIDFile} {
			if err := os.WriteFile(filepath.Join(out, n), []byte(n), 0o600); err != nil {
				return nil, err
			}
		}
		if onLine != nil {
			onLine("install: 50.0%")
		}
		return nil, vzstore.WriteJSON(filepath.Join(out, vzstore.ImageFile), vzstore.Image{Build: "TEST1", DiskBytes: 4})
	}
	return nil, errors.New("unexpected " + args[0])
}

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "bk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func TestVZCreateRejectsBelowImageMinimums(t *testing.T) {
	v, _ := fixture(t, true)
	img := v.store.ImageDir("macos", "latest")
	if err := vzstore.WriteJSON(filepath.Join(img, vzstore.ImageFile), vzstore.Image{DiskBytes: 8, MinCPUs: 4, MinMemory: 8 << 30}); err != nil {
		t.Fatal(err)
	}
	_, err := v.Create(context.Background(), spec("small"))
	if err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("want minimum-resources error, got %v", err)
	}
	if _, serr := v.store.LoadSpec("small"); serr == nil {
		t.Error("rejected VM must not be left behind")
	}
}

func TestVZCreateRejectsCorruptImageMetadata(t *testing.T) {
	v, _ := fixture(t, true)
	img := v.store.ImageDir("macos", "latest")
	if err := os.WriteFile(filepath.Join(img, vzstore.ImageFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := v.Create(context.Background(), spec("bad"))
	if err == nil || !strings.Contains(err.Error(), "image metadata") {
		t.Fatalf("want image metadata error, got %v", err)
	}
	if _, serr := v.store.LoadSpec("bad"); serr == nil {
		t.Error("rejected VM must not be left behind")
	}
}

func TestVZCreateToleratesMissingImageMetadata(t *testing.T) {
	v, _ := fixture(t, true)
	img := v.store.ImageDir("macos", "latest")
	if err := os.Remove(filepath.Join(img, vzstore.ImageFile)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := v.Create(context.Background(), spec("nometa")); err != nil {
		t.Fatalf("missing image.json must be tolerated: %v", err)
	}
}

func TestVZCreateRejectsLongSocketPath(t *testing.T) {
	v, _ := fixture(t, true)
	cs := spec(strings.Repeat("n", 63))
	cs.ImagePath = v.store.ImageDir("macos", "latest")
	v.store.Root = filepath.Join(v.store.Root, strings.Repeat("d", 40))
	_, err := v.Create(context.Background(), cs)
	if err == nil || !strings.Contains(err.Error(), "socket path") {
		t.Fatalf("want socket path error, got %v", err)
	}
}

// fixture builds a driver over a temp store with a ready base image.
func fixture(t *testing.T, agent bool) (*vz, *fakeSys) {
	t.Helper()
	st := &vzstore.Store{Root: shortDir(t)}
	dir := st.ImageDir("macos", "latest")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{vzstore.DiskFile, vzstore.AuxFile, vzstore.HWModelFile, vzstore.MachineIDFile} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.ImageFile), vzstore.Image{DiskBytes: 8, AgentReady: agent}); err != nil {
		t.Fatal(err)
	}
	fs := newFakeSys(t, agent)
	v := newVZ(st, fs)
	v.timeouts = vzTimeouts{hostStart: 2 * time.Second, agentReady: 300 * time.Millisecond, stop: 2 * time.Second, poll: time.Millisecond, agentPoll: 5 * time.Millisecond}
	return v, fs
}

func spec(name string) CreateSpec {
	return CreateSpec{Config: config.Config{
		Name:      name,
		Image:     config.ImageRef{Name: "macos", Tag: "latest"},
		Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB},
		Mounts:    []config.Mount{{Source: ".", Target: "/work", ReadOnly: true}},
	}}
}

func TestVZLifecycle(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	vm, err := v.Create(ctx, spec("t1"))
	if err != nil {
		t.Fatal(err)
	}
	sp, err := v.store.LoadSpec(vm.ID)
	if err != nil || sp.CPUs != 2 || sp.Memory != uint64(4*config.GiB) || len(sp.Mounts) != 1 || !filepath.IsAbs(sp.Mounts[0].Source) || sp.Image != "macos:latest" {
		t.Fatalf("spec %+v %v", sp, err)
	}
	if st, _ := v.Status(ctx, "t1"); st.State != StateCreated {
		t.Errorf("fresh state = %s", st.State)
	}
	if info, err := os.Stat(filepath.Join(v.store.VMDir("t1"), vzstore.DiskFile)); err != nil || info.Size() != int64(64*config.GiB) {
		t.Errorf("disk not grown: %v %v", info, err)
	}
	if _, err := v.Create(ctx, spec("t1")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate create: %v", err)
	}
	if err := v.Start(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "t1"); err != nil {
		t.Errorf("start of a running VM must be a no-op: %v", err)
	}
	if st, _ := v.Status(ctx, "t1"); st.State != StateRunning {
		t.Errorf("state = %s", st.State)
	}
	res, err := v.Exec(ctx, "t1", ExecRequest{Command: []string{"sh", "-c", "echo $X; exit 3"}, Env: map[string]string{"X": "val"}})
	if err != nil || res.ExitCode != 3 || strings.TrimSpace(string(res.Stdout)) != "val" {
		t.Fatalf("exec: %+v %v", res, err)
	}
	if _, err := v.Exec(ctx, "t1", ExecRequest{}); err == nil {
		t.Error("empty exec should fail")
	}
	var streamOut, streamErr strings.Builder
	code, err := v.ExecStream(ctx, "t1", ExecRequest{Command: []string{"sh", "-c", "echo $X; echo oops >&2; exit 3"}, Env: map[string]string{"X": "val"}}, &streamOut, &streamErr)
	if err != nil || code != 3 || streamOut.String() != "val\n" || streamErr.String() != "oops\n" {
		t.Fatalf("exec stream: %d %q %q %v", code, streamOut.String(), streamErr.String(), err)
	}
	if png, err := v.Screenshot(ctx, "t1"); err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Errorf("screenshot: %q %v", png, err)
	}
	if err := v.Input(ctx, "t1", InputEvent{Kind: "type", Keys: "ok"}); err != nil {
		t.Errorf("input: %v", err)
	}
	if err := v.Input(ctx, "t1", InputEvent{Kind: "click", Button: "right"}); err == nil || !strings.Contains(err.Error(), "left button") {
		t.Errorf("right click err = %v", err)
	}
	if err := v.Input(ctx, "t1", InputEvent{Kind: "bogus"}); err == nil {
		t.Error("bad input kind should fail")
	}
	list, err := v.List(ctx)
	if err != nil || len(list) != 1 || list[0].State != StateRunning {
		t.Errorf("list: %+v %v", list, err)
	}
	if err := v.Stop(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(ctx, "t1"); err != nil {
		t.Errorf("stop of stopped vm: %v", err)
	}
	if st, _ := v.Status(ctx, "t1"); st.State != StateStopped {
		t.Errorf("state after stop = %s", st.State)
	}
	if _, err := v.Exec(ctx, "t1", ExecRequest{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("exec on stopped: %v", err)
	}
	if _, err := v.ExecStream(ctx, "t1", ExecRequest{Command: []string{"true"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("exec stream on stopped: %v", err)
	}
	if err := v.Delete(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Status(ctx, "t1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("status after delete: %v", err)
	}
	for name, call := range map[string]func() error{
		"stop":       func() error { return v.Stop(ctx, "t1") },
		"delete":     func() error { return v.Delete(ctx, "t1") },
		"start":      func() error { return v.Start(ctx, "t1") },
		"screenshot": func() error { _, err := v.Screenshot(ctx, "t1"); return err },
		"input":      func() error { return v.Input(ctx, "t1", InputEvent{}) },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of unknown vm: %v", name, err)
		}
	}
}

func TestVZTwoGuestLimit(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, false)
	for _, n := range []string{"a", "b", "c"} {
		if _, err := v.Create(ctx, spec(n)); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"a", "b"} {
		if err := v.Start(ctx, n); err != nil {
			t.Fatalf("start %s: %v", n, err)
		}
	}
	err := v.Start(ctx, "c")
	if !errors.Is(err, vzstore.ErrGuestLimit) || !strings.Contains(err.Error(), "at most 2") {
		t.Fatalf("third guest: %v", err)
	}
	if err := v.Stop(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "c"); err != nil {
		t.Fatalf("start after a slot freed: %v", err)
	}
	for _, n := range []string{"b", "c"} {
		_ = v.Stop(ctx, n)
	}
}

func TestVZCreateErrors(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, spec("../x")); err == nil {
		t.Error("bad name must fail")
	}
	bad := spec("ok")
	bad.Config.Image.Name = "nope"
	if _, err := v.Create(ctx, bad); err == nil || !strings.Contains(err.Error(), "not in the store") {
		t.Errorf("missing image: %v", err)
	}
	fs.noHost = true
	if _, err := v.Create(ctx, spec("ok")); err == nil {
		t.Error("missing host binary must fail")
	}
	if _, statErr := os.Stat(v.store.VMDir("ok")); statErr == nil {
		t.Error("failed create must clean up its directory")
	}
	fs.noHost = false
	fs.failRun = errors.New("boom")
	if _, err := v.Create(ctx, spec("ok")); err == nil || !strings.Contains(err.Error(), "machine identifier") {
		t.Errorf("newid failure: %v", err)
	}
	// An explicit ImagePath bypasses the store lookup.
	fs.failRun = nil
	s := spec("direct")
	s.ImagePath = v.store.ImageDir("macos", "latest")
	if _, err := v.Create(ctx, s); err != nil {
		t.Errorf("explicit image path: %v", err)
	}
}

func TestVZStartFailures(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, spec("s1")); err != nil {
		t.Fatal(err)
	}
	fs.noHost = true
	if err := v.Start(ctx, "s1"); err == nil {
		t.Error("no host binary")
	}
	fs.noHost = false
	fs.spawnErr = errors.New("cannot exec")
	if err := v.Start(ctx, "s1"); err == nil || !strings.Contains(err.Error(), "cannot exec") {
		t.Errorf("spawn error: %v", err)
	}
	fs.spawnErr = nil
	fs.exitEarly = true
	if err := v.Start(ctx, "s1"); err == nil || !strings.Contains(err.Error(), "exited early") {
		t.Errorf("early exit: %v", err)
	}
}

func TestVZAgentNotReady(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	fs.agent = false // image claims an agent but the guest never answers
	if _, err := v.Create(ctx, spec("n1")); err != nil {
		t.Fatal(err)
	}
	err := v.Start(ctx, "n1")
	if err == nil || !strings.Contains(err.Error(), "guest agent did not answer") || !strings.Contains(err.Error(), "backroom down n1") {
		t.Fatalf("want agent timeout with hint, got %v", err)
	}
	_ = v.Stop(ctx, "n1")
}

func TestVZStartWithoutAgentImageDoesNotWait(t *testing.T) {
	v, _ := fixture(t, false)
	v.timeouts.agentReady = time.Hour
	if _, err := v.Create(context.Background(), spec("p1")); err != nil {
		t.Fatal(err)
	}
	// If Start waited for an agent the image does not have, it would block
	// until this deadline and fail; no wall-clock threshold is involved.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := v.Start(ctx, "p1"); err != nil {
		t.Fatalf("start waited for an agent the image does not have: %v", err)
	}
	_ = v.Stop(context.Background(), "p1")
}

func TestVZContextCancelDuringWait(t *testing.T) {
	v, fs := fixture(t, true)
	fs.agent = false
	v.timeouts.agentReady = time.Minute
	if _, err := v.Create(context.Background(), spec("c1")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := v.Start(ctx, "c1"); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("want deadline error, got %v", err)
	}
	_ = v.Stop(context.Background(), "c1")
}

func TestVZPullImage(t *testing.T) {
	ctx := context.Background()
	st := &vzstore.Store{Root: shortDir(t)}
	fs := newFakeSys(t, false)
	v := newVZ(st, fs)
	var lines []string
	say := func(s string) { lines = append(lines, s) }

	ipsw := filepath.Join(t.TempDir(), "x.ipsw")
	if err := os.WriteFile(ipsw, []byte("restore"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.PullImage(ctx, "macos:15", PullOptions{Source: ipsw, Progress: say}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Resolve("macos", "15"); err != nil {
		t.Fatalf("image not in store: %v", err)
	}
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(st.ImageDir("macos", "15"), vzstore.ImageFile), &img); err != nil || img.Name != "macos" || img.Tag != "15" || len(img.IPSWSHA256) != 64 || img.Build != "TEST1" {
		t.Errorf("image.json %+v %v", img, err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "install: 50.0%") {
		t.Errorf("progress not forwarded: %v", lines)
	}
	if err := v.PullImage(ctx, "macos:15", PullOptions{Source: ipsw}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second pull: %v", err)
	}
	if err := v.PullImage(ctx, "bad/name", PullOptions{}); err == nil {
		t.Error("invalid ref")
	}
	if err := v.PullImage(ctx, "macos:16", PullOptions{Source: ipsw, SHA256: strings.Repeat("0", 64)}); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Errorf("digest pin: %v", err)
	}
	fs.failRun = errors.New("install blew up")
	if err := v.PullImage(ctx, "macos:17", PullOptions{Source: ipsw}); err == nil || !strings.Contains(err.Error(), "install macOS") {
		t.Errorf("install failure: %v", err)
	}
	if _, err := os.Stat(st.ImageDir("macos", "17")); err == nil {
		t.Error("failed pull must not leave an image behind")
	}
	fs.failRun = nil
	fs.noHost = true
	if err := v.PullImage(ctx, "macos:18", PullOptions{Source: ipsw}); err == nil {
		t.Error("missing host binary")
	}
}

func TestVZPullImageDownloadsLatest(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("from apple")) }))
	defer srv.Close()
	st := &vzstore.Store{Root: shortDir(t)}
	fs := &urlSys{fakeSys: newFakeSys(t, false), url: srv.URL + "/a.ipsw"}
	v := newVZ(st, fs)
	v.httpClient = srv.Client()
	var lines []string
	if err := v.PullImage(context.Background(), "macos", PullOptions{Progress: func(s string) { lines = append(lines, s) }}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Resolve("macos", "latest"); err != nil {
		t.Fatal(err)
	}
	// A second pull under another tag reuses the cached, re-verified restore image.
	lines = nil
	if err := v.PullImage(context.Background(), "macos:two", PullOptions{Source: srv.URL + "/a.ipsw", Progress: func(s string) { lines = append(lines, s) }}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "already cached") {
		t.Errorf("expected cache hit, got %v", lines)
	}
}

// urlSys answers "latest" with a real URL.
type urlSys struct {
	*fakeSys
	url string
}

func (u *urlSys) Run(ctx context.Context, h string, args []string, on func(string)) ([]byte, error) {
	if args[0] == "latest" {
		return []byte(u.url + "\n"), nil
	}
	return u.fakeSys.Run(ctx, h, args, on)
}

func TestVZName(t *testing.T) {
	v, _ := fixture(t, false)
	if v.Name() != "vz" {
		t.Errorf("Name = %q", v.Name())
	}
	var _ ImagePuller = v
}

func TestExitErr(t *testing.T) {
	if got := exitErr("boom", nil).Error(); got != "boom" {
		t.Errorf("nil cause: %q", got)
	}
	cause := errors.New("exit status 1")
	if err := exitErr("boom", cause); !errors.Is(err, cause) || err.Error() != "boom: exit status 1" {
		t.Errorf("wrapped cause: %v", err)
	}
}

func TestCopyFileErrors(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := copyFile(filepath.Join(dir, "missing"), filepath.Join(dir, "d")); err == nil {
		t.Error("missing source should fail")
	}
	if err := os.WriteFile(src, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dst")
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "data" { //nolint:gosec // test path
		t.Errorf("copied %q", b)
	}
	if err := copyFile(src, dst); err == nil {
		t.Error("existing destination must not be overwritten")
	}
}

func TestVZLogTail(t *testing.T) {
	v, _ := fixture(t, true)
	if _, err := v.Create(context.Background(), spec("l1")); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(v.store.VMDir("l1"), vzstore.LogFile)
	if got := v.logTail("l1"); got != "" {
		t.Errorf("no log: %q", got)
	}
	if err := os.WriteFile(logPath, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := v.logTail("l1"); got != "" {
		t.Errorf("blank log: %q", got)
	}
	long := strings.Repeat("x", 3000) + "END\n"
	if err := os.WriteFile(logPath, []byte(long), 0o600); err != nil {
		t.Fatal(err)
	}
	got := v.logTail("l1")
	if !strings.HasPrefix(got, "\nhost log:\n") || !strings.HasSuffix(got, "END") || len(got) > 2100 {
		t.Errorf("long log tail wrong: len=%d", len(got))
	}
}

func TestVZStartHostExitsEarlyIncludesLog(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, spec("e1")); err != nil {
		t.Fatal(err)
	}
	fs.exitEarly = true
	err := v.Start(ctx, "e1")
	if err == nil || !strings.Contains(err.Error(), "exited early") || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("want early exit error, got %v", err)
	}
}

func TestVZStartHostNeverAnswers(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	fs.hang = true
	v.timeouts.hostStart = 30 * time.Millisecond
	if _, err := v.Create(ctx, spec("h1")); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "h1"); err == nil || !strings.Contains(err.Error(), "timed out waiting for the host process") {
		t.Fatalf("want host timeout, got %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := v.Start(cctx, "h1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
}

// A live pid whose control socket is gone (host wedged) must surface as
// unknown status and as errors from the socket-backed operations.
func TestVZLivePidWithoutControlSocket(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, spec("w1")); err != nil {
		t.Fatal(err)
	}
	fs.alive[4242] = true
	if err := os.WriteFile(filepath.Join(v.store.VMDir("w1"), vzstore.PIDFile), []byte("4242"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.Status(ctx, "w1"); st.State != StateUnknown {
		t.Errorf("state = %s", st.State)
	}
	if err := v.Stop(ctx, "w1"); err == nil || !strings.Contains(err.Error(), "stop:") {
		t.Errorf("stop: %v", err)
	}
	if _, err := v.Screenshot(ctx, "w1"); err == nil {
		t.Error("screenshot should fail without a control socket")
	}
	if err := v.Input(ctx, "w1", InputEvent{Kind: "type", Keys: "a"}); err == nil {
		t.Error("input should fail without a control socket")
	}
}

func TestVZStopTimesOutWhenHostStaysAlive(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if _, err := v.Create(ctx, spec("s1")); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	fs.stuck = true // pid stays alive after the host acknowledges the stop
	v.timeouts.stop = 30 * time.Millisecond
	if err := v.Stop(ctx, "s1"); err == nil || !strings.Contains(err.Error(), "timed out waiting for the VM to stop") {
		t.Fatalf("want stop timeout, got %v", err)
	}
}

func TestVZStoppedAfterRunHasLog(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	if _, err := v.Create(ctx, spec("g1")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v.store.VMDir("g1"), vzstore.LogFile), []byte("ran"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.Status(ctx, "g1"); st.State != StateStopped {
		t.Errorf("state = %s", st.State)
	}
}

func TestVZDeleteStopsARunningVM(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, false)
	if _, err := v.Create(ctx, spec("d1")); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "d1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Delete(ctx, "d1"); err != nil {
		t.Fatalf("delete of a running vm: %v", err)
	}
	if _, err := v.Status(ctx, "d1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("vm still present: %v", err)
	}
	if running, _ := v.store.Running(fs.PIDAlive); len(running) != 0 {
		t.Errorf("host still running: %v", running)
	}
}

func TestVZOwnsImagesThroughRouter(t *testing.T) {
	v, _ := fixture(t, false)
	if !v.OwnsImages(config.Config{}) {
		t.Fatal("vz must own its images")
	}
	r, err := NewRouter("vz", map[string]Factory{
		"vz":   func() (Backend, error) { return v, nil },
		"qemu": func() (Backend, error) { return stub{name: "qemu"}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.OwnsImages(config.Config{}) {
		t.Error("default vz guest: router must report owned images")
	}
	if r.OwnsImages(config.Config{Backend: "qemu"}) {
		t.Error("a qemu guest uses the shared bundle store")
	}
	if r.OwnsImages(config.Config{Backend: "nope"}) {
		t.Error("an unknown backend owns nothing")
	}
}

func TestVZExecDefaults(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	useSecrets(t, map[string]string{"HOST_TOKEN": "s3cret-value"}, nil)
	sp := spec("d1")
	work := t.TempDir()
	sp.Config.Env = map[string]string{"MODE": "dev"}
	sp.Config.Workdir = work
	sp.Config.Secrets = []config.Secret{{Name: "TOKEN", FromEnv: "HOST_TOKEN"}}
	if _, err := v.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "d1"); err != nil {
		t.Fatal(err)
	}
	res, err := v.Exec(ctx, "d1", ExecRequest{Command: []string{"sh", "-c", "echo $MODE $TOKEN; pwd"}})
	if err != nil || !strings.HasPrefix(string(res.Stdout), "dev s3cret-value\n") || !strings.Contains(string(res.Stdout), filepath.Base(work)) {
		t.Fatalf("exec: %+v %v", res, err)
	}
	var streamed strings.Builder
	if code, err := v.ExecStream(ctx, "d1", ExecRequest{Command: []string{"sh", "-c", "echo $MODE $TOKEN"}}, &streamed, nil); err != nil || code != 0 || streamed.String() != "dev s3cret-value\n" {
		t.Fatalf("exec stream: %d %q %v", code, streamed.String(), err)
	}
	assertNoSecretOnDisk(t, v.store.VMDir("d1"), "s3cret-value")
	if st, _ := v.store.LoadSpec("d1"); st.Exec.Secrets[0].FromEnv != "HOST_TOKEN" {
		t.Errorf("reference not persisted: %+v", st.Exec)
	}
	useSecrets(t, nil, nil)
	if _, err := v.Exec(ctx, "d1", ExecRequest{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "HOST_TOKEN is not set") {
		t.Errorf("missing secret err = %v", err)
	}
	if _, err := v.ExecStream(ctx, "d1", ExecRequest{Command: []string{"true"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "HOST_TOKEN is not set") {
		t.Errorf("exec stream missing secret err = %v", err)
	}
}

func TestVZExpandsMountSource(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	src := filepath.Join(t.TempDir(), "code")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BR_VZ_SRC", filepath.Dir(src))
	s := spec("exp")
	s.Config.Mounts = []config.Mount{{Source: "$BR_VZ_SRC/code", Target: "/w"}}
	if _, err := v.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if sp, _ := v.store.LoadSpec("exp"); len(sp.Mounts) != 1 || sp.Mounts[0].Source != src {
		t.Errorf("mounts = %+v", sp.Mounts)
	}
	s = spec("exp2")
	s.Config.Mounts = []config.Mount{{Source: "$BR_VZ_UNSET", Target: "/w"}}
	if _, err := v.Create(ctx, s); err == nil || !strings.Contains(err.Error(), "BR_VZ_UNSET is not defined") {
		t.Errorf("undefined: %v", err)
	}
}

func TestVZStopGraceful(t *testing.T) {
	ctx := context.Background()
	v, fs := fixture(t, true)
	if err := v.StopGraceful(ctx, "nope", time.Second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown vm: %v", err)
	}
	if _, err := v.Create(ctx, spec("g2")); err != nil {
		t.Fatal(err)
	}
	if err := v.StopGraceful(ctx, "g2", time.Second); err != nil {
		t.Fatalf("a stopped vm is a no-op: %v", err)
	}
	if err := v.Start(ctx, "g2"); err != nil {
		t.Fatal(err)
	}
	if err := v.StopGraceful(ctx, "g2", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if running, _ := v.store.Running(fs.PIDAlive); len(running) != 0 {
		t.Errorf("host still running: %v", running)
	}
	// The wait for the host process covers the grace period.
	if err := v.Start(ctx, "g2"); err != nil {
		t.Fatal(err)
	}
	fs.stuck = true
	v.timeouts.stop = 10 * time.Millisecond
	start := time.Now()
	if err := v.StopGraceful(ctx, "g2", 150*time.Millisecond); err == nil || time.Since(start) < 150*time.Millisecond {
		t.Errorf("want a timeout after the grace period, got %v after %v", err, time.Since(start))
	}
}

func TestVZCreateRecordsNetworkMode(t *testing.T) {
	for mode, want := range map[string]string{"": "", "nat": "nat", "none": "none"} {
		v, _ := fixture(t, true)
		cs := spec("n1")
		cs.Config.Network.Mode = mode
		if _, err := v.Create(context.Background(), cs); err != nil {
			t.Fatal(err)
		}
		if sp, err := v.store.LoadSpec("n1"); err != nil || sp.Network != want {
			t.Errorf("mode %q: spec network = %q, %v", mode, sp.Network, err)
		}
	}
}

// A refused third guest must leave nothing behind: no VM in the list and no
// directory under the store, and a VM that already existed is untouched.
func TestVZPreflightStartLeavesNothingBehind(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, false)
	for _, n := range []string{"a", "b"} {
		if _, err := v.Create(ctx, spec(n)); err != nil {
			t.Fatal(err)
		}
		if err := v.Start(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.Create(ctx, spec("old")); err != nil {
		t.Fatal(err)
	}
	listBefore, err := v.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dirsBefore, err := os.ReadDir(filepath.Dir(v.store.VMDir("c")))
	if err != nil {
		t.Fatal(err)
	}

	err = v.PreflightStart(ctx, spec("c"))
	if !errors.Is(err, vzstore.ErrGuestLimit) || !strings.Contains(err.Error(), "at most 2") {
		t.Fatalf("preflight of a third guest: %v", err)
	}
	listAfter, _ := v.List(ctx)
	dirsAfter, _ := os.ReadDir(filepath.Dir(v.store.VMDir("c")))
	if len(listAfter) != len(listBefore) || len(dirsAfter) != len(dirsBefore) {
		t.Errorf("preflight changed state: list %d -> %d, dirs %d -> %d", len(listBefore), len(listAfter), len(dirsBefore), len(dirsAfter))
	}
	if _, err := os.Stat(v.store.VMDir("c")); !os.IsNotExist(err) {
		t.Errorf("vm dir for refused guest exists: %v", err)
	}
	// A VM that exists and is merely created is not affected by the preflight.
	if st, err := v.Status(ctx, "old"); err != nil || st.State != StateCreated {
		t.Errorf("existing created vm: %v %v", st.State, err)
	}
	// A slot frees up: the same preflight now passes.
	if err := v.Stop(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := v.PreflightStart(ctx, spec("c")); err != nil {
		t.Errorf("preflight after a slot freed: %v", err)
	}
}

func TestVZPreflightStartDefersWhatItCannotDecide(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, false)
	for _, n := range []string{"a", "b"} {
		if _, err := v.Create(ctx, spec(n)); err != nil {
			t.Fatal(err)
		}
		if err := v.Start(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	bad := spec("c")
	bad.Config.Name = "bad/name"
	if err := v.PreflightStart(ctx, bad); err != nil {
		t.Errorf("invalid name is Create's to report: %v", err)
	}
	missing := spec("c")
	missing.Config.Image.Name = "nope"
	if err := v.PreflightStart(ctx, missing); err != nil {
		t.Errorf("missing image is Create's to report: %v", err)
	}
	// A Linux guest does not count against the macOS limit.
	linux := t.TempDir()
	if err := os.WriteFile(filepath.Join(linux, image.ManifestFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ls := spec("c")
	ls.ImagePath = linux
	if err := v.PreflightStart(ctx, ls); err != nil {
		t.Errorf("linux guest: %v", err)
	}
}
