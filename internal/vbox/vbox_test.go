package vbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
	"github.com/andrew-codes/backroom/internal/hostcmd"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
)

type reply struct {
	out string
	err error
}

// fakeRunner records command lines and answers by the first matching prefix.
type fakeRunner struct {
	calls   [][]string
	replies map[string][]reply // "controlvm poweroff" -> successive replies
	onRun   func(args []string)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.onRun != nil {
		f.onRun(args)
	}
	for key, rs := range f.replies {
		if strings.HasPrefix(strings.Join(args, " "), key) && len(rs) > 0 {
			r := rs[0]
			if len(rs) > 1 {
				f.replies[key] = rs[1:]
			}
			return []byte(r.out), r.err
		}
	}
	return nil, nil
}

func (f *fakeRunner) lines() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, strings.Join(c[1:], " "))
	}
	return out
}

func newManage(f *fakeRunner) *Manage {
	return &Manage{Runner: f, Bin: "VBoxManage", Wait: time.Millisecond}
}

func failure(output string) error {
	return &hostcmd.Error{Cmd: "VBoxManage", Output: output, Err: errors.New("exit status 1")}
}

func TestCheckImageAndDisk(t *testing.T) {
	m := newManage(&fakeRunner{})
	if m.Name() != "virtualbox" {
		t.Errorf("Name = %q", m.Name())
	}
	for _, tc := range []struct {
		mf   image.Manifest
		want string
	}{
		{image.Manifest{Kernel: "k"}, "boots a disk"},
		{image.Manifest{Disk: "d", DiskFormat: "qcow2"}, "vdi, vmdk or vhd"},
		{image.Manifest{Disk: "d", DiskFormat: "vdi"}, ""},
		{image.Manifest{Disk: "d", DiskFormat: "vmdk"}, ""},
		{image.Manifest{Disk: "d", DiskFormat: "vhd"}, ""},
	} {
		err := m.CheckImage(&tc.mf)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("CheckImage(%+v) = %v, want %q", tc.mf, err, tc.want)
		}
	}
	if got := m.DiskFile(&image.Manifest{DiskFormat: "vdi"}); got != "disk.vdi" {
		t.Errorf("DiskFile = %q", got)
	}
	if err := m.CheckConfig(config.Config{}); err != nil {
		t.Errorf("CheckConfig = %v", err)
	}
	f := &fakeRunner{}
	if err := newManage(f).MakeDisk(context.Background(), "/img/base.vmdk", "/vm/disk.vmdk", &image.Manifest{DiskFormat: "vmdk"}); err != nil {
		t.Fatal(err)
	}
	if got := f.lines(); !reflect.DeepEqual(got, []string{"clonemedium disk /img/base.vmdk /vm/disk.vmdk --format VMDK"}) {
		t.Errorf("MakeDisk = %q", got)
	}
}

func TestDefine(t *testing.T) {
	f := &fakeRunner{}
	spec := desktop.Spec{
		Ref: desktop.Ref{ID: "web", Dir: "/vms/web"}, Disk: "/vms/web/disk.vdi", CPUs: 2, MemoryMiB: 1024,
		Arch: "amd64", GuestOS: "linux", Agent: "/vms/web/agent.sock",
		Forwards: []config.Forward{{Host: 8080, Guest: 80}, {Host: 5353, Guest: 53, Protocol: "udp"}},
	}
	if err := newManage(f).Define(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"createvm --name backroom-web --ostype Linux26_64 --basefolder " + filepath.Join("/vms/web", "vbox") + " --register",
		"modifyvm backroom-web --memory 1024 --cpus 2 --uart1 0x3F8 4 --uartmode1 server /vms/web/agent.sock --nic1 nat --natpf1 bk0,tcp,127.0.0.1,8080,,80 --natpf1 bk1,udp,127.0.0.1,5353,,53",
		"storagectl backroom-web --name SATA --add sata --controller IntelAhci --portcount 1 --bootable on",
		"storageattach backroom-web --storagectl SATA --port 0 --device 0 --type hdd --medium /vms/web/disk.vdi",
	}
	if got := f.lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDefineVariants(t *testing.T) {
	base := desktop.Spec{Ref: desktop.Ref{ID: "w", Dir: "/d"}, Disk: "/d/disk.vhd", MemoryMiB: 4096, Agent: `\\.\pipe\x`}
	win := base
	win.Arch, win.GuestOS, win.NoNetwork = "arm64", "windows", true
	f := &fakeRunner{}
	if err := newManage(f).Define(context.Background(), win); err != nil {
		t.Fatal(err)
	}
	mod := f.lines()[1]
	for _, want := range []string{"--cpus 1", "--firmware efi", "--tpm-type 2.0", "--nic1 none", `--uartmode1 server \\.\pipe\x`} {
		if !strings.Contains(mod, want) {
			t.Errorf("modifyvm lacks %q: %s", want, mod)
		}
	}
	if strings.Contains(mod, "natpf") {
		t.Error("no network, no forwards")
	}
	if !strings.Contains(f.lines()[0], "--ostype Windows11_arm64") {
		t.Errorf("ostype: %s", f.lines()[0])
	}
	for arch, gos := range map[string]string{"amd64": "windows", "arm64": "linux"} {
		s := base
		s.Arch, s.GuestOS = arch, gos
		f := &fakeRunner{}
		_ = newManage(f).Define(context.Background(), s)
		want := map[string]string{"windows": "Windows11_64", "linux": "Linux_arm64"}[gos]
		if !strings.Contains(f.lines()[0], "--ostype "+want) {
			t.Errorf("%s/%s: %s", arch, gos, f.lines()[0])
		}
	}
}

func TestDefineFailureUnregisters(t *testing.T) {
	boom := errors.New("boom")
	for _, step := range []string{"modifyvm", "storagectl", "storageattach"} {
		f := &fakeRunner{replies: map[string][]reply{step: {{err: boom}}}}
		err := newManage(f).Define(context.Background(), desktop.Spec{Ref: desktop.Ref{ID: "w", Dir: "/d"}, Arch: "amd64", GuestOS: "linux"})
		if !errors.Is(err, boom) {
			t.Fatalf("%s: err = %v", step, err)
		}
		if last := f.lines()[len(f.lines())-1]; last != "unregistervm backroom-w --delete" {
			t.Errorf("%s: last command = %q", step, last)
		}
	}
	f := &fakeRunner{replies: map[string][]reply{"createvm": {{err: boom}}}}
	if err := newManage(f).Define(context.Background(), desktop.Spec{Ref: desktop.Ref{ID: "w"}}); !errors.Is(err, boom) || len(f.calls) != 1 {
		t.Errorf("createvm failure: %v, %d calls", err, len(f.calls))
	}
}

func TestPowerCommands(t *testing.T) {
	ctx := context.Background()
	r := desktop.Ref{ID: "web", Dir: "/d"}
	f := &fakeRunner{}
	m := newManage(f)
	for _, fn := range []func() error{
		func() error { return m.Start(ctx, r) },
		func() error { return m.PowerOff(ctx, r) },
		func() error { return m.Shutdown(ctx, r) },
		func() error { return m.Remove(ctx, r) },
		func() error { return m.Snapshot(ctx, r, "s1") },
		func() error { return m.Restore(ctx, r, "s1") },
		func() error { return m.DeleteSnapshot(ctx, r, "s1") },
	} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"startvm backroom-web --type headless",
		"controlvm backroom-web poweroff",
		"controlvm backroom-web acpipowerbutton",
		"unregistervm backroom-web --delete",
		"snapshot backroom-web take s1",
		"snapshot backroom-web restore s1",
		"snapshot backroom-web delete s1",
	}
	if got := f.lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands = %q", got)
	}
	// Powering off a VM that is already off, and removing one that is gone,
	// are not errors.
	f = &fakeRunner{replies: map[string][]reply{
		"controlvm":    {{err: failure("VBoxManage: error: Machine 'x' is not currently running")}},
		"unregistervm": {{err: failure("Could not find a registered machine named 'x'")}},
	}}
	m = newManage(f)
	if err := m.PowerOff(ctx, r); err != nil {
		t.Errorf("PowerOff of an off VM: %v", err)
	}
	if err := m.Remove(ctx, r); err != nil {
		t.Errorf("Remove of a missing VM: %v", err)
	}
	boom := errors.New("boom")
	f = &fakeRunner{replies: map[string][]reply{"controlvm": {{err: boom}}, "unregistervm": {{err: boom}}}}
	m = newManage(f)
	if err := m.PowerOff(ctx, r); !errors.Is(err, boom) {
		t.Errorf("PowerOff: %v", err)
	}
	if err := m.Remove(ctx, r); !errors.Is(err, boom) {
		t.Errorf("Remove: %v", err)
	}
}

func TestLockedRetry(t *testing.T) {
	locked := failure("The machine 'x' is already locked by a session (or being locked or unlocked)")
	f := &fakeRunner{replies: map[string][]reply{"snapshot": {{err: locked}, {err: locked}, {}}}}
	m := newManage(f)
	if err := m.Snapshot(context.Background(), desktop.Ref{ID: "x"}, "s"); err != nil || len(f.calls) != 3 {
		t.Errorf("err = %v after %d calls", err, len(f.calls))
	}
	// It gives up after the retry limit, and a cancelled context ends it.
	f = &fakeRunner{replies: map[string][]reply{"snapshot": {{err: locked}}}}
	if err := newManage(f).Snapshot(context.Background(), desktop.Ref{ID: "x"}, "s"); err == nil || len(f.calls) != lockedRetries+1 {
		t.Errorf("err = %v after %d calls", err, len(f.calls))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f = &fakeRunner{replies: map[string][]reply{"snapshot": {{err: locked}}}}
	if err := newManage(f).Snapshot(ctx, desktop.Ref{ID: "x"}, "s"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	// Other failures are not retried. The default wait applies when none is set.
	f = &fakeRunner{replies: map[string][]reply{"snapshot": {{err: failure("nope")}}}}
	m = &Manage{Runner: f}
	if err := m.Snapshot(context.Background(), desktop.Ref{ID: "x"}, "s"); err == nil || len(f.calls) != 1 || f.calls[0][0] != "VBoxManage" {
		t.Errorf("err = %v after %d calls (%v)", err, len(f.calls), f.calls)
	}
}

const listVMs = `"backroom-web" {1111-aaaa}
"my other vm" {2222-bbbb}
"backroom-db" {3333-cccc}
"backroom-paused" {4444-dddd}
"backroom-crashed" {6666-eeee}
"quo\"te" {5555}
garbage
`

func TestStates(t *testing.T) {
	f := &fakeRunner{replies: map[string][]reply{
		"list vms":                    {{out: listVMs}},
		"list runningvms":             {{out: `"backroom-web" {1111-aaaa}` + "\n"}},
		"showvminfo backroom-db":      {{out: "name=\"backroom-db\"\nVMState=\"poweroff\"\n"}},
		"showvminfo backroom-paused":  {{out: "VMState=\"paused\"\n"}},
		"showvminfo backroom-crashed": {{out: "VMState=\"aborted\"\n"}},
	}}
	got, err := newManage(f).States(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]desktop.State{"web": desktop.StateRunning, "db": desktop.StateOff, "paused": desktop.StateOther, "crashed": desktop.StateOff}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("States = %v, want %v", got, want)
	}
	boom := errors.New("boom")
	for _, key := range []string{"list vms", "list runningvms", "showvminfo"} {
		f := &fakeRunner{replies: map[string][]reply{
			"list vms": {{out: listVMs}}, "list runningvms": {{out: ""}},
		}}
		f.replies[key] = []reply{{err: boom}}
		if _, err := newManage(f).States(context.Background()); !errors.Is(err, boom) {
			t.Errorf("%s failing: err = %v", key, err)
		}
	}
}

func TestParseHelpers(t *testing.T) {
	if got := ParseList(listVMs); len(got) != 6 || got[5] != `quo"te` {
		t.Errorf("ParseList = %q", got)
	}
	if StateOf("a=1\nVMState=\"running\"\n") != "running" || StateOf("none") != "" {
		t.Error("StateOf")
	}
	snaps := "SnapshotName=\"base\"\nSnapshotUUID=\"u\"\nSnapshotName-1=\"child\"\nSnapshotName-1-1=\"leaf\"\nCurrentSnapshotName=\"leaf\"\n"
	if got := ParseSnapshots(snaps); !reflect.DeepEqual(got, []string{"base", "child", "leaf"}) {
		t.Errorf("ParseSnapshots = %q", got)
	}
}

func TestHostSnapshotsAndVersion(t *testing.T) {
	ctx := context.Background()
	r := desktop.Ref{ID: "web"}
	f := &fakeRunner{replies: map[string][]reply{"snapshot backroom-web list": {{out: "SnapshotName=\"a\"\n"}}, "--version": {{out: "7.1.4r165100\n"}}}}
	m := newManage(f)
	if got, err := m.HostSnapshots(ctx, r); err != nil || !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("HostSnapshots = %v, %v", got, err)
	}
	if v, err := m.Version(ctx); err != nil || v != "7.1.4r165100" {
		t.Errorf("Version = %q, %v", v, err)
	}
	f = &fakeRunner{replies: map[string][]reply{"snapshot": {{err: failure("This machine does not have any snapshots")}}}}
	if got, err := newManage(f).HostSnapshots(ctx, r); err != nil || got != nil {
		t.Errorf("no snapshots: %v, %v", got, err)
	}
	f = &fakeRunner{replies: map[string][]reply{"snapshot": {{err: failure("other")}}}}
	if _, err := newManage(f).HostSnapshots(ctx, r); err == nil {
		t.Error("other failures are reported")
	}
}

func TestClone(t *testing.T) {
	ctx := context.Background()
	f := &fakeRunner{}
	dst := desktop.Spec{Ref: desktop.Ref{ID: "kid", Dir: "/vms/kid"}, Agent: "/vms/kid/agent.sock", Inherited: []config.Forward{{Host: 1, Guest: 2}, {Host: 3, Guest: 4}}}
	if err := newManage(f).Clone(ctx, desktop.Ref{ID: "web"}, dst); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"clonevm backroom-web --name backroom-kid --basefolder " + filepath.Join("/vms/kid", "vbox") + " --register",
		"modifyvm backroom-kid --uartmode1 server /vms/kid/agent.sock",
		"modifyvm backroom-kid --natpf1 delete bk0",
		"modifyvm backroom-kid --natpf1 delete bk1",
	}
	if got := f.lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("Clone = %q", got)
	}
	boom := errors.New("boom")
	for _, key := range []string{"clonevm", "modifyvm backroom-kid --uartmode1", "modifyvm backroom-kid --natpf1"} {
		f := &fakeRunner{replies: map[string][]reply{key: {{err: boom}}}}
		if err := newManage(f).Clone(ctx, desktop.Ref{ID: "web"}, dst); !errors.Is(err, boom) {
			t.Errorf("%s failing: %v", key, err)
		}
	}
}

func TestScreenshot(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{onRun: func(args []string) {
		if len(args) == 4 && args[2] == "screenshotpng" {
			_ = os.WriteFile(args[3], []byte("PNGDATA"), 0o600)
		}
	}}
	got, err := newManage(f).Screenshot(context.Background(), desktop.Ref{ID: "web", Dir: dir})
	if err != nil || string(got) != "PNGDATA" {
		t.Fatalf("Screenshot = %q, %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "shot-*")); len(left) != 0 {
		t.Errorf("temp file left: %v", left)
	}
	boom := errors.New("boom")
	f = &fakeRunner{replies: map[string][]reply{"controlvm": {{err: boom}}}}
	if _, err := newManage(f).Screenshot(context.Background(), desktop.Ref{ID: "web", Dir: dir}); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
	if _, err := newManage(&fakeRunner{}).Screenshot(context.Background(), desktop.Ref{ID: "web", Dir: filepath.Join(dir, "missing")}); err == nil {
		t.Error("an unusable directory must fail")
	}
}

func TestKeys(t *testing.T) {
	ctx := context.Background()
	f := &fakeRunner{}
	r := desktop.Ref{ID: "web"}
	if err := newManage(f).Keys(ctx, r, []input.Press{{Key: "c", Mods: []string{"ctrl"}}}); err != nil {
		t.Fatal(err)
	}
	if got := f.lines(); !reflect.DeepEqual(got, []string{"controlvm backroom-web keyboardputscancode 1d 2e ae 9d"}) {
		t.Errorf("ctrl+c = %q", got)
	}
	// A long text is split without cutting a press in two.
	f = &fakeRunner{}
	var text []input.Press
	for range 40 {
		text = append(text, input.Press{Key: "a"})
	}
	if err := newManage(f).Keys(ctx, r, text); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("chunks = %d", len(f.calls))
	}
	if n := len(f.calls[0]) - 4; n%2 != 0 || f.calls[0][len(f.calls[0])-1] != "9e" {
		t.Errorf("first chunk ends mid-press: %v", f.calls[0])
	}
	if err := newManage(&fakeRunner{}).Keys(ctx, r, nil); err != nil {
		t.Errorf("no keys: %v", err)
	}
	if err := newManage(&fakeRunner{}).Keys(ctx, r, []input.Press{{Key: "f13"}}); err == nil {
		t.Error("an unknown key must fail")
	}
	boom := errors.New("boom")
	f = &fakeRunner{replies: map[string][]reply{"controlvm": {{err: boom}}}}
	if err := newManage(f).Keys(ctx, r, text); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
}

func TestPointerNotSupported(t *testing.T) {
	err := newManage(&fakeRunner{}).Pointer(context.Background(), desktop.Ref{ID: "web"}, 1, 2, 1)
	if !errors.Is(err, desktop.ErrNotSupported) {
		t.Errorf("err = %v", err)
	}
}

func TestScanCodes(t *testing.T) {
	got, err := ScanCodes([]input.Press{{Key: "delete", Mods: []string{"ctrl", "alt"}}})
	want := []byte{0x1D, 0x38, 0xE0, 0x53, 0xE0, 0xD3, 0xB8, 0x9D}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ctrl+alt+delete = % x, %v", got, err)
	}
	if got, _ := ScanCodes([]input.Press{{Key: "a", Mods: []string{"super"}}}); !reflect.DeepEqual(got, []byte{0xE0, 0x5B, 0x1E, 0x9E, 0xE0, 0xDB}) {
		t.Errorf("super+a = % x", got)
	}
	if _, err := ScanCodes([]input.Press{{Key: "a", Mods: []string{"hyper"}}}); err == nil {
		t.Error("an unknown modifier must fail")
	}
	// Every key and modifier the input package can produce has a code.
	for _, k := range []string{"enter", "tab", "space", "backspace", "delete", "escape", "insert", "home", "end", "pageup", "pagedown", "up", "down", "left", "right", "f1", "f12"} {
		if _, err := ScanCodes([]input.Press{{Key: k}}); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	for _, r := range "abcxyz0189-=[]\\;',./`!@#$%^&*()_+{}|:\"<>?~ \n\t" {
		p, err := input.ForRune(r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ScanCodes([]input.Press{p}); err != nil {
			t.Errorf("%q: %v", r, err)
		}
	}
}

func TestInstallPaths(t *testing.T) {
	for _, goos := range []string{"windows", "darwin", "linux"} {
		if len(InstallPaths(goos)) == 0 {
			t.Errorf("no install paths for %s", goos)
		}
	}
}
