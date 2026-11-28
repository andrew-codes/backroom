package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const execBase = `version: 1
name: dev
image: {name: ubuntu, tag: "24.04"}
`

func TestParseExecFields(t *testing.T) {
	c, err := Parse([]byte(execBase + `
env: {LANG: C.UTF-8}
workdir: /work
user: builder
secrets:
  - {name: API_TOKEN, from_env: HOST_API_TOKEN}
  - {name: DEPLOY_KEY, from_file: secrets/key}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := c.ExecDefaults()
	if d.Workdir != "/work" || d.User != "builder" || d.Env["LANG"] != "C.UTF-8" || len(d.Secrets) != 2 || d.IsZero() {
		t.Errorf("defaults = %+v", d)
	}
	if (ExecDefaults{}).IsZero() != true {
		t.Error("zero defaults should be zero")
	}
}

func TestValidateExecProblems(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"bad env name":   {"env: {\"1X\": a}", "env: \"1X\""},
		"bad secret":     {"secrets: [{name: \"a b\", from_env: X}]", "secrets[0].name"},
		"dup secret":     {"secrets: [{name: A, from_env: X}, {name: A, from_env: Y}]", "duplicate secret"},
		"in env too":     {"env: {A: v}\nsecrets: [{name: A, from_env: X}]", "also set in env"},
		"no source":      {"secrets: [{name: A}]", "one of from_env or from_file"},
		"two sources":    {"secrets: [{name: A, from_env: X, from_file: /f}]", "mutually exclusive"},
		"bad from_env":   {"secrets: [{name: A, from_env: \"x y\"}]", "from_env"},
		"relative dir":   {"workdir: work", "absolute guest path"},
		"bad user":       {"user: \"a b\"", "user name or numeric id"},
		"unknown secret": {"secrets: [{name: A, value: hunter2}]", "value"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(execBase + tc.yaml + "\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	for _, ok := range []string{"workdir: C:\\work", "workdir: D:/work", "user: DOM\\bob", "user: \"1000\"", "user: me@example.com"} {
		if _, err := Parse([]byte(execBase + ok + "\n")); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

func TestResolveSecrets(t *testing.T) {
	d := ExecDefaults{Secrets: []Secret{{Name: "A", FromEnv: "HA"}, {Name: "B", FromFile: "/f"}, {Name: "C", FromFile: "/g"}}}
	got, err := d.Resolve(SecretSource{
		LookupEnv: func(string) (string, bool) { return "va", true },
		ReadFile: func(p string) ([]byte, error) {
			if p == "/f" {
				return []byte("vb\r\n"), nil
			}
			return []byte("vc\n\n"), nil
		},
	})
	if err != nil || got["A"] != "va" || got["B"] != "vb" || got["C"] != "vc\n" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := (ExecDefaults{}).Resolve(SecretSource{}); got != nil || err != nil {
		t.Errorf("no secrets: %v %v", got, err)
	}
	_, err = ExecDefaults{Secrets: []Secret{{Name: "X"}}}.Resolve(SecretSource{})
	if err == nil || !strings.Contains(err.Error(), "no source") {
		t.Errorf("err = %v", err)
	}
	_, err = d.Resolve(SecretSource{
		LookupEnv: func(string) (string, bool) { return "", false },
		ReadFile:  func(string) ([]byte, error) { return nil, errors.New("boom") },
	})
	if err == nil || !strings.Contains(err.Error(), "HA is not set") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}

func TestResolveDefaultSource(t *testing.T) {
	t.Setenv("BACKROOM_TEST_SECRET", "from-env")
	f := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(f, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ExecDefaults{Secrets: []Secret{{Name: "A", FromEnv: "BACKROOM_TEST_SECRET"}, {Name: "B", FromFile: f}}}.Resolve(SecretSource{})
	if err != nil || got["A"] != "from-env" || got["B"] != "from-file" {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestLoadMakesSecretFilesAbsolute(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "backroom.yaml")
	abs := filepath.Join(dir, "abs", "l")
	if err := os.WriteFile(p, []byte(execBase+"secrets: [{name: K, from_file: keys/k}, {name: L, from_file: '"+abs+"'}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Secrets[0].FromFile != filepath.Join(dir, "keys", "k") || c.Secrets[1].FromFile != abs {
		t.Errorf("secrets = %+v", c.Secrets)
	}
}
