package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// fakeBackend is an in-memory backend that records what the CLI asks of it.
type fakeBackend struct {
	backend.Backend
	vms     map[string]backend.State
	created []backend.CreateSpec
	exec    backend.ExecResult
	execReq backend.ExecRequest
	png     []byte
	copied  []copyCall
}

type copyCall struct {
	id  string
	req backend.CopyRequest
}

func newFake() *fakeBackend {
	return &fakeBackend{Backend: backend.NewStub("fake"), vms: map[string]backend.State{}}
}

func (f *fakeBackend) deps(t *testing.T, store image.Store) Deps {
	t.Helper()
	return Deps{
		Backend: func() (backend.Backend, error) { return f, nil },
		Images:  func() (image.Store, error) { return store, nil },
	}
}

func (f *fakeBackend) Create(_ context.Context, spec backend.CreateSpec) (backend.VM, error) {
	f.created = append(f.created, spec)
	f.vms[spec.Config.Name] = backend.StateCreated
	return backend.VM{ID: spec.Config.Name, Name: spec.Config.Name}, nil
}

func (f *fakeBackend) Start(_ context.Context, id string) error {
	if _, ok := f.vms[id]; !ok {
		return backend.ErrNotFound
	}
	f.vms[id] = backend.StateRunning
	return nil
}

func (f *fakeBackend) Delete(_ context.Context, id string) error {
	if _, ok := f.vms[id]; !ok {
		return fmt.Errorf("%w: %q", backend.ErrNotFound, id)
	}
	delete(f.vms, id)
	return nil
}

func (f *fakeBackend) Status(_ context.Context, id string) (backend.Status, error) {
	st, ok := f.vms[id]
	if !ok {
		return backend.Status{}, fmt.Errorf("%w: %q", backend.ErrNotFound, id)
	}
	return backend.Status{VM: backend.VM{ID: id, Name: id}, State: st}, nil
}

func (f *fakeBackend) List(context.Context) ([]backend.Status, error) {
	out := []backend.Status{}
	for id, st := range f.vms {
		out = append(out, backend.Status{VM: backend.VM{ID: id, Name: id}, State: st})
	}
	return out, nil
}

func (f *fakeBackend) Exec(_ context.Context, _ string, req backend.ExecRequest) (backend.ExecResult, error) {
	f.execReq = req
	return f.exec, nil
}

func (f *fakeBackend) Copy(_ context.Context, id string, req backend.CopyRequest) error {
	f.copied = append(f.copied, copyCall{id, req})
	return nil
}

func (f *fakeBackend) ExecStream(_ context.Context, _ string, req backend.ExecRequest, stdout, stderr io.Writer) (int, error) {
	f.execReq = req
	_, _ = stdout.Write(f.exec.Stdout)
	_, _ = stderr.Write(f.exec.Stderr)
	return f.exec.ExitCode, nil
}

func (f *fakeBackend) Screenshot(context.Context, string) ([]byte, error) { return f.png, nil }

// bundle returns a minimal valid image archive.
func bundle(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{
		"manifest.json": `{"schema":1,"arch":"amd64","kernel":"vmlinuz"}`,
		"vmlinuz":       "kernel",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	p := filepath.Join(t.TempDir(), "img.tar")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVMLifecycle(t *testing.T) {
	f := newFake()
	store := image.Store{Root: t.TempDir()}
	d := f.deps(t, store)
	cfg := writeConfig(t, validYAML)

	// Without the image, up fails before creating anything.
	code, _, errText := execWith(t, d, "--config", cfg, "-o", "json", "up")
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil || body.Error.Code != codeNotFound || len(f.created) != 0 {
		t.Fatalf("up without image: code=%d err=%q", code, errText)
	}

	code, out, errText := execWith(t, d, "image", "import", bundle(t), "base:latest")
	if code != ExitOK || !strings.HasPrefix(out, "base:latest sha256:") {
		t.Fatalf("import: code=%d out=%q err=%q", code, out, errText)
	}

	code, out, errText = execWith(t, d, "--config", cfg, "up")
	if code != ExitOK || out != "demo: running\n" {
		t.Fatalf("up: code=%d out=%q err=%q", code, out, errText)
	}
	if len(f.created) != 1 || f.created[0].ImagePath == "" || f.created[0].Config.Name != "demo" {
		t.Fatalf("created = %+v", f.created)
	}

	// up is idempotent: it does not create the VM twice.
	if code, _, _ = execWith(t, d, "--config", cfg, "up"); code != ExitOK || len(f.created) != 1 {
		t.Fatalf("second up: code=%d created=%d", code, len(f.created))
	}

	code, out, _ = execWith(t, d, "--config", cfg, "-o", "json", "status")
	var st backend.Status
	if code != ExitOK || json.Unmarshal([]byte(out), &st) != nil || st.State != backend.StateRunning || st.VM.Name != "demo" {
		t.Fatalf("status: code=%d out=%q", code, out)
	}

	code, out, _ = execWith(t, d, "list")
	if code != ExitOK || !strings.Contains(out, "NAME") || !strings.Contains(out, "demo") || !strings.Contains(out, "running") {
		t.Fatalf("list: code=%d out=%q", code, out)
	}
	code, out, _ = execWith(t, d, "-o", "json", "ls")
	var list struct{ VMs []backend.Status }
	if code != ExitOK || json.Unmarshal([]byte(out), &list) != nil || len(list.VMs) != 1 {
		t.Fatalf("ls json: code=%d out=%q", code, out)
	}

	code, out, _ = execWith(t, d, "--config", cfg, "down")
	if code != ExitOK || out != "demo: deleted\n" || len(f.vms) != 0 {
		t.Fatalf("down: code=%d out=%q", code, out)
	}
	code, _, errText = execWith(t, d, "status", "demo")
	if code != ExitError || !strings.Contains(errText, "vm not found") {
		t.Fatalf("status after down: code=%d err=%q", code, errText)
	}
}

func TestExecPropagatesExitCode(t *testing.T) {
	f := newFake()
	f.exec = backend.ExecResult{ExitCode: 3, Stdout: []byte("out"), Stderr: []byte("err")}
	d := f.deps(t, image.Store{Root: t.TempDir()})

	code, out, errText := execWith(t, d, "exec", "demo", "--", "false")
	if code != 3 || out != "out" || errText != "err" {
		t.Fatalf("text: code=%d out=%q err=%q", code, out, errText)
	}
	code, out, errText = execWith(t, d, "-o", "json", "exec", "demo", "false", "-x")
	var res struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
	}
	if code != 3 || errText != "" || json.Unmarshal([]byte(out), &res) != nil || res.ExitCode != 3 || res.Stdout != "out" {
		t.Fatalf("json: code=%d out=%q err=%q", code, out, errText)
	}

	f.exec = backend.ExecResult{Stdout: []byte("ok")}
	if code, out, _ = execWith(t, d, "exec", "--env", "A=1", "--dir", "/tmp", "demo", "--", "true"); code != ExitOK || out != "ok" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if code, _, _ = execWith(t, d, "exec", "--user", "builder", "--dir", "/w", "demo", "--", "id"); code != ExitOK || f.execReq.User != "builder" || f.execReq.Dir != "/w" {
		t.Fatalf("user/dir: code=%d req=%+v", code, f.execReq)
	}
	if code, _, errText = execWith(t, d, "exec", "--env", "bad", "demo", "--", "true"); code != ExitError || !strings.Contains(errText, "KEY=VALUE") {
		t.Fatalf("bad env: code=%d err=%q", code, errText)
	}
}

func TestCp(t *testing.T) {
	f := newFake()
	d := f.deps(t, image.Store{Root: t.TempDir()})
	for _, tc := range []struct {
		args []string
		want copyCall
	}{
		{[]string{"a.txt", "demo:/tmp/a.txt"}, copyCall{"demo", backend.CopyRequest{HostPath: "a.txt", GuestPath: "/tmp/a.txt", ToGuest: true}}},
		{[]string{"demo:/var/log", "./logs"}, copyCall{"demo", backend.CopyRequest{HostPath: "./logs", GuestPath: "/var/log"}}},
		// A host path with a colon, or a name that is not a VM name, stays a host path.
		{[]string{"./a:b", "vm-1:rel/dir"}, copyCall{"vm-1", backend.CopyRequest{HostPath: "./a:b", GuestPath: "rel/dir", ToGuest: true}}},
		{[]string{"Bad_Name:x", "vm2:/y"}, copyCall{"vm2", backend.CopyRequest{HostPath: "Bad_Name:x", GuestPath: "/y", ToGuest: true}}},
	} {
		f.copied = nil
		code, out, errText := execWith(t, d, append([]string{"cp"}, tc.args...)...)
		if code != ExitOK || len(f.copied) != 1 || f.copied[0] != tc.want || out != tc.args[0]+" -> "+tc.args[1]+"\n" {
			t.Errorf("%v: code=%d out=%q err=%q copied=%+v", tc.args, code, out, errText, f.copied)
		}
	}

	code, out, _ := execWith(t, d, "-o", "json", "cp", "x", "demo:/y")
	var res struct {
		Name   string `json:"name"`
		Copied bool   `json:"copied"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &res) != nil || res.Name != "demo" || !res.Copied {
		t.Errorf("json: code=%d out=%q", code, out)
	}

	for name, args := range map[string][]string{
		"no vm side":    {"a", "b"},
		"two vm sides":  {"a:/x", "b:/y"},
		"empty vm path": {"a", "demo:"},
	} {
		if code, _, errText := execWith(t, d, append([]string{"cp"}, args...)...); code != ExitError || !strings.Contains(errText, "cp:") {
			t.Errorf("%s: code=%d err=%q", name, code, errText)
		}
	}
}

func TestScreenshot(t *testing.T) {
	f := newFake()
	f.png = []byte("\x89PNG fake")
	d := f.deps(t, image.Store{Root: t.TempDir()})

	code, out, _ := execWith(t, d, "screenshot", "demo")
	if code != ExitOK || out != string(f.png) {
		t.Fatalf("stdout: code=%d out=%q", code, out)
	}
	file := filepath.Join(t.TempDir(), "s.png")
	code, out, _ = execWith(t, d, "-o", "json", "screenshot", "demo", "--file", file)
	got, err := os.ReadFile(file)
	if code != ExitOK || err != nil || !bytes.Equal(got, f.png) || !strings.Contains(out, `"bytes": 9`) {
		t.Fatalf("file: code=%d out=%q err=%v", code, out, err)
	}
	if code, _, errText := execWith(t, d, "-o", "json", "screenshot", "demo"); code != ExitError || !strings.Contains(errText, "--file") {
		t.Fatalf("json without file: code=%d err=%q", code, errText)
	}
}

func TestImageImportAndList(t *testing.T) {
	store := image.Store{Root: t.TempDir()}
	d := newFake().deps(t, store)
	bundlePath := bundle(t)

	code, out, errText := execWith(t, d, "-o", "json", "image", "import", bundlePath, "registry/base:v1")
	var e image.Entry
	if code != ExitOK || json.Unmarshal([]byte(out), &e) != nil || e.Name != "registry/base" || e.Tag != "v1" {
		t.Fatalf("import: code=%d out=%q err=%q", code, out, errText)
	}
	code, out, _ = execWith(t, d, "image", "ls")
	if code != ExitOK || !strings.Contains(out, "registry/base") || !strings.Contains(out, e.Digest) {
		t.Fatalf("ls: code=%d out=%q", code, out)
	}
	code, out, _ = execWith(t, d, "-o", "json", "image", "ls")
	var list struct{ Images []image.Entry }
	if code != ExitOK || json.Unmarshal([]byte(out), &list) != nil || len(list.Images) != 1 {
		t.Fatalf("ls json: code=%d out=%q", code, out)
	}
	code, _, errText = execWith(t, d, "image", "import", bundlePath, "base:v1", "--digest", "sha256:"+strings.Repeat("0", 64))
	if code != ExitError || !strings.Contains(errText, "digest mismatch") {
		t.Fatalf("digest mismatch: code=%d err=%q", code, errText)
	}
}

func TestSplitImageName(t *testing.T) {
	for in, want := range map[string][2]string{
		"base":             {"base", ""},
		"base:1.2":         {"base", "1.2"},
		"reg/ubuntu:24.04": {"reg/ubuntu", "24.04"},
	} {
		if n, tag := splitImageName(in); n != want[0] || tag != want[1] {
			t.Errorf("%q = %q, %q", in, n, tag)
		}
	}
}

func TestVMCommandErrors(t *testing.T) {
	f := newFake()
	store := image.Store{Root: t.TempDir()}
	d := f.deps(t, store)
	missingCfg := filepath.Join(t.TempDir(), "none.yaml")
	cfg := writeConfig(t, validYAML)

	for name, args := range map[string][]string{
		"down without name or config":   {"-c", missingCfg, "down"},
		"status without name or config": {"-c", missingCfg, "status"},
		"status of unknown vm":          {"status", "ghost"},
		"down of unknown vm":            {"down", "ghost"},
		"up without config":             {"-c", missingCfg, "up"},
		"import missing file":           {"image", "import", filepath.Join(t.TempDir(), "nope.tar"), "a:1"},
		"import bad name":               {"image", "import", bundle(t), "Bad Name:1"},
		"exec with no command":          {"exec", "demo", "--"},
		"screenshot to unwritable path": {"screenshot", "demo", "--file", filepath.Join(t.TempDir(), "no", "dir", "s.png")},
	} {
		t.Run(name, func(t *testing.T) {
			if code, _, errText := execWith(t, d, args...); code != ExitError || errText == "" {
				t.Fatalf("code=%d err=%q", code, errText)
			}
		})
	}
	if len(f.created) != 0 {
		t.Errorf("failed commands must not create VMs: %+v", f.created)
	}

	// up reports a failure to start, after creating the VM.
	if code, _, _ := execWith(t, d, "image", "import", bundle(t), "base:latest"); code != ExitOK {
		t.Fatal("import failed")
	}
	bad := Deps{
		Backend: func() (backend.Backend, error) { return &startFails{newFake()}, nil },
		Images:  func() (image.Store, error) { return store, nil },
	}
	if code, _, errText := execWith(t, bad, "-c", cfg, "up"); code != ExitError || !strings.Contains(errText, "no kvm today") {
		t.Fatalf("up with failing start: code=%d err=%q", code, errText)
	}

	// A store that cannot be opened fails image commands and up alike.
	broken := Deps{
		Backend: d.Backend,
		Images:  func() (image.Store, error) { return image.Store{}, errors.New("store is gone") },
	}
	for _, args := range [][]string{{"image", "ls"}, {"image", "import", bundle(t), "a:1"}, {"-c", cfg, "up"}} {
		if code, _, errText := execWith(t, broken, args...); code != ExitError || !strings.Contains(errText, "store is gone") {
			t.Errorf("%v: code=%d err=%q", args, code, errText)
		}
	}
}

type startFails struct{ *fakeBackend }

func (s *startFails) Start(context.Context, string) error { return errors.New("no kvm today") }

func TestImageImportURL(t *testing.T) {
	data, err := os.ReadFile(bundle(t))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer srv.Close()
	d := newFake().deps(t, image.Store{Root: t.TempDir()})
	code, out, errText := execWith(t, d, "image", "import", srv.URL+"/img.tar", "web:1")
	if code != ExitOK || !strings.HasPrefix(out, "web:1 sha256:") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errText)
	}
}

func TestErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
		exit int
	}{
		{fmt.Errorf("x: %w", backend.ErrExists), codeExists, ExitError},
		{fmt.Errorf("x: %w", backend.ErrNotFound), codeNotFound, ExitError},
		{fmt.Errorf("x: %w", backend.ErrNotSupported), codeNotSupported, ExitError},
		{fmt.Errorf("x: %w", backend.ErrNotImplemented), codeNotImplemented, ExitNotImplemented},
		{fmt.Errorf("x: %w", image.ErrNotFound), codeNotFound, ExitError},
		{fmt.Errorf("x: %w", backend.ErrNotSupported), codeNotSupported, ExitError},
		{fmt.Errorf("x: %w", backend.ErrNotImplemented), codeNotImplemented, ExitNotImplemented},
		{errors.New("other"), codeError, ExitError},
	} {
		if code, _, exit := classify(tc.err); code != tc.code || exit != tc.exit {
			t.Errorf("classify(%v) = %s, %d", tc.err, code, exit)
		}
	}
	if got := (&exitError{code: 7}).Error(); got != "exit status 7" {
		t.Errorf("Error() = %q", got)
	}
}

func TestDefaultStoreUsesHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BACKROOM_HOME", home)
	s, err := defaultStore()
	if err != nil || s.Root != filepath.Join(home, "images") {
		t.Fatalf("store = %+v, %v", s, err)
	}
}

// ownsImages is a backend that keeps its own images, like macOS vz.
type ownsImages struct{ *fakeBackend }

func (ownsImages) OwnsImages(config.Config) bool { return true }

func TestUpSkipsTheSharedStoreForBackendsThatOwnImages(t *testing.T) {
	f := &ownsImages{newFake()}
	// The shared bundle store is empty: Resolve would fail with not_found.
	d := Deps{
		Backend: func() (backend.Backend, error) { return f, nil },
		Images:  func() (image.Store, error) { return image.Store{Root: t.TempDir()}, nil },
	}
	cfg := filepath.Join(t.TempDir(), "backroom.yaml")
	if err := os.WriteFile(cfg, []byte("version: 1\nname: mac1\nimage: {name: macos, tag: latest}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	d.Out, d.Err = &out, &errb
	if code := run([]string{"-c", cfg, "up"}, d); code != ExitOK {
		t.Fatalf("up code %d: %s", code, errb.String())
	}
	if len(f.created) != 1 || f.created[0].ImagePath != "" {
		t.Errorf("want one create with no resolved image path, got %+v", f.created)
	}
	// The same definition on a backend that does not own images still needs the store.
	g := newFake()
	d.Backend = func() (backend.Backend, error) { return g, nil }
	errb.Reset()
	if code := run([]string{"-c", cfg, "up"}, d); code == ExitOK || !strings.Contains(errb.String(), "macos") {
		t.Errorf("shared-store backend must still fail on a missing image: code %d %q", code, errb.String())
	}
}
