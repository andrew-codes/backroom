package vzhost

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/savedstate"
	"github.com/andrew-codes/backroom/internal/vzctl"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

type fakeFW struct {
	latest    string
	latestErr error
	idErr     error
	restore   RestoreInfo
	loadErr   error
	auxErr    error
	instErr   error
	bootErr   error
	loopErr   error
	machine   *fakeMachine
	installed vzstore.Spec
	gui       bool
	loopWait  bool
	mu        sync.Mutex

	restoredFrom string
	restoreErr   error

	host        string // macOS version this Mac runs
	account     *Account
	provisioned vzstore.Spec
}

func (f *fakeFW) LatestRestoreURL() (string, error) { return f.latest, f.latestErr }
func (f *fakeFW) NewMachineID() ([]byte, error)     { return []byte("mid"), f.idErr }
func (f *fakeFW) LoadRestore(string) (RestoreInfo, error) {
	return f.restore, f.loadErr
}
func (f *fakeFW) CreateAux(path string, hw []byte) error {
	if f.auxErr != nil {
		return f.auxErr
	}
	return os.WriteFile(path, hw, 0o600)
}
func (f *fakeFW) Install(_, _ string, sp vzstore.Spec, progress func(float64)) error {
	f.installed = sp
	progress(0.5)
	return f.instErr
}
func (f *fakeFW) Boot(_ string, _ vzstore.Spec, from string, commit func() error) (Machine, error) {
	if f.bootErr != nil {
		return nil, f.bootErr
	}
	f.restoredFrom = from
	if from != "" {
		if f.restoreErr != nil {
			return nil, f.restoreErr
		}
		if err := commit(); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	f.machine = &fakeMachine{state: StateRunning, canRequest: true, stopsOnReq: true, stoppedCh: make(chan struct{})}
	f.mu.Unlock()
	return f.machine, nil
}
func (f *fakeFW) HostVersion() (string, error) { return f.host, nil }
func (f *fakeFW) BootProvisioned(dir string, sp vzstore.Spec, a Account) (Machine, error) {
	if f.bootErr == nil {
		f.mu.Lock()
		f.account, f.provisioned = &a, sp
		f.mu.Unlock()
	}
	return f.Boot(dir, sp, "", nil)
}
func (f *fakeFW) Loop(m Machine, _ vzstore.Spec, gui bool) error {
	f.gui = gui
	if f.loopWait {
		<-m.(*fakeMachine).stoppedCh
	}
	return f.loopErr
}

// exits records calls to Env.Exit.
type exits struct {
	mu sync.Mutex
	n  int
}

func (e *exits) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.n }

func testEnv() (Env, *bytes.Buffer, *bytes.Buffer, chan os.Signal, *exits) {
	var out, errb bytes.Buffer
	sig := make(chan os.Signal, 1)
	ex := &exits{}
	env := Env{Stdout: &out, Stderr: &errb, Signals: sig, Grace: time.Second, Poll: time.Millisecond, ProgressEvery: 0,
		Exit:   func(int) { ex.mu.Lock(); ex.n++; ex.mu.Unlock() },
		Getenv: func(string) string { return "" }}
	return env, &out, &errb, sig, ex
}

func (f *fakeFW) waitMachine(t *testing.T) *fakeMachine {
	t.Helper()
	for i := 0; i < 400; i++ {
		f.mu.Lock()
		m := f.machine
		f.mu.Unlock()
		if m != nil {
			return m
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("machine never booted")
	return nil
}

func goodRestore() RestoreInfo {
	return RestoreInfo{HWModel: []byte("hw"), MinCPUs: 2, MinMem: 4 << 30, Build: "B1", Version: "27.2", URL: "https://x/y.ipsw", CanBoot: true}
}

func TestMainUsageAndUnknown(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	if c := Main(&fakeFW{}, env, nil); c != 2 || !strings.Contains(errb.String(), "usage") {
		t.Errorf("no args: %d %q", c, errb.String())
	}
	if c := Main(&fakeFW{}, env, []string{"frobnicate"}); c != 1 || !strings.Contains(errb.String(), "unknown command") {
		t.Errorf("unknown: %d %q", c, errb.String())
	}
}

func TestMainLatest(t *testing.T) {
	env, out, errb, _, _ := testEnv()
	if c := Main(&fakeFW{latest: "https://a/b.ipsw"}, env, []string{"latest"}); c != 0 || strings.TrimSpace(out.String()) != "https://a/b.ipsw" {
		t.Errorf("%d %q", c, out.String())
	}
	if c := Main(&fakeFW{latestErr: errors.New("offline")}, env, []string{"latest"}); c != 1 || !strings.Contains(errb.String(), "offline") {
		t.Errorf("%d %q", c, errb.String())
	}
}

func TestMainNewID(t *testing.T) {
	env, _, _, _, _ := testEnv()
	p := filepath.Join(t.TempDir(), "id")
	if c := Main(&fakeFW{}, env, []string{"newid", "--out", p}); c != 0 {
		t.Fatalf("code %d", c)
	}
	if b, _ := os.ReadFile(p); string(b) != "mid" {
		t.Errorf("id = %q", b)
	}
	for _, args := range [][]string{{"newid"}, {"newid", "--bogus"}} {
		if c := Main(&fakeFW{}, env, args); c != 1 {
			t.Errorf("%v: code %d", args, c)
		}
	}
	if c := Main(&fakeFW{idErr: errors.New("x")}, env, []string{"newid", "--out", p}); c != 1 {
		t.Errorf("id error: code %d", c)
	}
}

func TestMainInstall(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	out := filepath.Join(t.TempDir(), "img")
	fw := &fakeFW{restore: goodRestore()}
	if c := Main(fw, env, []string{"install", "--ipsw", "x.ipsw", "--out", out, "--cpus", "1", "--memory-gib", "1", "--disk-gib", "2"}); c != 0 {
		t.Fatalf("code %d: %s", c, errb.String())
	}
	if fw.installed.CPUs != 2 || fw.installed.Memory != 4<<30 {
		t.Errorf("minimums not applied: %+v", fw.installed)
	}
	for _, n := range []string{vzstore.HWModelFile, vzstore.MachineIDFile, vzstore.AuxFile, vzstore.DiskFile, vzstore.ImageFile} {
		if _, err := os.Stat(filepath.Join(out, n)); err != nil {
			t.Errorf("missing %s", n)
		}
	}
	if st, _ := os.Stat(filepath.Join(out, vzstore.DiskFile)); st.Size() != 2<<30 {
		t.Errorf("disk size %d", st.Size())
	}
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(out, vzstore.ImageFile), &img); err != nil || img.Build != "B1" || img.OSVersion != "27.2" || img.DiskBytes != 2<<30 {
		t.Errorf("image.json %+v %v", img, err)
	}
	if !strings.Contains(errb.String(), "install: 50.0%") || !strings.Contains(errb.String(), "done (macOS 27.2, build B1)") {
		t.Errorf("progress output %q", errb.String())
	}
}

func TestMainInstallErrors(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	base := func() string { return filepath.Join(t.TempDir(), "img") }
	cases := map[string]struct {
		fw   *fakeFW
		args []string
		want string
	}{
		"no flags":    {&fakeFW{}, []string{"install"}, "required"},
		"bad disk":    {&fakeFW{}, []string{"install", "--ipsw", "x", "--out", base(), "--disk-gib", "0"}, "positive"},
		"bad flag":    {&fakeFW{}, []string{"install", "--nope"}, "flag"},
		"load":        {&fakeFW{loadErr: errors.New("corrupt")}, []string{"install", "--ipsw", "x", "--out", base(), "--disk-gib", "1"}, "corrupt"},
		"unsupported": {&fakeFW{restore: RestoreInfo{Build: "B2"}}, []string{"install", "--ipsw", "x", "--out", base(), "--disk-gib", "1"}, "not supported"},
		"id":          {&fakeFW{restore: goodRestore(), idErr: errors.New("noid")}, []string{"install", "--ipsw", "x", "--out", base(), "--disk-gib", "1"}, "noid"},
		"aux":         {&fakeFW{restore: goodRestore(), auxErr: errors.New("noaux")}, []string{"install", "--ipsw", "x", "--out", base(), "--disk-gib", "1"}, "noaux"},
		"install":     {&fakeFW{restore: goodRestore(), instErr: errors.New("disk full")}, []string{"install", "--ipsw", "x", "--out", base(), "--disk-gib", "1"}, "disk full"},
	}
	for name, c := range cases {
		errb.Reset()
		if code := Main(c.fw, env, c.args); code != 1 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: code %d err %q", name, code, errb.String())
		}
	}
	// An unwritable output directory.
	f := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(f, nil, 0o600)
	if code := Main(&fakeFW{restore: goodRestore()}, env, []string{"install", "--ipsw", "x", "--out", filepath.Join(f, "sub")}); code != 1 {
		t.Errorf("unwritable out: code %d", code)
	}
	// Re-running into a directory that already holds a disk must not clobber it.
	out := base()
	fw := &fakeFW{restore: goodRestore()}
	if code := Main(fw, env, []string{"install", "--ipsw", "x", "--out", out, "--disk-gib", "1"}); code != 0 {
		t.Fatal("first install failed")
	}
	if code := Main(fw, env, []string{"install", "--ipsw", "x", "--out", out, "--disk-gib", "1"}); code != 1 {
		t.Error("second install over an existing disk must fail")
	}
}

func vmDir(t *testing.T) string {
	t.Helper()
	// Prefer /tmp: unix socket paths are length-limited. Windows has no /tmp.
	base := ""
	if st, err := os.Stat("/tmp"); err == nil && st.IsDir() {
		base = "/tmp"
	}
	d, err := os.MkdirTemp(base, "bk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if err := vzstore.WriteJSON(filepath.Join(d, vzstore.SpecFile), vzstore.Spec{ID: "v", Name: "v", CPUs: 2, Width: 1920, Height: 1080}); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestMainRunServesAndExitsWhenGuestStops(t *testing.T) {
	env, _, _, _, _ := testEnv()
	dir := vmDir(t)
	fw := &fakeFW{loopWait: true}
	done := make(chan int)
	go func() { done <- Main(fw, env, []string{"run", "--dir", dir}) }()

	sock := filepath.Join(dir, vzstore.SockFile)
	var resp vzctl.Response
	var err error
	for i := 0; i < 200; i++ {
		if resp, err = vzctl.Call(sock, vzctl.Request{Op: vzctl.OpStatus}); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || resp.State != StateRunning {
		t.Fatalf("status: %v %+v", err, resp)
	}
	if _, err := os.Stat(filepath.Join(dir, vzstore.PIDFile)); err != nil {
		t.Errorf("pid file missing: %v", err)
	}
	if _, err := vzctl.Call(sock, vzctl.Request{Op: vzctl.OpStop}); err != nil {
		t.Fatal(err)
	}
	if c := <-done; c != 0 {
		t.Errorf("exit code %d", c)
	}
	// The exit and cleanup run in a goroutine; wait for them.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(dir, vzstore.PIDFile)); os.IsNotExist(err) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Error("socket not cleaned up")
	}
	if _, err := os.Stat(filepath.Join(dir, vzstore.PIDFile)); err == nil {
		t.Error("pid file not cleaned up")
	}
}

func TestRunStopsOnSignalAndGuestExit(t *testing.T) {
	env, _, _, sig, codes := testEnv()
	fw := &fakeFW{loopWait: true}
	done := make(chan int)
	go func() { done <- Main(fw, env, []string{"run", "--dir", vmDir(t)}) }()
	fw.waitMachine(t)
	sig <- os.Interrupt
	if c := <-done; c != 0 {
		t.Errorf("code %d", c)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if codes.count() > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("Exit was not called after the signal")
}

func TestRunGuestStopsByItself(t *testing.T) {
	env, _, _, _, codes := testEnv()
	fw := &fakeFW{loopWait: true}
	done := make(chan int)
	go func() { done <- Main(fw, env, []string{"run", "--dir", vmDir(t)}) }()
	m := fw.waitMachine(t)
	m.mu.Lock()
	m.markStopped()
	m.mu.Unlock()
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && codes.count() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if codes.count() == 0 {
		t.Error("Exit not called when the guest stopped")
	}
}

func TestRunErrors(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	if c := Main(&fakeFW{}, env, []string{"run"}); c != 1 {
		t.Errorf("no dir: %d", c)
	}
	if c := Main(&fakeFW{}, env, []string{"run", "--bad"}); c != 1 {
		t.Errorf("bad flag: %d", c)
	}
	if c := Main(&fakeFW{}, env, []string{"run", "--dir", t.TempDir()}); c != 1 || !strings.Contains(errb.String(), "vm.json") {
		t.Errorf("no spec: %d %q", c, errb.String())
	}
	errb.Reset()
	if c := Main(&fakeFW{bootErr: errors.New("no hw")}, env, []string{"run", "--dir", vmDir(t)}); c != 1 || !strings.Contains(errb.String(), "start: no hw") {
		t.Errorf("boot failure: %d %q", c, errb.String())
	}
	// A directory path too long for a unix socket.
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 120))
	_ = os.MkdirAll(long, 0o700)
	_ = vzstore.WriteJSON(filepath.Join(long, vzstore.SpecFile), vzstore.Spec{})
	if c := Main(&fakeFW{}, env, []string{"run", "--dir", long}); c != 1 {
		t.Errorf("long socket path: %d", c)
	}
	if c := Main(&fakeFW{loopErr: errors.New("loop died")}, env, []string{"run", "--dir", vmDir(t)}); c != 1 {
		t.Errorf("loop error: %d", c)
	}
}

func TestPrepare(t *testing.T) {
	env, _, _, _, _ := testEnv()
	img := t.TempDir()
	share := t.TempDir()
	fw := &fakeFW{}
	// The spec is written for the run and removed afterwards.
	if c := Main(fw, env, []string{"prepare", "--image", img, "--share", share}); c != 0 {
		t.Fatalf("code %d", c)
	}
	if !fw.gui {
		t.Error("prepare must show a window")
	}
	if _, err := os.Stat(filepath.Join(img, vzstore.SpecFile)); err == nil {
		t.Error("prepare left vm.json behind")
	}
	for _, args := range [][]string{{"prepare"}, {"prepare", "--bad"}, {"prepare", "--image", filepath.Join(img, "nope", "x"), "--share", share}} {
		if c := Main(fw, env, args); c != 1 {
			t.Errorf("%v: code %d", args, c)
		}
	}
}

func TestDefaultEnv(t *testing.T) {
	env := DefaultEnv()
	if env.Exit == nil || env.Signals == nil || env.Grace <= 0 {
		t.Errorf("%+v", env)
	}
}

func TestRunRestoresFromSavedState(t *testing.T) {
	env, _, _, _, _ := testEnv()
	dir := vmDir(t)
	saved := vzstore.SavedPath(dir)
	if err := savedstate.Write(saved, savedstate.Manifest{Driver: "vz", State: vzstore.SavedStateFile}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(saved, vzstore.SavedStateFile)
	if err := os.WriteFile(state, []byte("memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	fw := &fakeFW{loopWait: true}
	done := make(chan int)
	go func() { done <- Main(fw, env, []string{"run", "--dir", dir, "--restore", state}) }()
	m := fw.waitMachine(t)
	if fw.restoredFrom != state {
		t.Errorf("restored from %q, want %q", fw.restoredFrom, state)
	}
	// The saved state is spent once the guest runs again: no manifest, no directory.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(saved); os.IsNotExist(err) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(saved); !os.IsNotExist(err) {
		t.Errorf("saved state still on disk after the restore: %v", err)
	}
	m.mu.Lock()
	m.markStopped()
	m.mu.Unlock()
	<-done
}

func TestRunKeepsTheSavedStateWhenTheRestoreFails(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	dir := vmDir(t)
	saved := vzstore.SavedPath(dir)
	if err := savedstate.Write(saved, savedstate.Manifest{Driver: "vz"}); err != nil {
		t.Fatal(err)
	}
	fw := &fakeFW{restoreErr: errors.New("incompatible with this macOS")}
	if c := Main(fw, env, []string{"run", "--dir", dir, "--restore", filepath.Join(saved, "state")}); c != 1 || !strings.Contains(errb.String(), "incompatible") {
		t.Errorf("code %d %q", c, errb.String())
	}
	if !savedstate.Has(saved) {
		t.Error("a failed restore must leave the saved state in place")
	}
}

func TestInvalidateSavedToleratesNoManifest(t *testing.T) {
	if err := invalidateSaved(t.TempDir()); err != nil {
		t.Errorf("no manifest: %v", err)
	}
}
