package utm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/input"
)

// fakeRunner records scripts and replies with canned output.
type fakeRunner struct {
	scripts []string
	out     string
	err     error
}

func (f *fakeRunner) Run(_ context.Context, script string) (string, error) {
	f.scripts = append(f.scripts, script)
	return f.out, f.err
}

func (f *fakeRunner) last() string { return f.scripts[len(f.scripts)-1] }

// A command parameter named like the by-name specifier ("named") must not
// follow an unparenthesised specifier: osascript reads both as the parameter
// and fails with "specified more than once" (-2750).
func TestCreateSnapshotNameOnce(t *testing.T) {
	r := &fakeRunner{}
	if err := (Client{R: r}).CreateSnapshot(context.Background(), "vm", "s1"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(r.last(), " named "); got != 2 {
		t.Fatalf("%d 'named' words in the script, want the specifier's and the parameter's:\n%s", got, r.last())
	}
	if !strings.Contains(r.last(), `create snapshot (virtual machine named "vm") named "s1"`) {
		t.Errorf("the specifier is not parenthesised:\n%s", r.last())
	}
	for name, run := range map[string]func() error{
		"restore": func() error { return (Client{R: r}).RestoreSnapshot(context.Background(), "vm", "s1") },
		"delete":  func() error { return (Client{R: r}).DeleteSnapshot(context.Background(), "vm", "s1") },
	} {
		if err := run(); err != nil {
			t.Fatal(err)
		}
		// restore and delete name the snapshot with the by-name specifier only.
		if got := strings.Count(r.last(), " named "); got != 1 {
			t.Errorf("%s: %d 'named' words, want 1:\n%s", name, got, r.last())
		}
	}
}

func TestBundlePath(t *testing.T) {
	r := &fakeRunner{out: "/Users/x/Library/Containers/com.utmapp.UTM/Data/Documents/backroom-a.utm/\n"}
	got, err := (Client{R: r}).BundlePath(context.Background(), "backroom-a")
	if err != nil || got != "/Users/x/Library/Containers/com.utmapp.UTM/Data/Documents/backroom-a.utm/" {
		t.Errorf("BundlePath = %q, %v", got, err)
	}
	if want := `return POSIX path of (file of virtual machine named "backroom-a")`; !strings.Contains(r.last(), want) {
		t.Errorf("script lacks %q:\n%s", want, r.last())
	}
	r.err = errors.New("boom")
	if _, err := (Client{R: r}).BundlePath(context.Background(), "x"); err == nil {
		t.Error("error not returned")
	}
}

func TestNormalizeStatus(t *testing.T) {
	for in, want := range map[string]string{
		"started": "started", " stopped\n": "stopped", "\u00abconstant ****StSc\u00bb": "started",
		"\u00abconstant ****StSa\u00bb": "stopped", "\u00abconstant ****XxXx\u00bb": "\u00abconstant ****XxXx\u00bb", "": "",
	} {
		if got := normalizeStatus(in); got != want {
			t.Errorf("normalizeStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQuote(t *testing.T) {
	tests := map[string]string{
		`plain`:                          `"plain"`,
		`say "hi"`:                       `"say \"hi\""`,
		`back\slash`:                     `"back\\slash"`,
		"two\nlines":                     `"two\nlines"`,
		"tab\there\r":                    `"tab\there\r"`,
		`" & (do shell script "id") & "`: `"\" & (do shell script \"id\") & \""`,
	}
	for in, want := range tests {
		if got := quote(in); got != want {
			t.Errorf("quote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestHostName(t *testing.T) {
	if HostName("web") != "backroom-web" {
		t.Error(HostName("web"))
	}
}

func TestListAndGet(t *testing.T) {
	r := &fakeRunner{out: "id1\tbackroom-a\tstopped\nid2\tbackroom-b\tstarted\nmalformed\n"}
	c := Client{R: r}
	infos, err := c.List(context.Background())
	if err != nil || len(infos) != 2 || infos[1] != (Info{ID: "id2", Name: "backroom-b", Status: StatusStarted}) {
		t.Fatalf("List = %+v, %v", infos, err)
	}
	if !strings.HasPrefix(r.last(), "tell application \"UTM\"\n") || !strings.HasSuffix(r.last(), "end tell\n") {
		t.Errorf("script not wrapped: %q", r.last())
	}
	got, err := c.Get(context.Background(), "backroom-b")
	if err != nil || got.ID != "id2" {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if _, err := c.Get(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get missing = %v", err)
	}
	r.err = errors.New("utm: not running")
	if _, err := c.List(context.Background()); err == nil {
		t.Error("List hid the error")
	}
	if _, err := c.Get(context.Background(), "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Get on a failing runner = %v", err)
	}
}

func TestCreateScript(t *testing.T) {
	r := &fakeRunner{out: "ABC-123\n"}
	id, err := (Client{R: r}).Create(context.Background(), Machine{
		Name: `backroom-we"b`, Arch: "aarch64", CPUs: 4, MemoryMiB: 2048, Disk: "/img/disk.qcow2",
		Hypervisor: true, SerialPort: 40123, Display: "virtio-ramfb",
	})
	if err != nil || id != "ABC-123" {
		t.Fatalf("Create = %q, %v", id, err)
	}
	s := r.last()
	for _, want := range []string{
		`make new virtual machine with properties {backend:qemu, configuration:{name:"backroom-we\"b"`,
		`architecture:"aarch64", memory:2048, cpu cores:4, hypervisor:true, uefi:true`,
		`drives:{{removable:false, source:(POSIX file "/img/disk.qcow2")}}`,
		`«class SrPt»:{{interface:tcp, port:40123}}`,
		`displays:{{hardware:"virtio-ramfb"}}`,
		`network interfaces:{{mode:shared}}`,
		`return id of vm`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	// With forwards the NIC is emulated, without a display none is set.
	_, _ = (Client{R: r}).Create(context.Background(), Machine{Name: "n", Arch: "x86_64", Disk: "/d", Ports: []PortForward{
		{Protocol: "tcp", Host: 8080, Guest: 80}, {Protocol: "UDP", Host: 5353, Guest: 53},
	}})
	s = r.last()
	for _, want := range []string{
		`mode:emulated, port forwards:{{protocol:TCP, host address:"127.0.0.1", host port:8080, guest port:80}, {protocol:UDP, host address:"127.0.0.1", host port:5353, guest port:53}}`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "displays:") {
		t.Errorf("display set without one asked:\n%s", s)
	}
	r.err = errors.New("boom")
	if _, err := (Client{R: r}).Create(context.Background(), Machine{Name: "n"}); err == nil {
		t.Error("Create hid the error")
	}
}

func TestSimpleScripts(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		run  func(c Client) error
		want []string
	}{
		{"grow", func(c Client) error { return c.GrowDisk(ctx, "vm", 8192) },
			[]string{`set vm to virtual machine named "vm"`, `drives:{{id:i, guest size:8192}}`, `update configuration of vm with {drives`}},
		{"serial", func(c Client) error { return c.SetSerialPort(ctx, "vm", 40001) },
			[]string{`«class SrPt»:{{index:0, interface:tcp, port:40001}}`, `update configuration of vm with {`}},
		{"clear forwards", func(c Client) error { return c.ClearPortForwards(ctx, "vm") },
			[]string{`network interfaces:{{index:0, mode:shared, port forwards:{}}}`, `update configuration of vm with {`}},
		{"start", func(c Client) error { return c.Start(ctx, "vm") }, []string{`start virtual machine named "vm"`}},
		{"stop", func(c Client) error { return c.Stop(ctx, "vm", StopForce) }, []string{`stop virtual machine named "vm" by force`}},
		{"delete", func(c Client) error { return c.Delete(ctx, "vm") }, []string{`delete virtual machine named "vm"`}},
		{"duplicate", func(c Client) error { return c.Duplicate(ctx, "a", "b") },
			[]string{`duplicate virtual machine named "a" with properties {configuration:{name:"b"}}`}},
		{"snapshot", func(c Client) error { return c.CreateSnapshot(ctx, "vm", "s1") },
			[]string{`create snapshot (virtual machine named "vm") named "s1"`}},
		{"restore", func(c Client) error { return c.RestoreSnapshot(ctx, "vm", "s1") },
			[]string{`restore (snapshot "s1" of virtual machine named "vm")`}},
		{"delete snapshot", func(c Client) error { return c.DeleteSnapshot(ctx, "vm", "s1") },
			[]string{`delete snapshot (snapshot "s1" of virtual machine named "vm")`}},
		{"capture", func(c Client) error { return c.CaptureScreen(ctx, "vm", "/tmp/s.png") },
			[]string{`capture screen virtual machine named "vm" to (POSIX file "/tmp/s.png")`}},
		{"scan", func(c Client) error { return c.ScanCodes(ctx, "vm", []int{28, 156}) },
			[]string{`input scan code virtual machine named "vm" codes {28, 156}`}},
		{"click", func(c Client) error { return c.Click(ctx, "vm", 5, 6, "") },
			[]string{`input mouse click virtual machine named "vm" at {5, 6} with mouse button left`}},
		{"right click", func(c Client) error { return c.Click(ctx, "vm", 5, 6, "right") },
			[]string{`with mouse button right`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{}
			if err := tc.run(Client{R: r}); err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(r.last(), w) {
					t.Errorf("script lacks %q:\n%s", w, r.last())
				}
			}
			r.err = errors.New("boom")
			if err := tc.run(Client{R: r}); err == nil {
				t.Error("error not returned")
			}
		})
	}
}

func TestArgumentChecks(t *testing.T) {
	r := &fakeRunner{}
	c := Client{R: r}
	if err := c.Stop(context.Background(), "vm", "explode"); err == nil {
		t.Error("unknown stop method accepted")
	}
	if err := c.Click(context.Background(), "vm", 1, 1, "back"); err == nil {
		t.Error("unknown button accepted")
	}
	if err := c.ScanCodes(context.Background(), "vm", nil); err != nil || len(r.scripts) != 0 {
		t.Errorf("empty ScanCodes ran a script: %v", err)
	}
	// A VM name cannot break out of its string.
	_ = c.Start(context.Background(), `x" & (do shell script "id") & "`)
	if strings.Contains(r.last(), `named "x" &`) {
		t.Errorf("name escaped its quotes:\n%s", r.last())
	}
}

func TestSnapshots(t *testing.T) {
	r := &fakeRunner{out: "1700000000\nS2\tsecond\t-10\nS1\tfirst\t-3600\n"}
	snaps, err := (Client{R: r}).Snapshots(context.Background(), "vm")
	if err != nil || len(snaps) != 2 {
		t.Fatalf("Snapshots = %+v, %v", snaps, err)
	}
	if snaps[0].Name != "second" || !snaps[0].Created.Equal(time.Unix(1699999990, 0)) || snaps[1].Created.Unix() != 1699996400 {
		t.Errorf("snapshots = %+v", snaps)
	}
	r.out = "1700000000\n"
	if s, err := (Client{R: r}).Snapshots(context.Background(), "vm"); err != nil || len(s) != 0 {
		t.Errorf("empty = %+v, %v", s, err)
	}
	for _, bad := range []string{"soon\n", "1700000000\nS\tn\tlater\n"} {
		r.out = bad
		if _, err := (Client{R: r}).Snapshots(context.Background(), "vm"); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
	r.err = errors.New("boom")
	if _, err := (Client{R: r}).Snapshots(context.Background(), "vm"); err == nil {
		t.Error("error not returned")
	}
}

func TestOSAScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake osascript is a shell script")
	}
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	// The fake osascript echoes its stdin back so the test sees what was fed.
	if err := os.WriteFile(good, []byte("#!/bin/sh\ncat\n"), 0o700); err != nil { //nolint:gosec // test helper script
		t.Fatal(err)
	}
	out, err := OSAScript{Bin: good}.Run(context.Background(), "tell app")
	if err != nil || out != "tell app" {
		t.Errorf("Run = %q, %v", out, err)
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("#!/bin/sh\necho 'UTM got an error: not allowed' >&2\nexit 1\n"), 0o700); err != nil { //nolint:gosec // test helper script
		t.Fatal(err)
	}
	if _, err := (OSAScript{Bin: bad}).Run(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("Run = %v", err)
	}
	silent := filepath.Join(dir, "silent")
	if err := os.WriteFile(silent, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // test helper script
		t.Fatal(err)
	}
	if _, err := (OSAScript{Bin: silent}).Run(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("Run = %v", err)
	}
	if _, err := (OSAScript{Bin: filepath.Join(dir, "missing")}).Run(context.Background(), "x"); err == nil {
		t.Error("missing binary accepted")
	}
}

func TestOSAScriptDefaultBin(t *testing.T) {
	// With an empty PATH the default binary cannot be found, which still
	// proves the default name is used.
	t.Setenv("PATH", "")
	if _, err := (OSAScript{}).Run(context.Background(), "x"); err == nil {
		t.Error("expected an error with no osascript on PATH")
	}
}

func TestScanCodes(t *testing.T) {
	tests := []struct {
		spec string
		want []int
	}{
		{"enter", []int{0x1C, 0x9C}},
		{"a", []int{0x1E, 0x9E}},
		{"ctrl+c", []int{0x1D, 0x2E, 0xAE, 0x9D}},
		{"ctrl+alt+delete", []int{0x1D, 0x38, 0xE0, 0x53, 0xE0, 0xD3, 0xB8, 0x9D}},
		{"cmd+q", []int{0xE0, 0x5B, 0x10, 0x90, 0xE0, 0xDB}},
		{"shift+tab", []int{0x2A, 0x0F, 0x8F, 0xAA}},
		{"f12", []int{0x58, 0xD8}},
		{"up", []int{0xE0, 0x48, 0xE0, 0xC8}},
	}
	for _, tc := range tests {
		p, err := input.ParseKey(tc.spec)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ScanCodes(p)
		if err != nil || !equalInts(got, tc.want) {
			t.Errorf("ScanCodes(%q) = %#x, %v; want %#x", tc.spec, got, err, tc.want)
		}
	}
	if _, err := ScanCodes(input.Press{Key: "f13"}); err == nil {
		t.Error("unknown key accepted")
	}
	if _, err := ScanCodes(input.Press{Key: "a", Mods: []string{"hyper"}}); err == nil {
		t.Error("unknown modifier accepted")
	}
}

// Every key the input package can produce has a scan code.
func TestScanCodesCoverInput(t *testing.T) {
	for r := rune(0x20); r < 0x7F; r++ {
		p, err := input.ForRune(r)
		if err != nil {
			t.Fatalf("ForRune(%q): %v", r, err)
		}
		if _, err := ScanCodes(p); err != nil {
			t.Errorf("no scan code for %q (%+v): %v", r, p, err)
		}
	}
	for _, k := range []string{"enter", "tab", "escape", "backspace", "delete", "insert", "home", "end", "pageup", "pagedown", "up", "down", "left", "right", "f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11", "f12"} {
		p, err := input.ParseKey(k)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ScanCodes(p); err != nil {
			t.Errorf("no scan code for %q: %v", k, err)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestRecordKeysMatchDictionary pins every record key the driver writes to
// the property names of UTM's scripting dictionary (testdata/sdef-terms.txt)
// and rejects a key that compiles to something else: a plain word equal to
// the plural of a class (such as "serial ports", the class "serial port")
// is read as that class, not as the property.
func TestRecordKeysMatchDictionary(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "sdef-terms.txt"))
	if err != nil {
		t.Fatal(err)
	}
	props := map[string]string{"backend": "", "configuration": ""} // of make, not of a configuration
	classPlurals := map[string]bool{}
	codes := map[string]bool{}
	// A Windows checkout may have CRLF line ends.
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		kind, rest, ok := strings.Cut(line, " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(rest, "|")
		switch kind {
		case "record":
			props[f[1]] = f[2]
			codes[f[2]] = true
		case "class":
			classPlurals[f[0]+"s"] = true
		}
	}
	if props["drives"] != "DrVs" || !classPlurals["serial ports"] {
		t.Fatalf("testdata is not the dictionary: %v %v", props["drives"], classPlurals)
	}

	quoted := regexp.MustCompile(`"(\\.|[^"\\])*"`)
	label := regexp.MustCompile(`[{,]\s*([a-z][a-z ]*[a-z]|«class [A-Za-z]{4}»)\s*:`)
	ctx := context.Background()
	r := &fakeRunner{out: "id\n"}
	c := Client{R: r}
	_, _ = c.Create(ctx, Machine{Name: "n", Arch: "aarch64", CPUs: 1, MemoryMiB: 512, Disk: "/d", SerialPort: 1, Display: "virtio-ramfb",
		Ports: []PortForward{{Protocol: "tcp", Host: 1, Guest: 2}}})
	_, _ = c.Create(ctx, Machine{Name: "n", Arch: "x86_64", Disk: "/d", SerialPort: 1})
	_ = c.GrowDisk(ctx, "n", 1)
	_ = c.SetSerialPort(ctx, "n", 1)
	_ = c.ClearPortForwards(ctx, "n")
	_ = c.Duplicate(ctx, "a", "b")
	if len(r.scripts) != 6 {
		t.Fatalf("%d scripts", len(r.scripts))
	}
	seen := map[string]bool{}
	for _, s := range r.scripts {
		for _, m := range label.FindAllStringSubmatch(quoted.ReplaceAllString(s, `""`), -1) {
			k := m[1]
			seen[k] = true
			if code, ok := strings.CutPrefix(k, "«class "); ok {
				if !codes[strings.TrimSuffix(code, "»")] {
					t.Errorf("record key %s is not a property code of the dictionary", k)
				}
				continue
			}
			if _, ok := props[k]; !ok {
				t.Errorf("record key %q is not a property of the dictionary", k)
			}
			if classPlurals[k] {
				t.Errorf("record key %q is the plural of a class and compiles to the class: write it by code", k)
			}
		}
	}
	for _, k := range []string{"drives", "«class SrPt»", "displays", "network interfaces", "port forwards", "guest size", "index"} {
		if !seen[k] {
			t.Errorf("key %q never checked: the scan missed it (saw %v)", k, seen)
		}
	}
}
