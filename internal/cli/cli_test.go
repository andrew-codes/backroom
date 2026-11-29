package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

const validYAML = "version: 1\nname: demo\nimage: {name: base, tag: latest}\n"

// exec runs the CLI against the stub backend and an empty temporary image store.
func exec(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return execWith(t, Deps{Backend: func() (backend.Backend, error) { return backend.NewStub("test"), nil }}, args...)
}

func execWith(t *testing.T, d Deps, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	d.Out, d.Err = &out, &errb
	if d.Images == nil {
		store := image.Store{Root: t.TempDir()}
		d.Images = func() (image.Store, error) { return store, nil }
	}
	code = run(args, d)
	return code, out.String(), errb.String()
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "backroom.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVersion(t *testing.T) {
	code, out, _ := exec(t, "version")
	if code != ExitOK || !strings.HasPrefix(out, "backroom ") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	code, out, _ = exec(t, "version", "-o", "json")
	var info map[string]string
	if code != ExitOK || json.Unmarshal([]byte(out), &info) != nil {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if info["os"] != runtime.GOOS || info["arch"] != runtime.GOARCH {
		t.Errorf("unexpected info %v", info)
	}
}

func TestConfigValidate(t *testing.T) {
	p := writeConfig(t, validYAML)

	code, out, _ := exec(t, "config", "validate", p)
	if code != ExitOK || !strings.Contains(out, "valid") {
		t.Fatalf("text: code=%d out=%q", code, out)
	}

	code, out, _ = exec(t, "--config", p, "--output", "json", "config", "validate")
	var res struct {
		Valid  bool           `json:"valid"`
		Config map[string]any `json:"config"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &res) != nil || !res.Valid || res.Config["name"] != "demo" {
		t.Fatalf("json: code=%d out=%q", code, out)
	}
}

func TestConfigValidateInvalid(t *testing.T) {
	p := writeConfig(t, "version: 1\nname: BAD\nimage: {name: base}\n")

	code, _, errText := exec(t, "config", "validate", p)
	if code != ExitError || !strings.Contains(errText, "error: invalid config") {
		t.Fatalf("text: code=%d err=%q", code, errText)
	}

	code, _, errText = exec(t, "-o", "json", "config", "validate", p)
	var body errorBody
	if code != ExitError || json.Unmarshal([]byte(errText), &body) != nil {
		t.Fatalf("json: code=%d err=%q", code, errText)
	}
	if body.Error.Code != codeInvalidConfig || len(body.Error.Details) < 2 {
		t.Errorf("unexpected body %+v", body)
	}
}

func TestConfigValidateMissingFile(t *testing.T) {
	code, _, errText := exec(t, "config", "validate", filepath.Join(t.TempDir(), "nope.yaml"))
	if code != ExitError || !strings.Contains(errText, "read config") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
}

func TestStubCommandsReturnNotImplemented(t *testing.T) {
	p := writeConfig(t, validYAML)
	tests := [][]string{
		{"image", "pull", "base:latest"},
		{"--config", p, "up"},
		{"down", "demo"},
		{"--config", p, "down"},
		{"status", "demo"},
		{"ls"},
		{"list"},
		{"exec", "demo", "--", "echo", "hi"},
		{"cp", "a.txt", "demo:/tmp/a.txt"},
		{"screenshot", "demo", "--file", "x.png"},
		{"snapshot", "create", "s", "demo"},
		{"snapshot", "ls", "demo"},
		{"snapshot", "rm", "s", "demo"},
		{"restore", "s", "demo"},
		{"branch", "kid", "demo"},
		{"input", "key", "demo", "enter"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, _, errText := exec(t, args...)
			if code != ExitNotImplemented || !strings.Contains(errText, "not implemented") {
				t.Fatalf("code=%d err=%q", code, errText)
			}
			code, _, errText = exec(t, append([]string{"-o", "json"}, args...)...)
			var body errorBody
			if code != ExitNotImplemented || json.Unmarshal([]byte(errText), &body) != nil {
				t.Fatalf("json: code=%d err=%q", code, errText)
			}
			if body.Error.Code != codeNotImplemented {
				t.Errorf("code = %q", body.Error.Code)
			}
		})
	}
}

func TestUpRejectsInvalidConfigBeforeBackend(t *testing.T) {
	p := writeConfig(t, "version: 9\n")
	code, _, _ := exec(t, "--config", p, "up")
	if code != ExitError {
		t.Fatalf("code=%d", code)
	}
}

func TestBackendError(t *testing.T) {
	var out, errb bytes.Buffer
	boom := errors.New("boom")
	code := run([]string{"ls"}, Deps{Out: &out, Err: &errb, Backend: func() (backend.Backend, error) { return nil, boom }})
	if code != ExitError || !strings.Contains(errb.String(), "boom") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

func TestInvalidOutputFlag(t *testing.T) {
	code, _, errText := exec(t, "-o", "yaml", "version")
	if code != ExitError || !strings.Contains(errText, "invalid --output") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"nope"}, {"exec"}, {"version", "extra"}, {"cp", "a"}} {
		if code, _, _ := exec(t, args...); code != ExitError {
			t.Errorf("%v: code=%d, want %d", args, code, ExitError)
		}
	}
}

func TestExecuteUsesProcessWriters(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Execute([]string{"version"}, &out, &errb); code != ExitOK || out.Len() == 0 {
		t.Fatalf("code=%d out=%q", code, out.String())
	}
}
