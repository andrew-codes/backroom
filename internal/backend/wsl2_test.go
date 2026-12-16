package backend

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// fakeWSL is an in-memory WSL: a set of registered distros and the ones that run.
type fakeWSL struct {
	mu      sync.Mutex
	names   map[string]bool
	running map[string]bool
	calls   []string
	fail    map[string]error
	execs   []wsl.ExecSpec
	// stdins holds what each exec read from stdin, by call index.
	stdins map[int]string
	// onExec answers a command run in a distro; nil means exit 0 with no output.
	onExec func(s wsl.ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	addr   string
	// keepRuns says whether Keep brings the distro up.
	keepRuns bool
}

func newFakeWSL() *fakeWSL {
	return &fakeWSL{names: map[string]bool{}, running: map[string]bool{}, fail: map[string]error{}, stdins: map[int]string{}, addr: "172.28.0.5", keepRuns: true}
}

func (f *fakeWSL) do(op, arg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(op+" "+arg))
	return f.fail[op]
}

func (f *fakeWSL) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (f *fakeWSL) Import(_ context.Context, name, dir, rootfs string) error {
	if err := f.do("import", name+" "+filepath.Base(rootfs)); err != nil {
		return err
	}
	f.mu.Lock()
	f.names[name] = true
	f.mu.Unlock()
	return os.MkdirAll(dir, 0o700)
}

func (f *fakeWSL) Export(_ context.Context, name, file string) error {
	if err := f.do("export", name); err != nil {
		return err
	}
	return os.WriteFile(file, []byte("tar of "+name), 0o600)
}

func (f *fakeWSL) Unregister(_ context.Context, name string) error {
	if err := f.do("unregister", name); err != nil {
		return err
	}
	f.mu.Lock()
	delete(f.names, name)
	delete(f.running, name)
	f.mu.Unlock()
	return nil
}

func (f *fakeWSL) Terminate(_ context.Context, name string) error {
	if err := f.do("terminate", name); err != nil {
		return err
	}
	f.mu.Lock()
	delete(f.running, name)
	f.mu.Unlock()
	return nil
}

func (f *fakeWSL) Names(context.Context) ([]string, error) {
	if err := f.do("names", ""); err != nil {
		return nil, err
	}
	return f.sorted(f.names), nil
}

func (f *fakeWSL) Running(context.Context) ([]string, error) {
	if err := f.do("running", ""); err != nil {
		return nil, err
	}
	return f.sorted(f.running), nil
}

func (f *fakeWSL) sorted(m map[string]bool) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *fakeWSL) Keep(_ context.Context, name string) error {
	if err := f.do("keep", name); err != nil {
		return err
	}
	f.mu.Lock()
	if f.keepRuns {
		f.running[name] = true
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeWSL) GuestAddr(context.Context, string) (string, error) {
	if err := f.do("addr", ""); err != nil {
		return "", err
	}
	return f.addr, nil
}

func (f *fakeWSL) Exec(_ context.Context, s wsl.ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	f.mu.Lock()
	idx := len(f.execs)
	f.execs = append(f.execs, s)
	f.calls = append(f.calls, "exec "+strings.Join(s.Command, " "))
	err := f.fail["exec"]
	h := f.onExec
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if h == nil {
		return 0, nil
	}
	if stdin != nil {
		// Record what the command reads, whatever the handler does with it.
		var buf bytes.Buffer
		stdin = io.TeeReader(stdin, &buf)
		defer func() {
			_, _ = io.Copy(io.Discard, stdin)
			f.mu.Lock()
			f.stdins[idx] = buf.String()
			f.mu.Unlock()
		}()
	}
	return h(s, stdin, stdout, stderr)
}

// execsWith returns the commands run so far whose joined argv contains sub.
func (f *fakeWSL) execsWith(sub string) []wsl.ExecSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wsl.ExecSpec
	for _, s := range f.execs {
		if strings.Contains(strings.Join(s.Command, " "), sub) {
			out = append(out, s)
		}
	}
	return out
}

type fakePorts struct {
	fwd, unfwd []hyperv.Forward
	addr       string
	err        error
}

func (p *fakePorts) Forward(_ context.Context, addr string, f []hyperv.Forward) error {
	p.addr = addr
	p.fwd = append(p.fwd, f...)
	return p.err
}

func (p *fakePorts) Unforward(_ context.Context, f []hyperv.Forward) error {
	p.unfwd = append(p.unfwd, f...)
	return p.err
}

func newTestWSL2(t *testing.T) (*wsl2Backend, *fakeWSL, *fakePorts) {
	t.Helper()
	fake, ports := newFakeWSL(), &fakePorts{}
	b := newWSL2(t.TempDir(), fake, ports)
	b.hostArch, b.statePoll = "amd64", time.Millisecond
	t.Setenv(EnvBootTimeout, "2s")
	return b, fake, ports
}

// wslBundle writes an image bundle with the given manifest and files (name to
// content) and returns its directory.
func wslBundle(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

const rootfsManifest = `{"schema":1,"arch":"amd64","disk":"rootfs.tar.gz","disk_format":"rootfs"}`

func wslSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	return CreateSpec{
		ImagePath: wslBundle(t, rootfsManifest, map[string]string{"rootfs.tar.gz": "x"}),
		Config: config.Config{
			Name:      name,
			Resources: config.Resources{CPUs: 2, Memory: 512 * config.MiB, Disk: 4 * config.GiB},
		},
	}
}

func startedWSL2(t *testing.T, mod func(*CreateSpec)) (*wsl2Backend, *fakeWSL, *fakePorts) {
	t.Helper()
	b, fake, ports := newTestWSL2(t)
	spec := wslSpec(t, "web")
	if mod != nil {
		mod(&spec)
	}
	if _, err := b.Create(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	return b, fake, ports
}

func TestWSL2Identity(t *testing.T) {
	b, _, _ := newTestWSL2(t)
	if b.Name() != "wsl2" {
		t.Errorf("Name = %q", b.Name())
	}
	t.Setenv("BACKROOM_HOME", t.TempDir())
	d, err := newWSL2Default()
	if err != nil || d.Name() != "wsl2" {
		t.Errorf("newWSL2Default = %v, %v", d, err)
	}
}

func TestWSL2Create(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	ctx := context.Background()
	vm, err := b.Create(ctx, wslSpec(t, "web"))
	if err != nil || vm.ID != "web" {
		t.Fatalf("Create = %+v, %v", vm, err)
	}
	if fake.count("import backroom-web rootfs.tar.gz") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateCreated {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if _, err := b.Create(ctx, wslSpec(t, "web")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate Create err = %v", err)
	}
	// A distro that exists in WSL, whatever the state dir says.
	fake.names["backroom-other"] = true
	if _, err := b.Create(ctx, wslSpec(t, "other")); !errors.Is(err, ErrExists) {
		t.Errorf("Create over an existing distro err = %v", err)
	}
}

func TestWSL2CreateRefusals(t *testing.T) {
	cases := map[string]struct {
		mod  func(*CreateSpec)
		want string
		is   error
	}{
		"bad name":  {func(s *CreateSpec) { s.Config.Name = "Bad_Name" }, "invalid vm name", nil},
		"no image":  {func(s *CreateSpec) { s.ImagePath = "" }, "no image path", nil},
		"no bundle": {func(s *CreateSpec) { s.ImagePath = t.TempDir() }, "manifest", nil},
		"qcow2": {func(s *CreateSpec) {
			s.ImagePath = wslBundle(t, `{"schema":1,"arch":"amd64","disk":"d","disk_format":"qcow2"}`, map[string]string{"d": "x"})
		}, "root file system archive", nil},
		"kernel": {func(s *CreateSpec) {
			s.ImagePath = wslBundle(t, `{"schema":1,"arch":"amd64","kernel":"k"}`, map[string]string{"k": "x"})
		}, "root file system archive", nil},
		"windows": {func(s *CreateSpec) {
			s.ImagePath = wslBundle(t, `{"schema":1,"arch":"arm64","os":"windows","disk":"d","disk_format":"raw"}`, map[string]string{"d": "x"})
		}, "Linux guests", nil},
		"wrong arch": {func(s *CreateSpec) {
			s.ImagePath = wslBundle(t, `{"schema":1,"arch":"arm64","disk":"d","disk_format":"rootfs"}`, map[string]string{"d": "x"})
		}, "host is amd64", nil},
		"no network": {func(s *CreateSpec) { s.Config.Network.Mode = config.NetworkNone }, "network.mode none", ErrNotSupported},
		"udp": {func(s *CreateSpec) {
			s.Config.Ports = []config.Port{{Host: config.Single(53), Guest: config.Single(53), Protocol: "udp"}}
		}, "tcp only", ErrNotSupported},
		"win target": {func(s *CreateSpec) {
			s.Config.Mounts = []config.Mount{{Source: ".", Target: `C:\w`, Mode: config.MountCopy}}
		}, "Windows path", nil},
		"shell":      {func(s *CreateSpec) { s.Config.Provision = []config.Provision{{Name: "a", Run: "x", Shell: "cmd"}} }, "not available", nil},
		"bad source": {func(s *CreateSpec) { s.Config.Mounts = []config.Mount{{Source: "$BR_WSL_UNSET/x", Target: "/w"}} }, "BR_WSL_UNSET", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b, fake, _ := newTestWSL2(t)
			spec := wslSpec(t, "web")
			c.mod(&spec)
			_, err := b.Create(context.Background(), spec)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Create err = %v, want %q", err, c.want)
			}
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("err = %v, want %v", err, c.is)
			}
			if len(fake.names) != 0 {
				t.Error("a distro was imported")
			}
			if _, statErr := os.Stat(b.vmDir("web")); statErr == nil {
				t.Error("state dir left behind")
			}
		})
	}
}

func TestWSL2CreateCleansUp(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	fake.fail["import"] = errors.New("RegisterDistro failed")
	if _, err := b.Create(context.Background(), wslSpec(t, "web")); err == nil || !strings.Contains(err.Error(), "RegisterDistro") {
		t.Fatalf("Create err = %v", err)
	}
	if _, err := os.Stat(b.vmDir("web")); err == nil {
		t.Error("state dir left behind")
	}
	// A failed save unregisters the distro again.
	b, fake, _ = newTestWSL2(t)
	fake.fail = map[string]error{}
	spec := wslSpec(t, "web")
	if err := os.MkdirAll(filepath.Join(b.home, "wsl2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.home, "wsl2", "web"), nil, 0o600); err != nil { // a file where the dir goes
		t.Fatal(err)
	}
	if _, err := b.Create(context.Background(), spec); !errors.Is(err, ErrExists) {
		t.Errorf("Create err = %v", err)
	}
	if len(fake.names) != 0 {
		t.Error("distro imported despite the taken state dir")
	}
}

// WSL opens its welcome window on the host after an import while its first-use
// flag is unset and the new distro is the user's only one (decision 0050), so
// up, restore and branch all set the flag before they import.
func TestWSL2ImportsMarkWelcomeSeenFirst(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	b.markWelcomeSeen = func() error { return fake.do("mark-welcome-seen", "") }
	ctx := context.Background()
	if _, err := b.Create(ctx, wslSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "web", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "web", "copy"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range fake.calls {
		if c == "mark-welcome-seen" || strings.HasPrefix(c, "import ") {
			got = append(got, c)
		}
	}
	want := []string{
		"mark-welcome-seen", "import backroom-web rootfs.tar.gz",
		"mark-welcome-seen", "import backroom-web s1.tar",
		"mark-welcome-seen", "import backroom-copy branch.tar",
	}
	if !slices.Equal(got, want) {
		t.Errorf("flag and import calls = %q, want %q", got, want)
	}
}

// A flag that cannot be set only lets the window open, so the import goes on
// and the user is told why a window may appear.
func TestWSL2ImportGoesOnWhenTheWelcomeFlagFails(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	b.markWelcomeSeen = func() error { return errors.New("Access is denied.") }
	var warned []string
	b.warn = func(msg string) { warned = append(warned, msg) }
	if _, err := b.Create(context.Background(), wslSpec(t, "web")); err != nil {
		t.Fatalf("Create = %v", err)
	}
	if fake.count("import backroom-web rootfs.tar.gz") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "welcome window") || !strings.Contains(warned[0], "Access is denied.") {
		t.Errorf("warnings = %q", warned)
	}
}

func TestWSL2NamesError(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	fake.fail["names"] = errors.New("wsl.exe not found")
	if _, err := b.Create(context.Background(), wslSpec(t, "web")); err == nil {
		t.Error("Create ignored a failing wsl.exe")
	}
	if _, err := b.Status(context.Background(), "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status err = %v", err)
	}
}

func TestWSL2StartStop(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	ctx := context.Background()
	if fake.count("keep backroom-web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	st, err := b.Status(ctx, "web")
	if err != nil || st.State != StateRunning {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	// Starting again is a no-op.
	if err := b.Start(ctx, "web"); err != nil || fake.count("keep backroom-web") != 1 {
		t.Errorf("second Start = %v, calls %v", err, fake.calls)
	}
	list, err := b.List(ctx)
	if err != nil || len(list) != 1 || list[0].State != StateRunning {
		t.Errorf("List = %+v, %v", list, err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if fake.count("terminate backroom-web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("Status after Stop = %+v", st)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Errorf("second Stop = %v", err)
	}
}

func TestWSL2StatusNoticesADistroThatWentAway(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	delete(fake.running, "backroom-web")
	st, err := b.Status(context.Background(), "web")
	if err != nil || st.State != StateStopped {
		t.Errorf("Status = %+v, %v", st, err)
	}
	rec, _, _ := b.load("web")
	if rec.State != StateStopped {
		t.Errorf("record state = %q", rec.State)
	}
	delete(fake.names, "backroom-web")
	if err := b.Start(context.Background(), "web"); err == nil || !strings.Contains(err.Error(), "missing from WSL") {
		t.Errorf("Start of a missing distro = %v", err)
	}
}

func TestWSL2StartNotReady(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	ctx := context.Background()
	if _, err := b.Create(ctx, wslSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvBootTimeout, "100ms")
	fake.keepRuns = false // the keeper dies at once
	err := b.Start(ctx, "web")
	if err == nil || !strings.Contains(err.Error(), "did not become ready") || !strings.Contains(err.Error(), EnvBootTimeout) {
		t.Fatalf("Start err = %v", err)
	}
	if !GuestBooted(err) {
		t.Errorf("a guest that booted but never answered must be marked booted: %v", err)
	}
	if fake.count("terminate backroom-web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	// Running, but commands fail.
	fake.keepRuns = true
	fake.onExec = func(wsl.ExecSpec, io.Reader, io.Writer, io.Writer) (int, error) { return 1, nil }
	if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Errorf("Start err = %v", err)
	}
	// wsl.exe itself fails.
	fake.fail["keep"] = errors.New("no console")
	if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "no console") {
		t.Errorf("Start err = %v", err)
	}
	fake.fail["keep"] = nil
	fake.fail["running"] = errors.New("wsl died")
	if err := b.Start(ctx, "web"); err == nil {
		t.Error("Start ignored a failing list")
	}
}

func TestWSL2StopGraceful(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	ctx := context.Background()
	// The guest powers itself off when asked.
	fake.onExec = func(s wsl.ExecSpec, _ io.Reader, _, _ io.Writer) (int, error) {
		if strings.Contains(strings.Join(s.Command, " "), "systemctl poweroff") {
			fake.mu.Lock()
			delete(fake.running, "backroom-web")
			fake.mu.Unlock()
		}
		return 0, nil
	}
	if err := b.StopGraceful(ctx, "web", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(fake.execsWith("kill -s TERM")) != 1 {
		t.Errorf("execs = %v", fake.execs)
	}
	if st, _ := b.Status(ctx, "web"); st.State != StateStopped {
		t.Errorf("state = %v", st.State)
	}
	// A guest that ignores the request is terminated when the grace ends.
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	fake.onExec = nil
	before := fake.count("terminate backroom-web")
	start := time.Now()
	if err := b.StopGraceful(ctx, "web", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if fake.count("terminate backroom-web") != before+1 || time.Since(start) < 40*time.Millisecond {
		t.Errorf("not terminated after the grace: %v", fake.calls)
	}
	// A stopped VM and an unknown one.
	if err := b.StopGraceful(ctx, "web", time.Millisecond); err != nil {
		t.Errorf("StopGraceful of a stopped vm = %v", err)
	}
	if err := b.StopGraceful(ctx, "nope", time.Millisecond); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	fake.fail["running"] = errors.New("wsl died")
	if err := b.StopGraceful(ctx, "web", time.Millisecond); err == nil {
		t.Error("StopGraceful ignored a failing list")
	}
}

func TestWSL2StartSetsUpADistroStartedElsewhere(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	ctx := context.Background()
	if _, err := b.Create(ctx, wslSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	fake.running["backroom-web"] = true
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if fake.count("keep backroom-web") != 1 {
		t.Errorf("setup skipped for a distro started outside backroom: %v", fake.calls)
	}
	if rec, _, _ := b.load("web"); rec.State != StateRunning {
		t.Errorf("record state = %q", rec.State)
	}
}

func TestWSL2DeleteKeepsStateWhenListingFails(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	fake.fail["names"] = errors.New("wsl.exe failed")
	if err := b.Delete(context.Background(), "web"); err == nil {
		t.Fatal("Delete ignored a failing listing")
	}
	if _, err := os.Stat(b.vmDir("web")); err != nil {
		t.Errorf("state dir removed: %v", err)
	}
	if fake.count("unregister backroom-web") != 0 {
		t.Errorf("calls = %v", fake.calls)
	}
}

func TestWSL2Delete(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	ctx := context.Background()
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if fake.count("terminate backroom-web") != 1 || fake.count("unregister backroom-web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	if _, err := os.Stat(b.vmDir("web")); err == nil {
		t.Error("state dir left behind")
	}
	if err := b.Delete(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete err = %v", err)
	}
	// A distro that is already gone from WSL is not an error.
	b, fake, _ = startedWSL2(t, nil)
	delete(fake.names, "backroom-web")
	if err := b.Delete(ctx, "web"); err != nil {
		t.Errorf("Delete of a missing distro = %v", err)
	}
	// Failures surface.
	for _, op := range []string{"terminate", "unregister"} {
		b, fake, _ = startedWSL2(t, nil)
		fake.fail[op] = errors.New(op + " failed")
		if err := b.Delete(ctx, "web"); err == nil {
			t.Errorf("Delete ignored a failing %s", op)
		}
	}
}

func TestWSL2List(t *testing.T) {
	b, _, _ := newTestWSL2(t)
	ctx := context.Background()
	if l, err := b.List(ctx); err != nil || len(l) != 0 {
		t.Fatalf("empty List = %v, %v", l, err)
	}
	for _, n := range []string{"b", "a"} {
		if _, err := b.Create(ctx, wslSpec(t, n)); err != nil {
			t.Fatal(err)
		}
	}
	// Strays in the state dir are skipped.
	if err := os.WriteFile(filepath.Join(b.home, "wsl2", "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(b.home, "wsl2", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := b.List(ctx)
	if err != nil || len(l) != 2 || l[0].VM.Name != "a" || l[1].VM.Name != "b" {
		t.Errorf("List = %+v, %v", l, err)
	}
	if err := os.WriteFile(filepath.Join(b.home, "wsl2", "empty", "vm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(ctx); err == nil {
		t.Error("List ignored a corrupt record")
	}
	if _, err := b.Status(ctx, "empty"); err == nil {
		t.Error("Status ignored a corrupt record")
	}
	if _, err := b.Status(ctx, "../x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Status of a bad id = %v", err)
	}
}

func TestWSL2ScreenshotAndInputAreNotSupported(t *testing.T) {
	b, _, _ := startedWSL2(t, nil)
	ctx := context.Background()
	if _, err := b.Screenshot(ctx, "web"); !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "no display") {
		t.Errorf("Screenshot err = %v", err)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "type", Keys: "x"}); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Input err = %v", err)
	}
	if _, err := b.Screenshot(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Screenshot of an unknown vm = %v", err)
	}
	if err := b.Input(ctx, "nope", InputEvent{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Input of an unknown vm = %v", err)
	}
}

func TestWSL2ExecRequest(t *testing.T) {
	b, fake, _ := startedWSL2(t, func(s *CreateSpec) {
		s.Config.Env = map[string]string{"A": "file"}
		s.Config.Workdir = "/srv"
		s.Config.Secrets = []config.Secret{{Name: "TOKEN", FromEnv: "HOST_TOKEN"}}
	})
	useSecrets(t, map[string]string{"HOST_TOKEN": "s3cret"}, nil)
	fake.onExec = func(s wsl.ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		b, _ := io.ReadAll(stdin)
		_, _ = stdout.Write(append([]byte("out:"), b...))
		_, _ = stderr.Write([]byte("err"))
		return 3, nil
	}
	res, err := b.Exec(context.Background(), "web", ExecRequest{Command: []string{"cat"}, Env: map[string]string{"B": "req"}, Stdin: strings.NewReader("hi")})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || string(res.Stdout) != "out:hi" || string(res.Stderr) != "err" {
		t.Errorf("result = %+v", res)
	}
	got := fake.execs[len(fake.execs)-1]
	if got.Distro != "backroom-web" || got.Dir != "/srv" || got.User != "" || got.Env["A"] != "file" || got.Env["B"] != "req" || got.Env["TOKEN"] != "s3cret" {
		t.Errorf("spec = %+v", got)
	}
	for _, c := range fake.calls {
		if strings.Contains(c, "s3cret") {
			t.Errorf("secret in %q", c)
		}
	}
	assertNoSecretOnDisk(t, b.home, "s3cret")
}

func TestWSL2ExecErrors(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	ctx := context.Background()
	if _, err := b.Exec(ctx, "nope", ExecRequest{Command: []string{"x"}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm err = %v", err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{}); err == nil || !strings.Contains(err.Error(), "no command") {
		t.Errorf("empty command err = %v", err)
	}
	fake.fail["exec"] = errors.New("wsl.exe failed")
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); err == nil {
		t.Error("exec error swallowed")
	}
	fake.fail["exec"] = nil
	fake.fail["running"] = errors.New("wsl died")
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); err == nil {
		t.Error("list error swallowed")
	}
	fake.fail["running"] = nil
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"x"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped vm err = %v", err)
	}
	if err := b.Copy(ctx, "web", CopyRequest{}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Copy on a stopped vm err = %v", err)
	}
}

func TestWSL2ExecUser(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	fake.onExec = func(s wsl.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
		if strings.Join(s.Command, " ") == "id -nu 1000" {
			_, _ = stdout.Write([]byte("dev\n"))
		}
		if strings.Join(s.Command, " ") == "id -nu 4000" {
			return 1, nil
		}
		return 0, nil
	}
	ctx := context.Background()
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"id"}, User: "1000"}); err != nil {
		t.Fatal(err)
	}
	if got := fake.execs[len(fake.execs)-1].User; got != "dev" {
		t.Errorf("user = %q", got)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"id"}, User: "bob"}); err != nil {
		t.Fatal(err)
	}
	if got := fake.execs[len(fake.execs)-1].User; got != "bob" {
		t.Errorf("user = %q", got)
	}
	if _, err := b.Exec(ctx, "web", ExecRequest{Command: []string{"id"}, User: "4000"}); err == nil || !strings.Contains(err.Error(), "no user with id 4000") {
		t.Errorf("unknown uid err = %v", err)
	}
	fake.fail["exec"] = errors.New("x")
	if _, err := b.resolveUser(ctx, "web", "5"); err == nil {
		t.Error("resolveUser swallowed an error")
	}
}

func TestWSL2ExecStreamCancel(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	fake.onExec = func(wsl.ExecSpec, io.Reader, io.Writer, io.Writer) (int, error) { return 0, context.Canceled }
	var out bytes.Buffer
	if _, err := b.ExecStream(context.Background(), "web", ExecRequest{Command: []string{"sleep"}}, &out, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestWSL2ExecTTY(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	resize := make(chan TermSize, 2)
	resized := make(chan struct{})
	fake.onExec = func(s wsl.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
		if s.Command[0] == "script" {
			resize <- TermSize{Rows: 50, Cols: 100}
			resize <- TermSize{} // ignored
			<-resized
			_, _ = stdout.Write([]byte("tty out"))
			return 5, nil
		}
		if strings.Contains(strings.Join(s.Command, " "), "stty -F") {
			close(resized)
		}
		return 0, nil
	}
	var out bytes.Buffer
	code, err := b.ExecStream(context.Background(), "web", ExecRequest{
		Command: []string{"vim", "it's"}, TTY: true, Size: TermSize{Rows: 24, Cols: 80}, Resize: resize,
	}, &out, io.Discard)
	if err != nil || code != 5 || out.String() != "tty out" {
		t.Fatalf("ExecStream = %d, %q, %v", code, out.String(), err)
	}
	var script wsl.ExecSpec
	for _, s := range fake.execs {
		if s.Command[0] == "script" {
			script = s
		}
	}
	if script.Command[1] != "-qefc" || script.Command[3] != "/dev/null" {
		t.Fatalf("script command = %q", script.Command)
	}
	inner := script.Command[2]
	for _, want := range []string{"stty rows 24 cols 80", "exec 'vim' 'it'\\''s'", "tty > /tmp/.backroom-tty-"} {
		if !strings.Contains(inner, want) {
			t.Errorf("script %q lacks %q", inner, want)
		}
	}
	sttys := fake.execsWith("stty -F")
	if len(sttys) != 1 || sttys[0].Command[len(sttys[0].Command)-2] != "50" || sttys[0].Command[len(sttys[0].Command)-1] != "100" {
		t.Errorf("resize execs = %v", sttys)
	}
	if len(fake.execsWith("rm -f /tmp/.backroom-tty-")) != 1 {
		t.Errorf("terminal file not removed: %v", fake.calls)
	}
	// Without a size the terminal keeps the guest's default.
	fake.onExec = nil
	if _, err := b.ExecStream(context.Background(), "web", ExecRequest{Command: []string{"sh"}, TTY: true}, &out, nil); err != nil {
		t.Fatal(err)
	}
	var plain string
	for _, s := range fake.execs {
		if s.Command[0] == "script" {
			plain = s.Command[2]
		}
	}
	if strings.Contains(plain, "stty rows") {
		t.Errorf("script sets a size nobody asked for: %q", plain)
	}
}

func TestShellJoin(t *testing.T) {
	if got := shellJoin([]string{"echo", "a b", "it's", ""}); got != `'echo' 'a b' 'it'\''s' ''` {
		t.Errorf("shellJoin = %s", got)
	}
}

// tarOf builds a tar archive of name (a directory with one file when dir).
func tarOf(t *testing.T, top string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: top + "/f.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("hello"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarNames(t *testing.T, b []byte) []string {
	t.Helper()
	var names []string
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	return names
}

func TestWSL2CopyToGuest(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	src := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(src, 0o755); err != nil { //nolint:gosec // test dir
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("A"), 0o600); err != nil {
		t.Fatal(err)
	}
	guestIsDir := map[string]bool{"/srv": true}
	fake.onExec = func(s wsl.ExecSpec, stdin io.Reader, _, stderr io.Writer) (int, error) {
		switch {
		case s.Command[0] == "test":
			if guestIsDir[s.Command[2]] {
				return 0, nil
			}
			return 1, nil
		case strings.Contains(strings.Join(s.Command, " "), "tar -xf -"):
			_, _ = io.Copy(io.Discard, stdin)
			if s.Command[len(s.Command)-1] == "/fail" {
				_, _ = stderr.Write([]byte("tar: no space\n"))
				return 2, nil
			}
		}
		return 0, nil
	}
	ctx := context.Background()
	// Into an existing directory: named after the source.
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: "/srv", ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	extract := fake.execsWith("tar -xf -")
	if len(extract) != 1 || extract[0].Command[len(extract[0].Command)-1] != "/srv" || extract[0].User != "root" {
		t.Fatalf("extract = %+v", extract)
	}
	idx := slices.IndexFunc(fake.execs, func(s wsl.ExecSpec) bool { return strings.Contains(strings.Join(s.Command, " "), "tar -xf -") })
	if got := tarNames(t, []byte(fake.stdins[idx])); !slices.Equal(got, []string{"proj/", "proj/a.txt"}) {
		t.Errorf("archive = %v", got)
	}
	// As a new path: named after the target, extracted in its parent.
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: "/srv/copy", ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	extract = fake.execsWith("tar -xf -")
	if last := extract[len(extract)-1]; last.Command[len(last.Command)-1] != "/srv" {
		t.Errorf("parent = %v", last.Command)
	}
	idx = len(fake.execs) - 1
	for ; idx >= 0 && !strings.Contains(strings.Join(fake.execs[idx].Command, " "), "tar -xf -"); idx-- {
	}
	if got := tarNames(t, []byte(fake.stdins[idx])); got[0] != "copy/" {
		t.Errorf("archive = %v", got)
	}
	// Failures: a missing host path, a guest tar failure, a symlink in the tree.
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: filepath.Join(src, "missing"), GuestPath: "/srv", ToGuest: true}); err == nil {
		t.Error("missing host path accepted")
	}
	guestIsDir["/fail"] = true
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: "/fail", ToGuest: true}); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Errorf("tar failure err = %v", err)
	}
	fake.fail["exec"] = errors.New("wsl.exe failed")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: "/srv", ToGuest: true}); err == nil {
		t.Error("exec error swallowed")
	}
	fake.fail["exec"] = nil
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Skipf("cannot make a symlink here: %v", err)
	}
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: "/srv", ToGuest: true}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("symlink err = %v", err)
	}
}

func TestWSL2CopyFromGuest(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	fake.onExec = func(s wsl.ExecSpec, _ io.Reader, stdout, stderr io.Writer) (int, error) {
		if s.Command[0] != "tar" {
			return 0, nil
		}
		if s.Command[len(s.Command)-1] == "./missing" {
			_, _ = stderr.Write([]byte("tar: ./missing: Cannot stat\n"))
			return 2, nil
		}
		_, _ = stdout.Write(tarOf(t, "out"))
		return 0, nil
	}
	ctx := context.Background()
	dst := t.TempDir()
	if err := b.Copy(ctx, "web", CopyRequest{GuestPath: "/var/out", HostPath: dst}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "out", "f.txt")); err != nil || string(got) != "hello" { //nolint:gosec // test path
		t.Errorf("copied = %q, %v", got, err)
	}
	args := fake.execsWith("tar -cf")[0].Command
	if strings.Join(args, " ") != "tar -cf - -C /var ./out" {
		t.Errorf("tar args = %v", args)
	}
	if err := b.Copy(ctx, "web", CopyRequest{GuestPath: "/missing", HostPath: dst}); err == nil || !strings.Contains(err.Error(), "Cannot stat") {
		t.Errorf("missing guest path err = %v", err)
	}
	for _, p := range []string{"/", ".", ""} {
		if err := b.Copy(ctx, "web", CopyRequest{GuestPath: p, HostPath: dst}); err == nil {
			t.Errorf("guest path %q accepted", p)
		}
	}
	// An archive that tries to leave the destination is refused.
	fake.onExec = func(_ wsl.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
		tw := tar.NewWriter(stdout)
		_ = tw.WriteHeader(&tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Size: 1})
		_, _ = tw.Write([]byte("x"))
		_ = tw.Close()
		return 0, nil
	}
	if err := b.Copy(ctx, "web", CopyRequest{GuestPath: "/x", HostPath: dst}); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Errorf("unsafe archive err = %v", err)
	}
	fake.onExec = nil
	if err := b.Copy(ctx, "web", CopyRequest{GuestPath: "/x", HostPath: dst}); err == nil {
		t.Error("an empty archive was accepted")
	}
}

func TestWSL2SetupShareMounts(t *testing.T) {
	src := t.TempDir()
	var wslpaths []string
	fake := func(f *fakeWSL) {
		f.onExec = func(s wsl.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
			if s.Command[0] == "wslpath" {
				wslpaths = append(wslpaths, s.Command[2])
				_, _ = stdout.Write([]byte("/mnt/c/Users/me/work\n"))
			}
			return 0, nil
		}
	}
	b, f, _ := newTestWSL2(t)
	fake(f)
	spec := wslSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: src, Target: "/work"}, {Source: src, Target: "/ro", ReadOnly: true}}
	ctx := context.Background()
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	mounts := f.execsWith("mount -o")
	if len(mounts) != 2 {
		t.Fatalf("mount execs = %v", f.calls)
	}
	m := mounts[0].Command
	if m[len(m)-3] != "/mnt/c/Users/me/work" || m[len(m)-2] != "/work" || m[len(m)-1] != "bind" {
		t.Errorf("mount command = %q", m)
	}
	if m := mounts[1].Command; m[len(m)-1] != "bind,ro" {
		t.Errorf("read-only mount command = %q", m)
	}
	if len(wslpaths) != 2 || wslpaths[0] != src {
		t.Errorf("wslpath args = %v", wslpaths)
	}
	// Shares come back on every boot.
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(f.execsWith("mount -o")) != 4 {
		t.Errorf("shares not mounted again: %v", f.calls)
	}
}

func TestWSL2ShareMountFailures(t *testing.T) {
	src := t.TempDir()
	for name, h := range map[string]func(s wsl.ExecSpec, stdout io.Writer) (int, error){
		"wslpath fails": func(s wsl.ExecSpec, _ io.Writer) (int, error) {
			if s.Command[0] == "wslpath" {
				return 1, nil
			}
			return 0, nil
		},
		"mount fails": func(s wsl.ExecSpec, stdout io.Writer) (int, error) {
			switch {
			case s.Command[0] == "wslpath":
				_, _ = stdout.Write([]byte("/mnt/c/x\n"))
			case strings.Contains(strings.Join(s.Command, " "), "mount -o"):
				return 32, nil
			}
			return 0, nil
		},
		"exec fails": func(s wsl.ExecSpec, _ io.Writer) (int, error) {
			if s.Command[0] == "wslpath" {
				return 0, errors.New("wsl.exe failed")
			}
			return 0, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			b, f, _ := newTestWSL2(t)
			f.onExec = func(s wsl.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) { return h(s, stdout) }
			spec := wslSpec(t, "web")
			spec.Config.Mounts = []config.Mount{{Source: src, Target: "/work"}}
			if _, err := b.Create(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			if err := b.Start(context.Background(), "web"); err == nil {
				t.Fatal("Start succeeded")
			}
			if st, _ := b.Status(context.Background(), "web"); st.State == StateRunning {
				t.Error("VM left running")
			}
		})
	}
}

func TestWSL2CopyMountsAndProvisionRunOnce(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, fake, _ := newTestWSL2(t)
	ctx := context.Background()
	spec := wslSpec(t, "web")
	spec.Config.Mounts = []config.Mount{{Source: src, Target: "/opt/app", Mode: config.MountCopy, Owner: "dev"}}
	spec.Config.Provision = []config.Provision{
		{Name: "one", Run: "echo one", Env: map[string]string{"K": "v"}},
		{Name: "two", Run: "echo two", Shell: "bash", User: "dev"},
	}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(fake.execsWith("tar -xf -")) != 1 || len(fake.execsWith("chown -R -- dev /opt/app")) != 1 {
		t.Errorf("copy mount calls = %v", fake.calls)
	}
	steps := fake.execsWith("echo ")
	if len(steps) != 2 || steps[0].Env["K"] != "v" || steps[1].User != "dev" || steps[1].Command[0] != "/bin/bash" {
		t.Errorf("provision execs = %+v", steps)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if len(fake.execsWith("tar -xf -")) != 1 || len(fake.execsWith("echo ")) != 2 {
		t.Errorf("first-boot work repeated: %v", fake.calls)
	}
}

func TestWSL2SetupFailuresStopTheVM(t *testing.T) {
	src := t.TempDir()
	cases := map[string]struct {
		mod  func(*CreateSpec)
		exec func(s wsl.ExecSpec) (int, error)
		want string
	}{
		"provision step": {
			mod:  func(s *CreateSpec) { s.Config.Provision = []config.Provision{{Name: "boom", Run: "exit 4"}} },
			exec: func(s wsl.ExecSpec) (int, error) { return 4, nil },
			want: `provision step "boom" failed with exit code 4`,
		},
		"copy mount": {
			mod: func(s *CreateSpec) {
				s.Config.Mounts = []config.Mount{{Source: src, Target: "/opt/app", Mode: config.MountCopy}}
			},
			exec: func(s wsl.ExecSpec) (int, error) {
				if strings.Contains(strings.Join(s.Command, " "), "mkdir -p") {
					return 1, nil
				}
				return 0, nil
			},
			want: "copy " + src,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b, fake, _ := newTestWSL2(t)
			spec := wslSpec(t, "web")
			c.mod(&spec)
			ctx := context.Background()
			if _, err := b.Create(ctx, spec); err != nil {
				t.Fatal(err)
			}
			fake.onExec = func(s wsl.ExecSpec, _ io.Reader, _, _ io.Writer) (int, error) {
				if s.Command[0] == "/bin/sh" && len(s.Command) == 3 && s.Command[2] == "exit 0" {
					return 0, nil // the readiness probe
				}
				return c.exec(s)
			}
			err := b.Start(ctx, "web")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Start err = %v, want %q", err, c.want)
			}
			if fake.count("terminate backroom-web") == 0 {
				t.Error("the distro was not stopped")
			}
		})
	}
}

func TestWSL2Ports(t *testing.T) {
	b, fake, ports := newTestWSL2(t)
	ctx := context.Background()
	spec := wslSpec(t, "web")
	spec.Config.Ports = []config.Port{
		{Host: config.Single(8080), Guest: config.Single(8080)}, // WSL's own localhost forwarding
		{Host: config.PortRange{Start: 9000, End: 9001}, Guest: config.PortRange{Start: 80, End: 81}},
	}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	want := []hyperv.Forward{{Host: 9000, Guest: 80}, {Host: 9001, Guest: 81}}
	if !slices.Equal(ports.fwd, want) || ports.addr != "172.28.0.5" {
		t.Errorf("forwards = %v to %q", ports.fwd, ports.addr)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ports.unfwd, want) {
		t.Errorf("unforwarded = %v", ports.unfwd)
	}
	if err := b.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	// No guest address, a proxy failure, and an address lookup failure all fail Start.
	fake.addr = ""
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "no IPv4 address") {
		t.Errorf("no address err = %v", err)
	}
	fake.addr = "172.28.0.5"
	ports.err = errors.New("netsh: access denied")
	if err := b.Start(ctx, "web"); err == nil || !strings.Contains(err.Error(), "elevated") {
		t.Errorf("proxy err = %v", err)
	}
	ports.err = nil
	fake.fail["addr"] = errors.New("hostname failed")
	if err := b.Start(ctx, "web"); err == nil {
		t.Error("address error swallowed")
	}
	fake.fail["addr"] = nil
	ports.err = errors.New("netsh failed")
	if err := b.Stop(ctx, "web"); err == nil {
		t.Error("Unforward error swallowed")
	}
}

func TestWSL2Snapshots(t *testing.T) {
	b, fake, _ := startedWSL2(t, nil)
	ctx := context.Background()
	if _, err := b.Snapshot(ctx, "web", "s1"); !errors.Is(err, ErrRunning) {
		t.Errorf("Snapshot of a running vm err = %v", err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "bad name"); err == nil {
		t.Error("bad snapshot name accepted")
	}
	snap, err := b.Snapshot(ctx, "web", "s1")
	if err != nil || snap.Name != "s1" || snap.Created.IsZero() {
		t.Fatalf("Snapshot = %+v, %v", snap, err)
	}
	if fake.count("export backroom-web") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	file := filepath.Join(b.vmDir("web"), "snapshots", "s1.tar")
	if got, _ := os.ReadFile(file); string(got) != "tar of backroom-web" { //nolint:gosec // test path
		t.Errorf("archive = %q", got)
	}
	if _, err := b.Snapshot(ctx, "web", "s1"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate err = %v", err)
	}
	if _, err := b.Snapshot(ctx, "nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm err = %v", err)
	}
	list, err := b.Snapshots(ctx, "web")
	if err != nil || len(list) != 1 || list[0].Name != "s1" {
		t.Errorf("Snapshots = %+v, %v", list, err)
	}
	if _, err := b.Snapshots(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Snapshots of an unknown vm err = %v", err)
	}
	// A failed export leaves nothing.
	fake.fail["export"] = errors.New("export failed")
	if _, err := b.Snapshot(ctx, "web", "s2"); err == nil {
		t.Error("export error swallowed")
	}
	if _, err := os.Stat(b.snapshotFile(b.vmDir("web"), "s2") + ".tmp"); err == nil {
		t.Error("partial archive left behind")
	}
	fake.fail["export"] = nil
	// A distro that is gone from WSL.
	delete(fake.names, "backroom-web")
	if _, err := b.Snapshot(ctx, "web", "s3"); err == nil || !strings.Contains(err.Error(), "missing from WSL") {
		t.Errorf("err = %v", err)
	}
}

func TestWSL2Restore(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	ctx := context.Background()
	spec := wslSpec(t, "web")
	spec.Config.Provision = []config.Provision{{Name: "a", Run: "echo a"}}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	// Snapshot before the first boot: provision state is "not run".
	if _, err := b.Snapshot(ctx, "web", "clean"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := b.load("web"); !rec.Provisioned {
		t.Fatal("provision did not run")
	}
	if err := b.Restore(ctx, "web", "clean"); !errors.Is(err, ErrRunning) {
		t.Errorf("Restore of a running vm err = %v", err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "web", "clean"); err != nil {
		t.Fatal(err)
	}
	if fake.count("unregister backroom-web") != 1 || fake.count("import backroom-web s1.tar") != 0 || fake.count("import backroom-web clean.tar") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	rec, _, _ := b.load("web")
	if rec.Provisioned {
		t.Error("provision state not restored")
	}
	if err := b.Restore(ctx, "web", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("err = %v", err)
	}
	if err := b.Restore(ctx, "nope", "clean"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	fake.fail["import"] = errors.New("import failed")
	if err := b.Restore(ctx, "web", "clean"); err == nil || !strings.Contains(err.Error(), "run restore again") {
		t.Errorf("import failure err = %v", err)
	}
	if fake.names["backroom-web"] {
		t.Fatal("distro still registered after failed import")
	}
	fake.fail["import"] = nil
	if err := b.Restore(ctx, "web", "clean"); err != nil {
		t.Fatalf("retry after failed import: %v", err)
	}
	if !fake.names["backroom-web"] {
		t.Error("distro not re-imported by the retry")
	}
	fake.fail["unregister"] = errors.New("busy")
	if err := b.Restore(ctx, "web", "clean"); err == nil {
		t.Error("unregister error swallowed")
	}
}

func TestWSL2DeleteSnapshot(t *testing.T) {
	b, _, _ := newTestWSL2(t)
	ctx := context.Background()
	if _, err := b.Create(ctx, wslSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteSnapshot(ctx, "web", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.snapshotFile(b.vmDir("web"), "s1")); err == nil {
		t.Error("archive left behind")
	}
	if l, _ := b.Snapshots(ctx, "web"); len(l) != 0 {
		t.Errorf("Snapshots = %v", l)
	}
	if err := b.DeleteSnapshot(ctx, "web", "s1"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("err = %v", err)
	}
	if err := b.DeleteSnapshot(ctx, "nope", "s1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestWSL2Clone(t *testing.T) {
	b, fake, _ := newTestWSL2(t)
	ctx := context.Background()
	spec := wslSpec(t, "web")
	spec.Config.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "web", "copy"); !errors.Is(err, ErrRunning) {
		t.Errorf("Clone of a running vm err = %v", err)
	}
	if err := b.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "web", "s1"); err != nil {
		t.Fatal(err)
	}
	vm, err := b.Clone(ctx, "web", "copy")
	if err != nil || vm.ID != "copy" {
		t.Fatalf("Clone = %+v, %v", vm, err)
	}
	if !fake.names["backroom-copy"] || fake.count("import backroom-copy branch.tar") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
	if _, err := os.Stat(filepath.Join(b.vmDir("copy"), "branch.tar")); err == nil {
		t.Error("temporary archive left behind")
	}
	child, _, _ := b.load("copy")
	if child.State != StateCreated || len(child.Snapshots) != 0 || len(child.Ports) != 0 || child.ID != "copy" {
		t.Errorf("child record = %+v", child)
	}
	if st, _ := b.Status(ctx, "copy"); st.State != StateCreated {
		t.Errorf("child state = %v", st.State)
	}
	if _, err := b.Clone(ctx, "web", "copy"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate Clone err = %v", err)
	}
	if _, err := b.Clone(ctx, "web", "Bad Name"); err == nil {
		t.Error("bad name accepted")
	}
	if _, err := b.Clone(ctx, "nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	// A state dir that is taken, an export that fails and an import that fails.
	if err := os.Mkdir(b.vmDir("taken"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "web", "taken"); !errors.Is(err, ErrExists) {
		t.Errorf("taken dir err = %v", err)
	}
	fake.fail["export"] = errors.New("export failed")
	if _, err := b.Clone(ctx, "web", "x1"); err == nil {
		t.Error("export error swallowed")
	}
	fake.fail["export"], fake.fail["import"] = nil, errors.New("import failed")
	if _, err := b.Clone(ctx, "web", "x2"); err == nil {
		t.Error("import error swallowed")
	}
	for _, n := range []string{"x1", "x2"} {
		if _, err := os.Stat(b.vmDir(n)); err == nil {
			t.Errorf("state dir %s left behind", n)
		}
	}
	fake.fail["import"], fake.fail["names"] = nil, errors.New("names failed")
	if _, err := b.Clone(ctx, "web", "x3"); err == nil {
		t.Error("names error swallowed")
	}
}

func TestWSL2GuestImplementsAgentResponse(t *testing.T) {
	// The provision code reads agent.Response; keep the adapter honest.
	b, fake, _ := startedWSL2(t, nil)
	fake.onExec = func(_ wsl.ExecSpec, _ io.Reader, stdout, stderr io.Writer) (int, error) {
		_, _ = stdout.Write([]byte("o"))
		_, _ = stderr.Write([]byte("e"))
		return 2, nil
	}
	resp, err := b.guest("web").Exec(context.Background(), []string{"x"}, nil, "/d", "")
	want := agent.Response{ExitCode: 2, Stdout: []byte("o"), Stderr: []byte("e")}
	if err != nil || resp.ExitCode != want.ExitCode || string(resp.Stdout) != "o" || string(resp.Stderr) != "e" {
		t.Errorf("Exec = %+v, %v", resp, err)
	}
	if got := fake.execs[len(fake.execs)-1]; got.User != "root" || got.Dir != "/d" {
		t.Errorf("spec = %+v", got)
	}
}
