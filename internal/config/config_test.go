package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const full = `
version: 1
name: web-tests
image:
  name: ubuntu-24.04
  tag: "1.2.0"
  digest: ` + digest + `
resources:
  cpus: 4
  memory: 8GiB
  disk: 40GiB
mounts:
  - source: .
    target: /work
    readonly: true
ports:
  - host: 8080
    guest: 80
provision:
  - name: install
    run: apt-get install -y curl
    env:
      DEBIAN_FRONTEND: noninteractive
    timeout: 5m
`

func TestParseFull(t *testing.T) {
	c, err := Parse([]byte(full))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.Name != "web-tests" || c.Image.Name != "ubuntu-24.04" || c.Image.Digest != digest {
		t.Errorf("unexpected core fields: %+v", c)
	}
	if c.Resources.CPUs != 4 || c.Resources.Memory != 8*GiB || c.Resources.Disk != 40*GiB {
		t.Errorf("unexpected resources: %+v", c.Resources)
	}
	if !c.Mounts[0].ReadOnly || c.Mounts[0].Target != "/work" {
		t.Errorf("unexpected mount: %+v", c.Mounts[0])
	}
	if c.Ports[0].Protocol != "tcp" {
		t.Errorf("protocol default not applied: %+v", c.Ports[0])
	}
	if time.Duration(c.Provision[0].Timeout) != 5*time.Minute {
		t.Errorf("timeout = %v", c.Provision[0].Timeout)
	}
}

func TestParseDefaults(t *testing.T) {
	c, err := Parse([]byte("version: 1\nname: a\nimage: {name: base, tag: latest}\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.Resources.CPUs != DefaultCPUs || c.Resources.Memory != DefaultMemory || c.Resources.Disk != DefaultDisk {
		t.Errorf("defaults not applied: %+v", c.Resources)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"empty", "", "file is empty"},
		{"unknown field", "version: 1\nname: a\nbogus: 1\nimage: {name: b, tag: t}\n", "bogus"},
		{"bad backend", "version: 1\nname: a\nbackend: virtualbox\nimage: {name: b, tag: t}\n", "backend:"},
		{"bad version", "version: 2\nname: a\nimage: {name: b, tag: t}\n", "version: must be 1"},
		{"bad name", "version: 1\nname: Bad_Name\nimage: {name: b, tag: t}\n", "name:"},
		{"no tag or digest", "version: 1\nname: a\nimage: {name: b}\n", "one of tag or digest"},
		{"bad digest", "version: 1\nname: a\nimage: {name: b, digest: sha256:zz}\n", "image.digest"},
		{"bad image name", "version: 1\nname: a\nimage: {name: B, tag: t}\n", "image.name"},
		{"bad tag", "version: 1\nname: a\nimage: {name: b, tag: '-x'}\n", "image.tag"},
		{"bad size", "version: 1\nname: a\nimage: {name: b, tag: t}\nresources: {memory: 4GB}\n", "invalid size"},
		{"small memory", "version: 1\nname: a\nimage: {name: b, tag: t}\nresources: {memory: 128MiB}\n", "resources.memory"},
		{"small disk", "version: 1\nname: a\nimage: {name: b, tag: t}\nresources: {disk: 512MiB}\n", "resources.disk"},
		{"too many cpus", "version: 1\nname: a\nimage: {name: b, tag: t}\nresources: {cpus: 999}\n", "resources.cpus"},
		{"relative target", "version: 1\nname: a\nimage: {name: b, tag: t}\nmounts: [{source: ., target: work}]\n", "absolute guest path"},
		{"missing source", "version: 1\nname: a\nimage: {name: b, tag: t}\nmounts: [{target: /w}]\n", "mounts[0].source"},
		{"duplicate target", "version: 1\nname: a\nimage: {name: b, tag: t}\nmounts: [{source: a, target: /w}, {source: b, target: /w}]\n", "duplicate target"},
		{"bad port", "version: 1\nname: a\nimage: {name: b, tag: t}\nports: [{host: 0, guest: 70000}]\n", "ports[0].host"},
		{"bad protocol", "version: 1\nname: a\nimage: {name: b, tag: t}\nports: [{host: 1, guest: 2, protocol: sctp}]\n", "protocol"},
		{"duplicate port", "version: 1\nname: a\nimage: {name: b, tag: t}\nports: [{host: 1, guest: 2}, {host: 1, guest: 3}]\n", "overlaps"},
		{"step missing fields", "version: 1\nname: a\nimage: {name: b, tag: t}\nprovision: [{}]\n", "provision[0].name"},
		{"step missing run", "version: 1\nname: a\nimage: {name: b, tag: t}\nprovision: [{name: x}]\n", "provision[0].run"},
		{"duplicate step", "version: 1\nname: a\nimage: {name: b, tag: t}\nprovision: [{name: x, run: a}, {name: x, run: b}]\n", "duplicate step"},
		{"bad duration", "version: 1\nname: a\nimage: {name: b, tag: t}\nprovision: [{name: x, run: a, timeout: soon}]\n", "invalid duration"},
		{"negative timeout", "version: 1\nname: a\nimage: {name: b, tag: t}\nprovision: [{name: x, run: a, timeout: -1s}]\n", "must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			if err == nil {
				t.Fatal("expected error")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("want *ValidationError, got %T", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	err := (&Config{}).Validate()
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Problems) < 4 {
		t.Fatalf("want several problems, got %v", err)
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), DefaultFile)
	if err := os.WriteFile(path, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestSizeRoundTrip(t *testing.T) {
	for _, s := range []string{"512MiB", "4GiB", "2TiB", "1536MiB"} {
		v, err := ParseSize(s)
		if err != nil {
			t.Fatalf("ParseSize(%q): %v", s, err)
		}
		if v.String() != s {
			t.Errorf("String() = %q, want %q", v.String(), s)
		}
	}
	for _, s := range []string{"", "0GiB", "4", "4gb", "-1GiB", "99999999999999999999GiB", "9999999999TiB"} {
		if _, err := ParseSize(s); err == nil {
			t.Errorf("ParseSize(%q) should fail", s)
		}
	}
	if Size(0).String() != "0MiB" {
		t.Error("zero size string")
	}
}

func TestMarshal(t *testing.T) {
	c, err := Parse([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"memory":"8GiB"`, `"timeout":"5m0s"`} {
		if !strings.Contains(string(j), want) {
			t.Errorf("json %s missing %s", j, want)
		}
	}
	y, err := yaml.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(y); err != nil {
		t.Errorf("yaml round trip failed: %v\n%s", err, y)
	}
	if (Duration(0)).IsZero() != true {
		t.Error("zero duration IsZero")
	}
}

func TestDurationJSONRoundTrip(t *testing.T) {
	data, err := json.Marshal(Provision{Name: "x", Run: "y", Timeout: Duration(90 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	var p Provision
	if err := json.Unmarshal(data, &p); err != nil || time.Duration(p.Timeout) != 90*time.Second {
		t.Fatalf("round trip = %+v, %v", p, err)
	}
	for _, bad := range []string{`5`, `"soon"`} {
		var d Duration
		if err := json.Unmarshal([]byte(bad), &d); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestExampleIsValid(t *testing.T) {
	// The example mounts $HOME, which Windows hosts do not define.
	t.Setenv("HOME", t.TempDir())
	if _, err := Load(filepath.Join("..", "..", "examples", DefaultFile)); err != nil {
		t.Fatalf("examples/backroom.yaml: %v", err)
	}
}

func TestFirecrackerExampleIsValid(t *testing.T) {
	c, err := Load(filepath.Join("..", "..", "examples", "firecracker.yaml"))
	if err != nil {
		t.Fatalf("examples/firecracker.yaml: %v", err)
	}
	if c.Backend != BackendFirecracker {
		t.Errorf("backend = %q", c.Backend)
	}
}

func TestParseBackend(t *testing.T) {
	for _, b := range []string{"vz", "hyperv", "qemu", "container", "firecracker", "wsl2", "virtualbox", "vmware", "utm", "proxmox", "libvirt"} {
		c, err := Parse([]byte("version: 1\nname: a\nbackend: " + b + "\nimage: {name: w, tag: t}\n"))
		if err != nil || c.Backend != b {
			t.Errorf("backend %s: %+v, %v", b, c, err)
		}
	}
	c, err := Parse([]byte("version: 1\nname: a\nimage: {name: w, tag: t}\n"))
	if err != nil || c.Backend != "" {
		t.Errorf("default backend must stay empty: %+v, %v", c, err)
	}
}

func TestParseNetworkMode(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"", "nat"},
		{"network: {mode: nat}\n", "nat"},
		{"network: {mode: none}\n", "none"},
	} {
		c, err := Parse([]byte("version: 1\nname: a\nimage: {name: w, tag: t}\n" + tc.yaml))
		if err != nil {
			t.Fatalf("%q: %v", tc.yaml, err)
		}
		if got := c.Network.EffectiveMode(); got != tc.want {
			t.Errorf("%q: mode = %q, want %q", tc.yaml, got, tc.want)
		}
	}
}

func TestParseNetworkErrors(t *testing.T) {
	base := "version: 1\nname: a\nimage: {name: w, tag: t}\n"
	for yaml, want := range map[string]string{
		"network: {mode: bridged}\n":                              "network.mode",
		"network: {mod: none}\n":                                  "field mod not found",
		"network: {mode: none}\nports: [{host: 80, guest: 80}]\n": "port forwards need a network",
	} {
		_, err := Parse([]byte(base + yaml))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", yaml, err, want)
		}
	}
}

func TestNetworkOmittedWhenUnset(t *testing.T) {
	c := Config{Version: 1, Name: "a"}
	out, err := yaml.Marshal(c)
	if err != nil || strings.Contains(string(out), "network") {
		t.Errorf("unset network must not be written: %s %v", out, err)
	}
	c.Network.Mode = NetworkNone
	if out, _ = yaml.Marshal(c); !strings.Contains(string(out), "mode: none") {
		t.Errorf("none must round trip: %s", out)
	}
}

func TestParseDisplay(t *testing.T) {
	base := "version: 1\nname: a\nimage: {name: w, tag: t}\n"
	c, err := Parse([]byte(base + "display: {width: 1280, height: 720, scale: 2}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Display{Width: 1280, Height: 720, Scale: 2}); c.Display != want || !c.Display.HasSize() {
		t.Errorf("display = %+v, want %+v", c.Display, want)
	}
	c, err = Parse([]byte(base + "display: {scale: 1}\n"))
	if err != nil || c.Display.HasSize() || c.Display.Scale != 1 {
		t.Errorf("scale only: %+v, %v", c.Display, err)
	}
	if c, err = Parse([]byte(base)); err != nil || !c.Display.IsZero() {
		t.Errorf("omitted: %+v, %v", c.Display, err)
	}
}

func TestParseDisplayErrors(t *testing.T) {
	base := "version: 1\nname: a\nimage: {name: w, tag: t}\n"
	for yaml, want := range map[string]string{
		"display: {width: 1280}\n":                        "width and height must be set together",
		"display: {height: 720}\n":                        "width and height must be set together",
		"display: {width: 100, height: 720}\n":            "display.width: must be between 640 and 7680",
		"display: {width: 9000, height: 720}\n":           "display.width",
		"display: {width: 1280, height: 100}\n":           "display.height: must be between 480 and 4320",
		"display: {width: 1280, height: 9000}\n":          "display.height",
		"display: {width: 1280, height: 720, scale: 3}\n": "display.scale: must be 1 or 2",
		"display: {scale: -1}\n":                          "display.scale",
		"display: {depth: 24}\n":                          "field depth not found",
	} {
		_, err := Parse([]byte(base + yaml))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", yaml, err, want)
		}
	}
}

func TestDisplayOmittedWhenUnset(t *testing.T) {
	c := Config{Version: 1, Name: "a"}
	if out, err := yaml.Marshal(c); err != nil || strings.Contains(string(out), "display") {
		t.Errorf("unset display must not be written: %s %v", out, err)
	}
	if out, err := json.Marshal(c); err != nil || strings.Contains(string(out), "display") {
		t.Errorf("unset display must not be in json: %s %v", out, err)
	}
	c.Display = Display{Width: 800, Height: 600}
	if out, _ := yaml.Marshal(c); !strings.Contains(string(out), "width: 800") {
		t.Errorf("display must round trip: %s", out)
	}
}

func TestImageNameAllowsRegistryHost(t *testing.T) {
	for name, ok := range map[string]bool{
		"ghcr.io/org/windows-11": true, "localhost:5000/img": true, "reg.example.com:8443/a/b": true,
		"org/img": true, "minimal": true,
		"localhost:/img": false, "host:99999999/img": false, "Ghcr.io/org/img": false, "a:5000": false,
	} {
		p := (ImageRef{Name: name, Tag: "1"}).Validate()
		if (len(p) == 0) != ok {
			t.Errorf("name %q: problems %v, want valid=%v", name, p, ok)
		}
	}
}

func TestImageRefAcceptsOCIRepositoryNames(t *testing.T) {
	for _, n := range []string{"acme/my--img", "acme/my__img", "acme/a.b-c_d", "[::1]:5000/team/img", "localhost:5000/team/img", "ghcr.io/org/img"} {
		if p := (ImageRef{Name: n, Tag: "1"}).Validate(); len(p) > 0 {
			t.Errorf("%q rejected: %v", n, p)
		}
	}
	for _, n := range []string{"Acme/img", "acme//img", "acme/_img", "acme/img-", "acme/a___b", "[::1]/img"} {
		if p := (ImageRef{Name: n, Tag: "1"}).Validate(); len(p) == 0 {
			t.Errorf("%q accepted", n)
		}
	}
}
