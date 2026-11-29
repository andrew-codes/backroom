package backend

import (
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

// useSecrets replaces the host secret source for one test.
func useSecrets(t *testing.T, env map[string]string, files map[string]string) {
	t.Helper()
	old := secretSource
	secretSource = config.SecretSource{
		LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		ReadFile: func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, &pathErr{p}
		},
	}
	t.Cleanup(func() { secretSource = old })
}

type pathErr struct{ p string }

func (e *pathErr) Error() string { return "open " + e.p + ": no such file or directory" }

func TestApplyExecDefaultsPrecedence(t *testing.T) {
	useSecrets(t, map[string]string{"HOST_TOKEN": "s3cret"}, nil)
	d := config.ExecDefaults{
		Env:     map[string]string{"A": "file", "B": "file"},
		Workdir: "/srv", User: "builder",
		Secrets: []config.Secret{{Name: "TOKEN", FromEnv: "HOST_TOKEN"}, {Name: "B", FromEnv: "HOST_TOKEN"}},
	}
	got, err := applyExecDefaults(d, ExecRequest{Command: []string{"x"}, Env: map[string]string{"A": "flag"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "flag", "B": "s3cret", "TOKEN": "s3cret"}
	if len(got.Env) != len(want) {
		t.Fatalf("env = %v", got.Env)
	}
	for k, v := range want {
		if got.Env[k] != v {
			t.Errorf("env[%s] = %q, want %q", k, got.Env[k], v)
		}
	}
	if got.Dir != "/srv" || got.User != "builder" {
		t.Errorf("dir/user = %q/%q", got.Dir, got.User)
	}

	got, err = applyExecDefaults(d, ExecRequest{Dir: "/tmp", User: "root"})
	if err != nil || got.Dir != "/tmp" || got.User != "root" {
		t.Errorf("request overrides: %+v, %v", got, err)
	}
}

func TestApplyExecDefaultsEmpty(t *testing.T) {
	got, err := applyExecDefaults(config.ExecDefaults{}, ExecRequest{Command: []string{"x"}})
	if err != nil || got.Env != nil || got.Dir != "" || got.User != "" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestApplyExecDefaultsMissingSecret(t *testing.T) {
	useSecrets(t, nil, nil)
	d := config.ExecDefaults{Secrets: []config.Secret{{Name: "T", FromEnv: "NOPE"}, {Name: "F", FromFile: "/no/file"}}}
	_, err := applyExecDefaults(d, ExecRequest{})
	if err == nil || !strings.Contains(err.Error(), "NOPE is not set") || !strings.Contains(err.Error(), "/no/file") {
		t.Errorf("err = %v", err)
	}
}

func TestApplyExecDefaultsSkipSecrets(t *testing.T) {
	useSecrets(t, nil, nil)
	d := config.ExecDefaults{
		Env:     map[string]string{"A": "file"},
		Workdir: "/srv", User: "builder",
		Secrets: []config.Secret{{Name: "T", FromEnv: "UNSET"}},
	}
	got, err := applyExecDefaults(d, ExecRequest{Command: []string{"x"}, SkipSecrets: true})
	if err != nil {
		t.Fatalf("unset secret must not matter: %v", err)
	}
	if got.Env["A"] != "file" || len(got.Env) != 1 || got.Dir != "/srv" || got.User != "builder" {
		t.Errorf("got %+v", got)
	}
}
