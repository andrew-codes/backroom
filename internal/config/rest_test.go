package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const head = "version: 1\nname: a\nimage: {name: b, tag: t}\n"

func fakeEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	old := hostEnv
	hostEnv = func(k string) (string, bool) { v, ok := vars[k]; return v, ok }
	t.Cleanup(func() { hostEnv = old })
}

func TestPortRangeParsesAndExpands(t *testing.T) {
	c, err := Parse([]byte(head + "ports:\n  - {host: '8000-8002', guest: 9000-9002}\n  - {host: 53, guest: 53, protocol: udp}\n  - {host: 8000, guest: 80, protocol: udp}\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := c.Forwards()
	want := []Forward{{8000, 9000, "tcp"}, {8001, 9001, "tcp"}, {8002, 9002, "tcp"}, {53, 53, "udp"}, {8000, 80, "udp"}}
	if len(got) != len(want) {
		t.Fatalf("forwards = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("forward %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestPortErrors(t *testing.T) {
	tests := []struct{ name, ports, want string }{
		{"overlap", "[{host: 8000-8010, guest: 1000-1010}, {host: 8010-8012, guest: 2000-2002}]", "overlaps ports[0]"},
		{"single in range", "[{host: 8000-8010, guest: 1000-1010}, {host: 8005, guest: 1}]", "overlaps"},
		{"length mismatch", "[{host: 8000-8010, guest: 1000-1002}]", "same length"},
		{"reversed", "[{host: 8010-8000, guest: 1000-1010}]", "ends before it starts"},
		{"upper bound", "[{host: 65530-65540, guest: 1000-1010}]", "within 1-65535"},
		{"zero", "[{host: 0-5, guest: 1-6}]", "within 1-65535"},
		{"too large", "[{host: 1-2000, guest: 3000-4999}]", "at most 1024"},
		{"junk", "[{host: abc, guest: 1}]", "invalid port"},
		{"junk range", "[{host: 1-x, guest: 1}]", "invalid port range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(head + "ports: " + tt.ports + "\n"))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %v does not contain %q", err, tt.want)
			}
		})
	}
}

func TestPortsDifferentProtocolsDoNotOverlap(t *testing.T) {
	if _, err := Parse([]byte(head + "ports: [{host: 80, guest: 80}, {host: 80, guest: 80, protocol: udp}]\n")); err != nil {
		t.Fatalf("tcp and udp on one port must be allowed: %v", err)
	}
}

func TestPortRangeRoundTrips(t *testing.T) {
	in := []Port{{Host: Single(80), Guest: Single(8080), Protocol: "tcp"}, {Host: PortRange{1000, 1009}, Guest: PortRange{2000, 2009}, Protocol: "udp"}}
	j, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(j), `"host":80,`) || !strings.Contains(string(j), `"host":"1000-1009"`) {
		t.Errorf("json = %s", j)
	}
	var fromJSON []Port
	if err := json.Unmarshal(j, &fromJSON); err != nil || fromJSON[0] != in[0] || fromJSON[1] != in[1] {
		t.Errorf("json round trip = %v, %v", fromJSON, err)
	}
	y, err := yaml.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var fromYAML []Port
	if err := yaml.Unmarshal(y, &fromYAML); err != nil || fromYAML[0] != in[0] || fromYAML[1] != in[1] {
		t.Errorf("yaml round trip = %v, %v\n%s", fromYAML, err, y)
	}
	// A record written before ranges existed.
	var old Port
	if err := json.Unmarshal([]byte(`{"host":8080,"guest":80,"protocol":"tcp"}`), &old); err != nil || old.Host != Single(8080) {
		t.Errorf("old record = %+v, %v", old, err)
	}
}

func TestPortRangeJSONErrors(t *testing.T) {
	for _, in := range []string{`1.5`, `true`, `"x"`, `[1]`, `{`} {
		var r PortRange
		if err := r.UnmarshalJSON([]byte(in)); err == nil {
			t.Errorf("%s: want error", in)
		}
	}
}

func TestMountModeAndDefault(t *testing.T) {
	c, err := Parse([]byte(head + "mounts: [{source: a, target: /a}, {source: b, target: /b, mode: copy}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Mounts[0].Mode != MountShare || c.Mounts[1].Mode != MountCopy {
		t.Errorf("modes = %q, %q", c.Mounts[0].Mode, c.Mounts[1].Mode)
	}
	for yml, want := range map[string]string{
		"mounts: [{source: a, target: /a, mode: link}]":                 "must be share or copy",
		"mounts: [{source: a, target: /a, mode: copy, readonly: true}]": "only a share mount can be read-only",
	} {
		if _, err := Parse([]byte(head + yml + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v does not contain %q", yml, err, want)
		}
	}
}

func TestExpandSource(t *testing.T) {
	env := map[string]string{"HOME": "/home/me", "PROJ": "app", "EMPTY": ""}
	look := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	ok := map[string]string{
		"$HOME/src":       "/home/me/src",
		"${HOME}/${PROJ}": "/home/me/app",
		"$HOME$PROJ":      "/home/meapp",
		"/cost/$$5":       "/cost/$5",
		"/plain":          "/plain",
		"$PROJ-x":         "app-x",
		"${PROJ}_${PROJ}": "app_app",
	}
	for in, want := range ok {
		if got, err := ExpandSource(in, look); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		"$NOPE/x":  "variable NOPE is not defined",
		"$EMPTY/x": "variable EMPTY is empty",
		"${HOME":   "unterminated",
		"cost$":    "not a valid variable reference",
		"$1/x":     "not a valid variable reference",
		"${a b}":   "not a valid variable reference",
	}
	for in, want := range bad {
		if _, err := ExpandSource(in, look); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v does not contain %q", in, err, want)
		}
	}
}

func TestMountSourceValidation(t *testing.T) {
	fakeEnv(t, map[string]string{"SRC": "/data", "HOST_API_TOKEN": "hunter2-value"})
	if _, err := Parse([]byte(head + "mounts: [{source: $SRC/x, target: /a}]\n")); err != nil {
		t.Fatalf("defined variable: %v", err)
	}
	_, err := Parse([]byte(head + "mounts: [{source: $MISSING/x, target: /a}]\n"))
	if err == nil || !strings.Contains(err.Error(), "mounts[0].source: variable MISSING is not defined") {
		t.Errorf("undefined: %v", err)
	}
	// A secret, by its name or by the host variable it reads, never expands.
	for _, v := range []string{"$API_TOKEN", "${HOST_API_TOKEN}"} {
		_, err = Parse([]byte(head + "secrets: [{name: API_TOKEN, from_env: HOST_API_TOKEN}]\nmounts: [{source: '" + v + "', target: /a}]\n"))
		if err == nil || !strings.Contains(err.Error(), "is a secret and must not be expanded") {
			t.Errorf("%s: %v", v, err)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error leaks the secret value: %v", err)
		}
	}
}

func TestResolveSource(t *testing.T) {
	fakeEnv(t, map[string]string{"SRC": "/data"})
	want, _ := filepath.Abs("/data/x")
	got, err := Mount{Source: "$SRC/x"}.ResolveSource()
	if err != nil || got != want {
		t.Errorf("ResolveSource = %q, %v", got, err)
	}
	rel, err := Mount{Source: "rel"}.ResolveSource()
	if err != nil || !filepath.IsAbs(rel) {
		t.Errorf("relative = %q, %v", rel, err)
	}
	if _, err := (Mount{Source: "$NOPE"}).ResolveSource(); err == nil || !strings.Contains(err.Error(), "NOPE") {
		t.Errorf("undefined: %v", err)
	}
}

func TestPortRangeString(t *testing.T) {
	if s := Single(80).String(); s != "80" {
		t.Errorf("single = %q", s)
	}
	if s := (PortRange{1, 3}).String(); s != "1-3" {
		t.Errorf("range = %q", s)
	}
	if (Port{}).Forwards() == nil {
		t.Error("Forwards of the zero value must be an empty slice, not nil")
	}
}

func TestProvisionShellAndUser(t *testing.T) {
	c, err := Parse([]byte(head + "provision:\n  - {name: a, run: x, shell: bash, user: builder}\n  - {name: b, run: y, shell: cmd}\n  - {name: c, run: z, shell: powershell}\n  - {name: d, run: z, shell: sh, user: '1000'}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Provision[0].Shell != "bash" || c.Provision[0].User != "builder" {
		t.Errorf("step = %+v", c.Provision[0])
	}
	for yml, want := range map[string]string{
		"provision: [{name: a, run: x, shell: zsh}]":  "provision[0].shell",
		"provision: [{name: a, run: x, user: 'a b'}]": "provision[0].user",
	} {
		if _, err := Parse([]byte(head + yml + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", yml, err)
		}
	}
}

func TestMountOwnerAndWindowsTargets(t *testing.T) {
	ok := []string{
		"mounts: [{source: a, target: /a, mode: copy, owner: builder}]",
		"mounts: [{source: a, target: /a, mode: copy, owner: '1000:1000'}]",
		"mounts: [{source: a, target: 'C:\\work', mode: copy}]",
		"mounts: [{source: a, target: 'd:/work', mode: copy}]",
	}
	for _, yml := range ok {
		c, err := Parse([]byte(head + yml + "\n"))
		if err != nil {
			t.Errorf("%s: %v", yml, err)
			continue
		}
		if c.Mounts[0].Owner != "" && c.Mounts[0].Owner != "builder" && c.Mounts[0].Owner != "1000:1000" {
			t.Errorf("owner = %q", c.Mounts[0].Owner)
		}
	}
	bad := map[string]string{
		"mounts: [{source: a, target: /a, owner: builder}]":                   "only a copy mount can set an owner",
		"mounts: [{source: a, target: /a, mode: copy, owner: '-R'}]":          "must not start with a dash",
		"mounts: [{source: a, target: /a, mode: copy, owner: 'a b'}]":         "spaces or control characters",
		"mounts: [{source: a, target: /a, mode: copy, owner: 'a:b:c'}]":       "not a user or user:group",
		"mounts: [{source: a, target: 'C:work'}]":                             "absolute guest path",
		"mounts: [{source: a, target: 'C:\\w'}, {source: b, target: 'c:/W'}]": "mounts[1].target: duplicate target",
		"mounts: [{source: a, target: 'relative'}]":                           "absolute guest path",
		"mounts: [{source: a, target: '1:/x'}]":                               "absolute guest path",
	}
	for yml, want := range bad {
		if _, err := Parse([]byte(head + yml + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v does not contain %q", yml, err, want)
		}
	}
}
