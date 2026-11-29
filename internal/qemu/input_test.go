package qemu

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type call struct {
	cmd  string
	args map[string]any
}

type fakeExec struct {
	calls []call
	fail  string
}

func (f *fakeExec) Execute(cmd string, args any) (json.RawMessage, error) {
	// Round-trip through JSON so the test sees what QEMU would.
	b, _ := json.Marshal(args)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	f.calls = append(f.calls, call{cmd, m})
	if f.fail == cmd {
		return nil, errors.New("boom")
	}
	return json.RawMessage(`{}`), nil
}

func keyData(c call) []string {
	var out []string
	for _, k := range c.args["keys"].([]any) {
		out = append(out, k.(map[string]any)["data"].(string))
	}
	return out
}

func TestSendKeySpec(t *testing.T) {
	tests := map[string][]string{
		"enter":           {"ret"},
		"ctrl+alt+delete": {"ctrl", "alt", "delete"},
		"cmd+a":           {"meta_l", "a"},
		"shift+;":         {"shift", "semicolon"},
		"pageup":          {"pgup"},
		"f5":              {"f5"},
	}
	for spec, want := range tests {
		f := &fakeExec{}
		if err := SendKeySpec(f, spec); err != nil {
			t.Fatalf("%s: %v", spec, err)
		}
		if len(f.calls) != 1 || f.calls[0].cmd != "send-key" || !reflect.DeepEqual(keyData(f.calls[0]), want) {
			t.Errorf("%s: calls = %+v, want keys %v", spec, f.calls, want)
		}
		if f.calls[0].args["hold-time"] != float64(keyHold) {
			t.Errorf("hold-time = %v", f.calls[0].args["hold-time"])
		}
	}
	if err := SendKeySpec(&fakeExec{}, "nope+x"); err == nil {
		t.Error("bad spec should fail")
	}
	if err := SendKeySpec(&fakeExec{fail: "send-key"}, "a"); err == nil {
		t.Error("QMP failure should surface")
	}
}

func TestSendText(t *testing.T) {
	f := &fakeExec{}
	if err := SendText(f, "Ls\n", time.Millisecond); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"shift", "l"}, {"s"}, {"ret"}}
	if len(f.calls) != len(want) {
		t.Fatalf("calls = %d", len(f.calls))
	}
	for i, c := range f.calls {
		if !reflect.DeepEqual(keyData(c), want[i]) {
			t.Errorf("press %d = %v, want %v", i, keyData(c), want[i])
		}
	}
	if err := SendText(&fakeExec{}, "café", 0); err == nil {
		t.Error("non-US text should fail before sending anything")
	}
	if err := SendText(&fakeExec{fail: "send-key"}, "a", 0); err == nil {
		t.Error("QMP failure should surface")
	}
}

func TestSendPointer(t *testing.T) {
	f := &fakeExec{}
	if err := SendPointer(f, 512, 384, 1024, 768, "right"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 3 {
		t.Fatalf("calls = %+v", f.calls)
	}
	ev := f.calls[0].args["events"].([]any)
	x := ev[0].(map[string]any)["data"].(map[string]any)
	y := ev[1].(map[string]any)["data"].(map[string]any)
	if x["axis"] != "x" || x["value"] != float64(absMax/2) || y["axis"] != "y" || y["value"] != float64(absMax/2) {
		t.Errorf("move events = %+v", ev)
	}
	for i, down := range []bool{true, false} {
		b := f.calls[i+1].args["events"].([]any)[0].(map[string]any)
		d := b["data"].(map[string]any)
		if b["type"] != "btn" || d["button"] != "right" || d["down"] != down {
			t.Errorf("button event %d = %+v", i, b)
		}
	}

	f = &fakeExec{}
	if err := SendPointer(f, 0, 0, 800, 600, ""); err != nil || len(f.calls) != 1 {
		t.Fatalf("move only: %v %+v", err, f.calls)
	}
	for _, c := range []struct{ x, y, w, h int }{{0, 0, 0, 0}, {800, 0, 800, 600}, {0, 600, 800, 600}} {
		if err := SendPointer(&fakeExec{}, c.x, c.y, c.w, c.h, ""); err == nil {
			t.Errorf("%+v should fail", c)
		}
	}
	for _, fail := range []int{0, 1, 2} {
		n := 0
		g := &failNth{fail: fail, n: &n}
		if err := SendPointer(g, 1, 1, 10, 10, "left"); err == nil {
			t.Errorf("failure at call %d should surface", fail)
		}
	}
}

type failNth struct {
	fail int
	n    *int
}

func (f *failNth) Execute(string, any) (json.RawMessage, error) {
	defer func() { *f.n++ }()
	if *f.n == f.fail {
		return nil, errors.New("boom")
	}
	return json.RawMessage(`{}`), nil
}

func TestPPMSize(t *testing.T) {
	w, h, err := PPMSize(strings.NewReader("P6\n# c\n640 480\n255\nxx"))
	if err != nil || w != 640 || h != 480 {
		t.Fatalf("PPMSize = %d,%d,%v", w, h, err)
	}
	for _, bad := range []string{"", "P3\n1 1\n255\n", "P6\nx y\n255\n"} {
		if _, _, err := PPMSize(strings.NewReader(bad)); err == nil {
			t.Errorf("PPMSize(%q) should fail", bad)
		}
	}
}

func TestInputArgs(t *testing.T) {
	has := func(args []string, want ...string) bool {
		for i := range args {
			if i+len(want) <= len(args) && reflect.DeepEqual(args[i:i+len(want)], want) {
				return true
			}
		}
		return false
	}
	for name, m := range map[string]Machine{
		"amd64 linux":   {Name: "a", Arch: ArchAMD64, CPUs: 1, MemoryMiB: 64, Accel: AccelTCG},
		"arm64 windows": {Name: "a", Arch: ArchARM64, OS: OSWindows, CPUs: 1, MemoryMiB: 64, Accel: AccelTCG},
		"arm64 linux":   {Name: "a", Arch: ArchARM64, OS: OSLinux, CPUs: 1, MemoryMiB: 64, Accel: AccelTCG},
	} {
		args := m.Args()
		if !has(args, "-device", "usb-tablet") || !has(args, "-device", "qemu-xhci") {
			t.Errorf("%s: no tablet in %v", name, args)
		}
		if got, want := has(args, "-device", "usb-kbd"), m.Arch == ArchARM64; got != want {
			t.Errorf("%s: usb-kbd = %v, want %v", name, got, want)
		}
	}
}
