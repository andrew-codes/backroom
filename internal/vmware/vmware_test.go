package vmware

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/desktop"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/input"
)

type fakeRunner struct {
	calls [][]string
	out   map[string]string
	errs  map[string]error
	onRun func(args []string)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.onRun != nil {
		f.onRun(args)
	}
	for key, err := range f.errs {
		if strings.HasPrefix(strings.Join(args[2:], " "), key) {
			return nil, err
		}
	}
	for key, out := range f.out {
		if strings.HasPrefix(strings.Join(args[2:], " "), key) {
			return []byte(out), nil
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

func newVmrun(f *fakeRunner, vms string) *Vmrun {
	return &Vmrun{Runner: f, Bin: "vmrun", Product: "fusion", VMs: vms}
}

func TestIdentityAndChecks(t *testing.T) {
	v := newVmrun(&fakeRunner{}, "")
	if v.Name() != "vmware" || v.DiskFile(nil) != "disk.vmdk" {
		t.Errorf("Name = %q, DiskFile = %q", v.Name(), v.DiskFile(nil))
	}
	if err := v.CheckImage(&image.Manifest{Disk: "d", DiskFormat: "vmdk"}); err != nil {
		t.Error(err)
	}
	if err := v.CheckImage(&image.Manifest{Kernel: "k"}); err == nil || !strings.Contains(err.Error(), "boots a disk") {
		t.Errorf("no disk: %v", err)
	}
	if err := v.CheckImage(&image.Manifest{Disk: "d", DiskFormat: "vdi"}); err == nil || !strings.Contains(err.Error(), "vmdk") {
		t.Errorf("vdi: %v", err)
	}
	if err := v.CheckConfig(config.Config{}); err != nil {
		t.Error(err)
	}
	err := v.CheckConfig(config.Config{Ports: []config.Port{{}}})
	if !errors.Is(err, desktop.ErrNotSupported) || !strings.Contains(err.Error(), "ports") {
		t.Errorf("ports: %v", err)
	}
	for _, goos := range []string{"windows", "darwin", "linux"} {
		if len(InstallPaths(goos)) == 0 {
			t.Errorf("no install paths for %s", goos)
		}
	}
	if DefaultProduct("darwin") != "fusion" || DefaultProduct("linux") != "ws" || DefaultProduct("windows") != "ws" {
		t.Error("DefaultProduct")
	}
}

func TestRunDefaults(t *testing.T) {
	f := &fakeRunner{}
	v := &Vmrun{Runner: f}
	_ = v.Start(context.Background(), desktop.Ref{ID: "web", Dir: "/d"})
	if got := f.calls[0]; !reflect.DeepEqual(got, []string{"vmrun", "-T", "ws", "start", filepath.Join("/d", "web.vmx"), "nogui"}) {
		t.Errorf("call = %q", got)
	}
}

func TestBuildVMX(t *testing.T) {
	amd, err := BuildVMX(desktop.Spec{
		Ref: desktop.Ref{ID: "web", Dir: "/d"}, Disk: "/d/disk.vmdk", CPUs: 2, MemoryMiB: 2048, Arch: "amd64", GuestOS: "linux", Agent: "/d/agent.sock",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`displayName = "backroom-web"`, `guestOS = "other5xlinux-64"`, `memsize = "2048"`, `numvcpus = "2"`,
		`sata0:0.fileName = "/d/disk.vmdk"`, `ethernet0.connectionType = "nat"`,
		`serial0.fileType = "pipe"`, `serial0.fileName = "/d/agent.sock"`, `serial0.pipe.endPoint = "server"`,
		`msg.autoAnswer = "TRUE"`, `uuid.action = "keep"`,
	} {
		if !strings.Contains(amd, want) {
			t.Errorf("vmx lacks %s\n%s", want, amd)
		}
	}
	if strings.Contains(amd, "firmware") || strings.Contains(amd, "nvme") {
		t.Errorf("amd64 linux uses BIOS and SATA:\n%s", amd)
	}
	arm, err := BuildVMX(desktop.Spec{Ref: desktop.Ref{ID: "w", Dir: "/d"}, Disk: "/d/disk.vmdk", Arch: "arm64", GuestOS: "windows", NoNetwork: true, Agent: `\\.\pipe\p`})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`guestOS = "arm-windows11-64"`, `firmware = "efi"`, `nvme0:0.fileName`, `numvcpus = "1"`} {
		if !strings.Contains(arm, want) {
			t.Errorf("vmx lacks %s", want)
		}
	}
	if strings.Contains(arm, "ethernet0") {
		t.Error("no network, no nic")
	}
	for arch, gos := range map[string]string{"amd64": "windows", "arm64": "linux"} {
		out, _ := BuildVMX(desktop.Spec{Ref: desktop.Ref{ID: "x"}, Arch: arch, GuestOS: gos})
		want := map[string]string{"windows": "windows11-64", "linux": "arm-other5xlinux-64"}[gos]
		if !strings.Contains(out, `guestOS = "`+want+`"`) {
			t.Errorf("%s/%s: %s", arch, gos, out)
		}
	}
	if _, err := BuildVMX(desktop.Spec{Ref: desktop.Ref{ID: "x"}, Disk: "/d/\"evil\n"}); err == nil {
		t.Error("a value with a quote or a line break must be refused")
	}
}

func TestSetKey(t *testing.T) {
	in := "a = \"1\"\nserial0.fileName = \"/old\"\nSERIAL0.filename = \"dup\"\nb = \"2\"\n"
	got := SetKey(in, "serial0.fileName", "/new")
	if got != "a = \"1\"\nserial0.fileName = \"/new\"\nb = \"2\"\n" {
		t.Errorf("SetKey = %q", got)
	}
	if got := SetKey("a = \"1\"\n", "x", "y"); got != "a = \"1\"\nx = \"y\"\n" {
		t.Errorf("append = %q", got)
	}
}

func TestDefineWritesVMX(t *testing.T) {
	dir := t.TempDir()
	spec := desktop.Spec{Ref: desktop.Ref{ID: "web", Dir: dir}, Disk: filepath.Join(dir, "disk.vmdk"), Arch: "amd64", GuestOS: "linux", Agent: filepath.Join(dir, "agent.sock")}
	if err := newVmrun(&fakeRunner{}, "").Define(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "web.vmx"))
	if err != nil || !strings.Contains(string(data), `displayName = "backroom-web"`) {
		t.Errorf("vmx = %q, %v", data, err)
	}
	spec.Disk = "bad\"disk"
	if err := newVmrun(&fakeRunner{}, "").Define(context.Background(), spec); err == nil {
		t.Error("a bad value must fail")
	}
}

func TestMakeDisk(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.vmdk")
	if err := os.WriteFile(base, []byte("disk bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "disk.vmdk")
	v := newVmrun(&fakeRunner{}, "")
	if err := v.MakeDisk(context.Background(), base, dest, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); string(got) != "disk bytes" {
		t.Errorf("copy = %q", got)
	}
	if err := v.MakeDisk(context.Background(), base, dest, nil); err == nil {
		t.Error("an existing disk must not be overwritten")
	}
	if err := v.MakeDisk(context.Background(), filepath.Join(dir, "none"), filepath.Join(dir, "x"), nil); err == nil {
		t.Error("a missing base must fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := filepath.Join(dir, "second.vmdk")
	if err := v.MakeDisk(ctx, base, second, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled copy: %v", err)
	}
	if _, err := os.Stat(second); !errors.Is(err, os.ErrNotExist) {
		t.Error("a failed copy must leave no partial disk")
	}
}

func TestCommands(t *testing.T) {
	ctx := context.Background()
	r := desktop.Ref{ID: "web", Dir: "/d"}
	vmx := VMX(r)
	f := &fakeRunner{out: map[string]string{"list": "Total running VMs: 1\n" + vmx + "\n"}}
	v := newVmrun(f, "")
	for _, fn := range []func() error{
		func() error { return v.Start(ctx, r) },
		func() error { return v.Shutdown(ctx, r) },
		func() error { return v.Snapshot(ctx, r, "s1") },
		func() error { return v.Restore(ctx, r, "s1") },
		func() error { return v.DeleteSnapshot(ctx, r, "s1") },
		func() error { return v.PowerOff(ctx, r) },
	} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"-T fusion start " + vmx + " nogui",
		"-T fusion stop " + vmx + " soft",
		"-T fusion snapshot " + vmx + " s1",
		"-T fusion revertToSnapshot " + vmx + " s1",
		"-T fusion deleteSnapshot " + vmx + " s1",
		"-T fusion list",
		"-T fusion stop " + vmx + " hard",
	}
	if got := f.lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands:\n%s", strings.Join(got, "\n"))
	}
	// An off VM is not stopped again.
	f = &fakeRunner{out: map[string]string{"list": "Total running VMs: 0\n"}}
	if err := newVmrun(f, "").PowerOff(ctx, r); err != nil || len(f.calls) != 1 {
		t.Errorf("PowerOff of an off VM: %v, %v", err, f.lines())
	}
	boom := errors.New("boom")
	f = &fakeRunner{errs: map[string]error{"list": boom}}
	if err := newVmrun(f, "").PowerOff(ctx, r); !errors.Is(err, boom) {
		t.Errorf("list failing: %v", err)
	}
}

func TestRemove(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := desktop.Ref{ID: "web", Dir: dir}
	if err := os.WriteFile(VMX(r), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{out: map[string]string{"list": "Total running VMs: 1\n" + VMX(r) + "\n"}}
	if err := newVmrun(f, "").Remove(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got := f.lines(); !reflect.DeepEqual(got, []string{"-T fusion list", "-T fusion stop " + VMX(r) + " hard", "-T fusion deleteVM " + VMX(r)}) {
		t.Errorf("Remove = %q", got)
	}
	// A VM whose .vmx is gone has nothing left to delete.
	_ = os.Remove(VMX(r))
	f = &fakeRunner{}
	if err := newVmrun(f, "").Remove(ctx, r); err != nil || len(f.calls) != 1 {
		t.Errorf("Remove of a gone VM: %v, %v", err, f.lines())
	}
	boom := errors.New("boom")
	_ = os.WriteFile(VMX(r), []byte("x"), 0o600)
	f = &fakeRunner{errs: map[string]error{"deleteVM": boom}}
	if err := newVmrun(f, "").Remove(ctx, r); !errors.Is(err, boom) {
		t.Errorf("deleteVM failing: %v", err)
	}
	f = &fakeRunner{errs: map[string]error{"list": boom}}
	if err := newVmrun(f, "").Remove(ctx, r); !errors.Is(err, boom) {
		t.Errorf("list failing: %v", err)
	}
}

func TestStates(t *testing.T) {
	ctx := context.Background()
	vms := t.TempDir()
	for _, id := range []string{"web", "db"} {
		d := filepath.Join(vms, id)
		_ = os.Mkdir(d, 0o700)
		_ = os.WriteFile(filepath.Join(d, id+".vmx"), []byte("x"), 0o600)
	}
	_ = os.Mkdir(filepath.Join(vms, "empty"), 0o700) // no .vmx: not a VM
	_ = os.WriteFile(filepath.Join(vms, "file"), nil, 0o600)
	f := &fakeRunner{out: map[string]string{"list": "Total running VMs: 2\n" + filepath.Join(vms, "web", "web.vmx") + "\n/elsewhere/other.vmx\n"}}
	got, err := newVmrun(f, vms).States(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]desktop.State{"web": desktop.StateRunning, "db": desktop.StateOff}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("States = %v", got)
	}
	// No VM directory yet.
	got, err = newVmrun(f, filepath.Join(vms, "none")).States(ctx)
	if err != nil || len(got) != 0 {
		t.Errorf("no dir: %v, %v", got, err)
	}
	boom := errors.New("boom")
	if _, err := newVmrun(&fakeRunner{errs: map[string]error{"list": boom}}, vms).States(ctx); !errors.Is(err, boom) {
		t.Errorf("list failing: %v", err)
	}
	// A vms path that is a file cannot be read.
	// (Windows reports a file path as not found, which means "no VMs".)
	if _, err := newVmrun(f, filepath.Join(vms, "file")).States(ctx); err == nil && runtime.GOOS != "windows" {
		t.Error("an unreadable vms dir must fail")
	}
}

func TestSamePathResolvesLinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	_ = os.Mkdir(real, 0o700)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks:", err)
	}
	_ = os.WriteFile(filepath.Join(real, "a.vmx"), nil, 0o600)
	if !samePath(filepath.Join(link, "a.vmx"), filepath.Join(real, "a.vmx")) {
		t.Error("a link and its target are one path")
	}
	if samePath(filepath.Join(real, "a.vmx"), filepath.Join(real, "b.vmx")) {
		t.Error("different files")
	}
}

func TestClone(t *testing.T) {
	ctx := context.Background()
	src := desktop.Ref{ID: "web", Dir: "/s"}
	dir := t.TempDir()
	dst := desktop.Spec{Ref: desktop.Ref{ID: "kid", Dir: dir}, Agent: filepath.Join(dir, "agent.sock")}
	f := &fakeRunner{onRun: func(args []string) {
		if args[2] == "clone" {
			_ = os.WriteFile(args[4], []byte("displayName = \"backroom-kid\"\nserial0.fileName = \"/s/agent.sock\"\n"), 0o600)
		}
	}}
	if err := newVmrun(f, "").Clone(ctx, src, dst); err != nil {
		t.Fatal(err)
	}
	if got := f.lines()[0]; got != "-T fusion clone "+filepath.Join("/s", "web.vmx")+" "+filepath.Join(dir, "kid.vmx")+" full -cloneName=backroom-kid" {
		t.Errorf("clone = %q", got)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "kid.vmx"))
	if !strings.Contains(string(data), `serial0.fileName = "`+dst.Agent+`"`) || strings.Contains(string(data), "/s/agent.sock") {
		t.Errorf("vmx = %q", data)
	}
	boom := errors.New("boom")
	if err := newVmrun(&fakeRunner{errs: map[string]error{"clone": boom}}, "").Clone(ctx, src, dst); !errors.Is(err, boom) {
		t.Errorf("clone failing: %v", err)
	}
	_ = os.Remove(filepath.Join(dir, "kid.vmx"))
	if err := newVmrun(&fakeRunner{}, "").Clone(ctx, src, dst); err == nil {
		t.Error("a clone with no .vmx must fail")
	}
}

func TestNotSupported(t *testing.T) {
	ctx := context.Background()
	v := newVmrun(&fakeRunner{}, "")
	r := desktop.Ref{ID: "web"}
	if _, err := v.Screenshot(ctx, r); !errors.Is(err, desktop.ErrNotSupported) {
		t.Errorf("Screenshot: %v", err)
	}
	if err := v.Keys(ctx, r, []input.Press{{Key: "a"}}); !errors.Is(err, desktop.ErrNotSupported) {
		t.Errorf("Keys: %v", err)
	}
	if err := v.Pointer(ctx, r, 1, 1, 0); !errors.Is(err, desktop.ErrNotSupported) {
		t.Errorf("Pointer: %v", err)
	}
}
