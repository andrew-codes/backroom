package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// fakeBackend is an in-memory backend that records what the CLI asks of it.
type fakeBackend struct {
	backend.Backend
	vms     map[string]backend.State
	created []backend.CreateSpec
	exec    backend.ExecResult
	png     []byte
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

func (f *fakeBackend) Exec(context.Context, string, backend.ExecRequest) (backend.ExecResult, error) {
	return f.exec, nil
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
	if code, _, errText = execWith(t, d, "exec", "--env", "bad", "demo", "--", "true"); code != ExitError || !strings.Contains(errText, "KEY=VALUE") {
		t.Fatalf("bad env: code=%d err=%q", code, errText)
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
