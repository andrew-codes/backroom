//go:build linux || darwin

package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/firecracker"
)

// fakeNet records the tap calls instead of changing the host.
type fakeNet struct {
	mu       sync.Mutex
	ups      []firecracker.Net
	downs    []firecracker.Net
	nat      []bool
	upErr    error
	downErr  error
	warning  string
	liveTaps map[string]bool
}

func (f *fakeNet) Up(_ context.Context, n firecracker.Net, nat bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upErr != nil {
		return "", f.upErr
	}
	f.ups, f.nat = append(f.ups, n), append(f.nat, nat)
	if f.liveTaps == nil {
		f.liveTaps = map[string]bool{}
	}
	f.liveTaps[n.Tap] = true
	return f.warning, nil
}

func (f *fakeNet) Down(_ context.Context, n firecracker.Net) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.downs = append(f.downs, n)
	delete(f.liveTaps, n.Tap)
	return f.downErr
}

// fakeFwd records the forwards Start was asked for.
type fakeFwd struct {
	mu      sync.Mutex
	calls   []fwdCall
	err     error
	nextPID int
}

type fwdCall struct {
	Dir, GuestIP string
	Forwards     []config.Forward
}

func (f *fakeFwd) Start(_ context.Context, dir, guestIP string, fw []config.Forward) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.calls = append(f.calls, fwdCall{dir, guestIP, fw})
	return f.nextPID, nil
}

type fcRig struct {
	*firecrackerBackend
	net *fakeNet
	fwd *fakeFwd
}

// newFCRig returns the driver over a short temporary state directory, with
// this test binary as firecracker and recorders for the host side effects.
func newFCRig(t *testing.T) *fcRig {
	t.Helper()
	home, err := os.MkdirTemp("", "fcb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv(envFakeFC, "1")
	t.Setenv(EnvBootTimeout, "20s")
	r := &fcRig{firecrackerBackend: newFirecracker(home), net: &fakeNet{}, fwd: &fakeFwd{}}
	r.bin = func() (string, error) { return os.Args[0], nil }
	r.firecrackerBackend.net, r.firecrackerBackend.fwd = r.net, r.fwd
	t.Cleanup(func() {
		// No fake firecracker may outlive its test.
		ents, _ := os.ReadDir(r.vmsDir())
		for _, e := range ents {
			_ = r.Stop(context.WithoutCancel(context.Background()), e.Name())
		}
	})
	return r
}

type bundleOpts struct {
	arch    string
	os      string
	kernel  bool
	initrd  bool
	disk    string // "", "raw" or "qcow2"
	cmdline string
}

func fcBundleDir(t *testing.T, o bundleOpts) string {
	t.Helper()
	dir := t.TempDir()
	m := map[string]any{"schema": 1, "arch": o.arch}
	if o.os != "" {
		m["os"] = o.os
	}
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if o.kernel {
		m["kernel"] = "vmlinux"
		write("vmlinux", []byte("kernel"))
	}
	if o.initrd {
		m["initrd"] = "initrd.img"
		write("initrd.img", []byte("initrd"))
	}
	if o.disk != "" {
		m["disk"], m["disk_format"] = "rootfs.img", o.disk
		write("rootfs.img", []byte("ROOTFS-CONTENTS"))
	}
	if o.cmdline != "" {
		m["cmdline"] = o.cmdline
	}
	data, _ := json.Marshal(m)
	write("manifest.json", data)
	return dir
}

func goodBundle(t *testing.T) string {
	return fcBundleDir(t, bundleOpts{arch: hostGuestArch(), kernel: true, initrd: true, disk: "raw", cmdline: "rdinit=/init"})
}

func fcSpec(t *testing.T, name, img string, mutate ...func(*config.Config)) CreateSpec {
	t.Helper()
	c := config.Config{
		Version: 1, Name: name,
		Image:     config.ImageRef{Name: "fc", Tag: "1"},
		Resources: config.Resources{CPUs: 2, Memory: 256 * config.MiB, Disk: 1 * config.GiB},
	}
	for _, m := range mutate {
		m(&c)
	}
	return CreateSpec{Config: c, ImagePath: img}
}

func fcMustCreate(t *testing.T, b Backend, spec CreateSpec) {
	t.Helper()
	if _, err := b.Create(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
}

func TestFirecrackerIdentity(t *testing.T) {
	r := newFCRig(t)
	if r.Name() != "firecracker" {
		t.Errorf("Name = %q", r.Name())
	}
}

func TestFirecrackerUnknownVM(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"status":      func() error { _, err := r.Status(ctx, "nope"); return err },
		"start":       func() error { return r.Start(ctx, "nope") },
		"stop":        func() error { return r.Stop(ctx, "nope") },
		"stopgrace":   func() error { return r.StopGraceful(ctx, "nope", time.Second) },
		"delete":      func() error { return r.Delete(ctx, "nope") },
		"exec":        func() error { _, err := r.Exec(ctx, "nope", ExecRequest{}); return err },
		"copy":        func() error { return r.Copy(ctx, "nope", CopyRequest{}) },
		"execstream":  func() error { _, err := r.ExecStream(ctx, "nope", ExecRequest{}, nil, nil); return err },
		"screenshot":  func() error { _, err := r.Screenshot(ctx, "nope"); return err },
		"input":       func() error { return r.Input(ctx, "nope", InputEvent{}) },
		"snapshot":    func() error { _, err := r.Snapshot(ctx, "nope", "s"); return err },
		"snapshots":   func() error { _, err := r.Snapshots(ctx, "nope"); return err },
		"restore":     func() error { return r.Restore(ctx, "nope", "s") },
		"delsnapshot": func() error { return r.DeleteSnapshot(ctx, "nope", "s") },
		"clone":       func() error { _, err := r.Clone(ctx, "nope", "x"); return err },
		"traversal":   func() error { _, err := r.Status(ctx, "../../etc"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
	if vms, err := r.List(ctx); err != nil || len(vms) != 0 {
		t.Errorf("List = %v, %v", vms, err)
	}
}

func TestFirecrackerCreateRejects(t *testing.T) {
	host := hostGuestArch()
	other := "arm64"
	if host == "arm64" {
		other = "amd64"
	}
	cases := []struct {
		name   string
		bundle bundleOpts
		mutate func(*config.Config)
		want   string
	}{
		{"windows", bundleOpts{arch: "arm64", os: "windows", disk: "raw"}, nil, "Linux guests only"},
		{"other arch", bundleOpts{arch: other, kernel: true}, nil, "cannot emulate"},
		{"no kernel", bundleOpts{arch: host, disk: "raw"}, nil, "no firmware"},
		{"qcow2", bundleOpts{arch: host, kernel: true, disk: "qcow2"}, nil, "raw disks only"},
		{"share mount", bundleOpts{arch: host, kernel: true}, func(c *config.Config) {
			c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/work"}}
		}, "not supported"},
		{"windows path", bundleOpts{arch: host, kernel: true}, func(c *config.Config) {
			c.Mounts = []config.Mount{{Source: t.TempDir(), Target: `C:\work`, Mode: config.MountCopy}}
		}, "Windows path"},
		{"powershell step", bundleOpts{arch: host, kernel: true}, func(c *config.Config) {
			c.Provision = []config.Provision{{Name: "x", Run: "y", Shell: config.ShellCmd}}
		}, "cmd"},
		{"bad name", bundleOpts{arch: host, kernel: true}, func(c *config.Config) { c.Name = "Bad Name" }, "invalid vm name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newFCRig(t)
			var mut []func(*config.Config)
			if tc.mutate != nil {
				mut = append(mut, tc.mutate)
			}
			_, err := r.Create(context.Background(), fcSpec(t, "box", fcBundleDir(t, tc.bundle), mut...))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if _, serr := r.Status(context.Background(), "box"); !errors.Is(serr, ErrNotFound) {
				t.Errorf("a rejected create left a VM: %v", serr)
			}
		})
	}
	t.Run("share is typed", func(t *testing.T) {
		r := newFCRig(t)
		_, err := r.Create(context.Background(), fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
			c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/work"}}
		}))
		if !errors.Is(err, ErrNotSupported) {
			t.Errorf("err = %v, want ErrNotSupported", err)
		}
	})
	t.Run("no image path", func(t *testing.T) {
		r := newFCRig(t)
		if _, err := r.Create(context.Background(), fcSpec(t, "box", "")); err == nil {
			t.Error("created without an image")
		}
	})
	t.Run("missing manifest", func(t *testing.T) {
		r := newFCRig(t)
		if _, err := r.Create(context.Background(), fcSpec(t, "box", t.TempDir())); err == nil {
			t.Error("created from an empty directory")
		}
	})
}

func TestFirecrackerCreateDiskAndDuplicates(t *testing.T) {
	r := newFCRig(t)
	img := goodBundle(t)
	fcMustCreate(t, r, fcSpec(t, "box", img))
	dir := r.vmDir("box")
	data, err := os.ReadFile(filepath.Join(dir, "disk.img"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("ROOTFS-CONTENTS")) {
		t.Errorf("disk does not start with the image's: %q", data[:min(len(data), 20)])
	}
	// The disk is grown to the requested size, never shrunk.
	if fi, _ := os.Stat(filepath.Join(dir, "disk.img")); fi.Size() != int64(config.GiB) {
		t.Errorf("disk size = %d, want %d", fi.Size(), int64(config.GiB))
	}
	// The image's own disk is untouched.
	if got, _ := os.ReadFile(filepath.Join(img, "rootfs.img")); string(got) != "ROOTFS-CONTENTS" {
		t.Errorf("image disk changed: %q", got)
	}
	if _, err := r.Create(context.Background(), fcSpec(t, "box", img)); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate: %v", err)
	}
	st, err := r.Status(context.Background(), "box")
	if err != nil || st.State != StateCreated || st.Addr != "" {
		t.Errorf("status = %+v, %v", st, err)
	}
	// The record keeps what Start needs and nothing secret.
	rec, _, _ := r.load("box")
	if rec.CPUs != 2 || rec.MemoryMiB != 256 || rec.NetIndex == nil || *rec.NetIndex != 0 {
		t.Errorf("record = %+v", rec)
	}
}

func TestFirecrackerCreateSocketPathTooLong(t *testing.T) {
	r := newFCRig(t)
	r.home = filepath.Join(r.home, strings.Repeat("x", 100))
	_, err := r.Create(context.Background(), fcSpec(t, "box", goodBundle(t)))
	if err == nil || !strings.Contains(err.Error(), "too long for unix sockets") {
		t.Fatalf("err = %v", err)
	}
}

func TestFirecrackerLifecycleWithNetwork(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	dir := r.vmDir("box")

	// The configuration firecracker was given.
	if got := fakeFCBody(t, dir, "/machine-config"); got["vcpu_count"] != 2.0 || got["mem_size_mib"] != 256.0 {
		t.Errorf("machine-config = %v", got)
	}
	boot := fakeFCBody(t, dir, "/boot-source")
	img := r.mustRecord(t, "box").ImagePath
	if boot["kernel_image_path"] != filepath.Join(img, "vmlinux") || boot["initrd_path"] != filepath.Join(img, "initrd.img") {
		t.Errorf("boot-source = %v", boot)
	}
	args := boot["boot_args"].(string)
	for _, want := range []string{"rdinit=/init", "console=ttyS0", "reboot=k", "panic=1", "root=/dev/vda", "ip=172.16.0.2::172.16.0.1:255.255.255.252::eth0:off"} {
		if !strings.Contains(args, want) {
			t.Errorf("boot_args %q lacks %q", args, want)
		}
	}
	if got := fakeFCBody(t, dir, "/drives/rootfs"); got["path_on_host"] != filepath.Join(dir, "disk.img") || got["is_root_device"] != true {
		t.Errorf("drive = %v", got)
	}
	if got := fakeFCBody(t, dir, "/network-interfaces/eth0"); got["host_dev_name"] != "bkfc0" || got["guest_mac"] != "06:00:ac:10:00:02" {
		t.Errorf("net = %v", got)
	}
	if got := fakeFCBody(t, dir, "/vsock"); got["uds_path"] != filepath.Join(dir, "vsock.sock") {
		t.Errorf("vsock = %v", got)
	}

	// The tap was set up with NAT, once.
	if len(r.net.ups) != 1 || r.net.ups[0].Tap != "bkfc0" || !r.net.nat[0] {
		t.Errorf("net ups = %+v nat %v", r.net.ups, r.net.nat)
	}
	st, _ := r.Status(ctx, "box")
	if st.State != StateRunning || st.Addr != "172.16.0.2" {
		t.Errorf("status = %+v", st)
	}
	if rec := r.mustRecord(t, "box"); rec.BootMillis <= 0 {
		t.Errorf("boot_ms = %d", rec.BootMillis)
	}
	// Starting a running VM does nothing.
	if err := r.Start(ctx, "box"); err != nil || len(r.net.ups) != 1 {
		t.Errorf("second start: %v ups=%d", err, len(r.net.ups))
	}
	vms, err := r.List(ctx)
	if err != nil || len(vms) != 1 || vms[0].State != StateRunning {
		t.Errorf("list = %+v, %v", vms, err)
	}

	// exec, with exit code and stderr, over vsock.
	res, err := r.Exec(ctx, "box", ExecRequest{Command: []string{"sh", "-c", "echo out; echo err >&2; exit 3"}})
	if err != nil || res.ExitCode != 3 || string(res.Stdout) != "out\n" || string(res.Stderr) != "err\n" {
		t.Errorf("exec = %+v, %v", res, err)
	}
	// streaming exec with stdin.
	var out, errb bytes.Buffer
	code, err := r.ExecStream(ctx, "box", ExecRequest{Command: []string{"cat"}, Stdin: strings.NewReader("piped in")}, &out, &errb)
	if err != nil || code != 0 || out.String() != "piped in" {
		t.Errorf("stream = %d %q, %v", code, out.String(), err)
	}
	// cp both ways.
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src.txt")
	_ = os.WriteFile(src, []byte("payload"), 0o600)
	inGuest := filepath.Join(tmp, "guest.txt")
	if err := r.Copy(ctx, "box", CopyRequest{HostPath: src, GuestPath: inGuest, ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(tmp, "back.txt")
	if err := r.Copy(ctx, "box", CopyRequest{HostPath: back, GuestPath: inGuest}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(back); string(got) != "payload" {
		t.Errorf("round trip = %q", got)
	}

	// Snapshots and clones need a stopped VM.
	if _, err := r.Snapshot(ctx, "box", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("snapshot of a running vm: %v", err)
	}
	if err := r.Restore(ctx, "box", "s"); !errors.Is(err, ErrRunning) {
		t.Errorf("restore of a running vm: %v", err)
	}
	if _, err := r.Clone(ctx, "box", "kid"); !errors.Is(err, ErrRunning) {
		t.Errorf("clone of a running vm: %v", err)
	}

	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if len(r.net.downs) != 1 || r.net.downs[0].Tap != "bkfc0" {
		t.Errorf("net downs = %+v", r.net.downs)
	}
	st, _ = r.Status(ctx, "box")
	if st.State != StateStopped || st.Addr != "" {
		t.Errorf("status after stop = %+v", st)
	}
	for _, f := range []string{"api.sock", "vsock.sock", "firecracker.pid", "net.up"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s left behind", f)
		}
	}
	if _, err := r.Exec(ctx, "box", ExecRequest{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("exec on a stopped vm: %v", err)
	}
	// A second stop is a no-op, and restart boots again with the same tap.
	if err := r.Stop(ctx, "box"); err != nil || len(r.net.downs) != 1 {
		t.Errorf("second stop: %v downs=%d", err, len(r.net.downs))
	}
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if len(r.net.ups) != 2 {
		t.Errorf("ups after restart = %d", len(r.net.ups))
	}

	if err := r.Delete(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Status(ctx, "box"); !errors.Is(err, ErrNotFound) {
		t.Errorf("status after delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.netDir(), "0")); err == nil {
		t.Error("the subnet marker survived delete")
	}
}

func (r *fcRig) mustRecord(t *testing.T, id string) *fcRecord {
	t.Helper()
	rec, _, err := r.load(id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestFirecrackerNetworkNone(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	img := fcBundleDir(t, bundleOpts{arch: hostGuestArch(), kernel: true})
	fcMustCreate(t, r, fcSpec(t, "box", img, func(c *config.Config) { c.Network.Mode = config.NetworkNone }))
	if rec := r.mustRecord(t, "box"); rec.NetIndex != nil {
		t.Errorf("a network-less vm got subnet %d", *rec.NetIndex)
	}
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	dir := r.vmDir("box")
	if len(r.net.ups) != 0 {
		t.Errorf("tap set up for network none: %+v", r.net.ups)
	}
	boot := fakeFCBody(t, dir, "/boot-source")
	if args := boot["boot_args"].(string); strings.Contains(args, "ip=") || strings.Contains(args, "root=") {
		t.Errorf("boot_args = %q", args)
	}
	for _, req := range fakeFCRequests(t, dir) {
		if strings.HasPrefix(req.Path, "/network-interfaces") || strings.HasPrefix(req.Path, "/drives") {
			t.Errorf("unexpected device %s", req.Path)
		}
	}
	// exec works with no network and no disk.
	res, err := r.Exec(ctx, "box", ExecRequest{Command: []string{"echo", "offline"}})
	if err != nil || string(res.Stdout) != "offline\n" {
		t.Errorf("exec = %+v, %v", res, err)
	}
	if st, _ := r.Status(ctx, "box"); st.Addr != "" {
		t.Errorf("addr = %q", st.Addr)
	}
	if err := r.Stop(ctx, "box"); err != nil || len(r.net.downs) != 0 {
		t.Errorf("stop: %v downs=%d", err, len(r.net.downs))
	}
}

func TestFirecrackerStartLogsNetworkWarning(t *testing.T) {
	r := newFCRig(t)
	r.net.warning = "the guest cannot reach beyond this host: no iptables"
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Start(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mustRead(t, filepath.Join(r.vmDir("box"), "firecracker.log"))), "no iptables") {
		t.Error("the warning is not in the log")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(p) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFirecrackerBootArgs(t *testing.T) {
	n, _ := firecracker.NetFor(1)
	m := func(arch, cmdline string) *imageManifestForTest {
		return &imageManifestForTest{Arch: arch, Cmdline: cmdline}
	}
	cases := []struct {
		name     string
		arch     string
		cmdline  string
		disk     bool
		net      *firecracker.Net
		want     []string
		wantNone []string
	}{
		{"defaults amd64", "amd64", "", false, nil, []string{"console=ttyS0", "reboot=k", "panic=1", "pci=off"}, []string{"root=", "ip="}},
		{"arm64 has no pci=off", "arm64", "", false, nil, []string{"console=ttyS0", "panic=1"}, []string{"pci=off"}},
		{"disk and net", "amd64", "", true, &n, []string{"root=/dev/vda", "rw", "ip=172.16.0.6::172.16.0.5:255.255.255.252::eth0:off"}, nil},
		{"image wins", "amd64", "console=hvc0 panic=5 root=/dev/vdb ro ip=dhcp pci=on reboot=w", true, &n,
			[]string{"console=hvc0", "panic=5", "root=/dev/vdb", "ip=dhcp", "pci=on", "reboot=w"}, []string{"console=ttyS0", "panic=1", "root=/dev/vda", "reboot=k", "pci=off", "172.16"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fcBootArgs(m(tc.arch, tc.cmdline).manifest(), tc.disk, tc.net)
			for _, w := range tc.want {
				if !containsField(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
			for _, w := range tc.wantNone {
				if strings.Contains(got, w) {
					t.Errorf("%q has %q", got, w)
				}
			}
		})
	}
}

func containsField(s, f string) bool {
	for _, x := range strings.Fields(s) {
		if x == f {
			return true
		}
	}
	return false
}

func TestFirecrackerPortForwardsStartBeforeBoot(t *testing.T) {
	r := newFCRig(t)
	r.fwd.nextPID = 0
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}, {Host: config.PortRange{Start: 9000, End: 9001}, Guest: config.PortRange{Start: 9100, End: 9101}, Protocol: "udp"}}
	}))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if len(r.fwd.calls) != 1 {
		t.Fatalf("forwarder calls = %d", len(r.fwd.calls))
	}
	call := r.fwd.calls[0]
	if call.GuestIP != "172.16.0.2" || call.Dir != r.vmDir("box") {
		t.Errorf("call = %+v", call)
	}
	want := []config.Forward{{Host: 8080, Guest: 80}, {Host: 9000, Guest: 9100, Protocol: "udp"}, {Host: 9001, Guest: 9101, Protocol: "udp"}}
	if len(call.Forwards) != len(want) {
		t.Fatalf("forwards = %+v", call.Forwards)
	}
	for i := range want {
		if call.Forwards[i] != want[i] {
			t.Errorf("forward %d = %+v, want %+v", i, call.Forwards[i], want[i])
		}
	}
}

func TestFirecrackerPortForwardFailureFailsStart(t *testing.T) {
	r := newFCRig(t)
	r.fwd.err = errors.New("address already in use")
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}
	}))
	err := r.Start(context.Background(), "box")
	if err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("err = %v", err)
	}
	// The tap that was already up is taken down again, and the VM is stopped.
	if len(r.net.downs) != 1 {
		t.Errorf("downs = %d", len(r.net.downs))
	}
	if st, _ := r.Status(context.Background(), "box"); st.State != StateStopped {
		t.Errorf("state = %s", st.State)
	}
}

func TestFirecrackerNetUpFailure(t *testing.T) {
	r := newFCRig(t)
	r.net.upErr = errors.New("operation not permitted")
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	err := r.Start(context.Background(), "box")
	if err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.vmDir("box"), "firecracker.pid")); err == nil {
		t.Error("firecracker was started without its tap")
	}
}

func TestFirecrackerStartFailures(t *testing.T) {
	t.Run("api fault", func(t *testing.T) {
		r := newFCRig(t)
		t.Setenv(envFakeFail, "/boot-source")
		fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
		err := r.Start(context.Background(), "box")
		if err == nil || !strings.Contains(err.Error(), "injected fault") || !strings.Contains(err.Error(), "firecracker.log") {
			t.Fatalf("err = %v", err)
		}
		if st, _ := r.Status(context.Background(), "box"); st.State == StateRunning {
			t.Error("a failed start left the vm running")
		}
		if len(r.net.downs) != 1 {
			t.Errorf("tap not removed: downs=%d", len(r.net.downs))
		}
	})
	t.Run("monitor dies", func(t *testing.T) {
		r := newFCRig(t)
		t.Setenv(envFakeCrash, "1")
		fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
		start := time.Now()
		err := r.Start(context.Background(), "box")
		if err == nil || !strings.Contains(err.Error(), "Kernel panic") {
			t.Fatalf("err = %v", err)
		}
		if time.Since(start) > 10*time.Second {
			t.Errorf("start waited %s for a dead guest", time.Since(start))
		}
	})
	t.Run("agent never answers", func(t *testing.T) {
		r := newFCRig(t)
		t.Setenv(envFakeNoAgent, "1")
		t.Setenv(EnvBootTimeout, "1s")
		fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
		err := r.Start(context.Background(), "box")
		if err == nil || !strings.Contains(err.Error(), "guest did not become ready") {
			t.Fatalf("err = %v", err)
		}
		if !GuestBooted(err) {
			t.Errorf("a guest that booted but never answered must be marked booted: %v", err)
		}
		if _, running := r.livePID(r.vmDir("box")); running {
			t.Error("firecracker left running")
		}
	})
	t.Run("no binary", func(t *testing.T) {
		r := newFCRig(t)
		r.bin = func() (string, error) { return "", errors.New("firecracker not found on PATH") }
		fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
		if err := r.Start(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("binary will not run", func(t *testing.T) {
		r := newFCRig(t)
		r.bin = func() (string, error) { return filepath.Join(t.TempDir(), "missing"), nil }
		fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
		if err := r.Start(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "start firecracker") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("image vanished", func(t *testing.T) {
		r := newFCRig(t)
		img := goodBundle(t)
		fcMustCreate(t, r, fcSpec(t, "box", img))
		_ = os.Remove(filepath.Join(img, "manifest.json"))
		if err := r.Start(context.Background(), "box"); err == nil {
			t.Fatal("started without a manifest")
		}
	})
}

func TestFirecrackerFindBinary(t *testing.T) {
	t.Setenv(EnvFirecrackerBin, "/opt/firecracker")
	if p, err := findFirecracker(); err != nil || p != "/opt/firecracker" {
		t.Errorf("%q, %v", p, err)
	}
	t.Setenv(EnvFirecrackerBin, "")
	t.Setenv("PATH", t.TempDir())
	if _, err := findFirecracker(); err == nil || !strings.Contains(err.Error(), EnvFirecrackerBin) {
		t.Errorf("err = %v", err)
	}
	fakeBin(t, "firecracker", "exit 0\n")
	if p, err := findFirecracker(); err != nil || filepath.Base(p) != "firecracker" {
		t.Errorf("%q, %v", p, err)
	}
}

func TestFirecrackerProvisionAndCopyMounts(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	work := t.TempDir()
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "seed.txt"), []byte("seeded"), 0o600)
	target := filepath.Join(work, "copied")
	marker := filepath.Join(work, "provisioned")
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Mounts = []config.Mount{{Source: src, Target: target, Mode: config.MountCopy}}
		c.Provision = []config.Provision{{Name: "mark", Run: `cat ` + filepath.Join(target, "seed.txt") + ` > ` + marker}}
	}))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, marker); string(got) != "seeded" {
		t.Errorf("provision saw %q", got)
	}
	rec := r.mustRecord(t, "box")
	if !rec.Copied || !rec.Provisioned {
		t.Errorf("record = %+v", rec)
	}
	// A second boot neither copies nor provisions again.
	_ = os.Remove(marker)
	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("provision ran again")
	}
}

func TestFirecrackerFailedProvisionFailsStart(t *testing.T) {
	r := newFCRig(t)
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Provision = []config.Provision{{Name: "boom", Run: "echo nope >&2; exit 4"}}
	}))
	err := r.Start(context.Background(), "box")
	if err == nil || !strings.Contains(err.Error(), `provision step "boom" failed with exit code 4`) {
		t.Fatalf("err = %v", err)
	}
	if st, _ := r.Status(context.Background(), "box"); st.State == StateRunning {
		t.Error("vm left running")
	}
	if rec := r.mustRecord(t, "box"); rec.Provisioned {
		t.Error("a failed provision was recorded as done")
	}
}

func TestFirecrackerFailedCopyMountFailsStart(t *testing.T) {
	r := newFCRig(t)
	src := t.TempDir()
	_ = os.Symlink("/etc/passwd", filepath.Join(src, "link")) // cp refuses symlinks
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Mounts = []config.Mount{{Source: src, Target: filepath.Join(t.TempDir(), "t"), Mode: config.MountCopy}}
	}))
	if err := r.Start(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "copy "+src) {
		t.Fatalf("err = %v", err)
	}
	if rec := r.mustRecord(t, "box"); rec.Copied {
		t.Error("a failed copy was recorded as done")
	}
}

func TestFirecrackerExecDefaults(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Env = map[string]string{"GREETING": "hello"}
	}))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	res, err := r.Exec(ctx, "box", ExecRequest{Command: []string{"sh", "-c", "echo $GREETING"}})
	if err != nil || string(res.Stdout) != "hello\n" {
		t.Errorf("exec = %+v, %v", res, err)
	}
	var out bytes.Buffer
	if _, err := r.ExecStream(ctx, "box", ExecRequest{Command: []string{"sh", "-c", "echo $GREETING"}}, &out, nil); err != nil || out.String() != "hello\n" {
		t.Errorf("stream = %q, %v", out.String(), err)
	}
}

func TestFirecrackerScreenshotAndInputAreNotSupported(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if _, err := r.Screenshot(ctx, "box"); !errors.Is(err, ErrNotSupported) || errors.Is(err, ErrNotImplemented) {
		t.Errorf("screenshot: %v", err)
	}
	if err := r.Input(ctx, "box", InputEvent{Kind: "key", Keys: "a"}); !errors.Is(err, ErrNotSupported) || errors.Is(err, ErrNotImplemented) {
		t.Errorf("input: %v", err)
	}
	if _, err := r.Screenshot(ctx, "box"); err == nil || !strings.Contains(err.Error(), "no display") {
		t.Errorf("the error does not say why: %v", err)
	}
}

func TestFirecrackerStatusNoticesADeadVM(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	pid, _ := r.livePID(r.vmDir("box"))
	killPID(pid)
	if !waitGone(pid, r.vmDir("box"), 5*time.Second) {
		t.Fatal("fake firecracker did not die")
	}
	st, err := r.Status(ctx, "box")
	if err != nil || st.State != StateStopped {
		t.Errorf("status = %+v, %v", st, err)
	}
	if rec := r.mustRecord(t, "box"); rec.State != StateStopped {
		t.Errorf("record = %s", rec.State)
	}
}

func TestFirecrackerStatusAndListTolerateTapCleanupFailure(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	pid, _ := r.livePID(r.vmDir("box"))
	killPID(pid)
	if !waitGone(pid, r.vmDir("box"), 5*time.Second) {
		t.Fatal("fake firecracker did not die")
	}
	r.net.downErr = errors.New("sudo: a password is required")
	st, err := r.Status(ctx, "box")
	if err != nil || st.State != StateStopped {
		t.Fatalf("status = %+v, %v", st, err)
	}
	list, err := r.List(ctx)
	if err != nil || len(list) != 1 || list[0].State != StateStopped {
		t.Fatalf("list = %+v, %v", list, err)
	}
	r.net.mu.Lock()
	r.net.downErr = nil
	r.net.mu.Unlock()
	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if r.net.liveTaps["bkfc0"] {
		t.Error("the tap was not removed by the later Stop")
	}
}

func TestFirecrackerStopGraceful(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			old := hostGuestArch
			hostGuestArch = func() string { return arch }
			t.Cleanup(func() { hostGuestArch = old })
			r := newFCRig(t)
			ctx := context.Background()
			img := fcBundleDir(t, bundleOpts{arch: arch, kernel: true})
			fcMustCreate(t, r, fcSpec(t, "box", img, func(c *config.Config) { c.Network.Mode = config.NetworkNone }))
			if err := r.Start(ctx, "box"); err != nil {
				t.Fatal(err)
			}
			dir := r.vmDir("box")
			if err := r.StopGraceful(ctx, "box", 5*time.Second); err != nil {
				t.Fatal(err)
			}
			st, _ := r.Status(ctx, "box")
			if st.State != StateStopped {
				t.Errorf("state = %s", st.State)
			}
			// Only amd64 asks the guest first: Firecracker has no Ctrl+Alt+Del on arm64.
			var asked bool
			for _, req := range fakeFCRequests(t, dir) {
				if req.Path == "/actions" && req.Body["action_type"] == "SendCtrlAltDel" {
					asked = true
				}
			}
			if asked != (arch == "amd64") {
				t.Errorf("ctrl-alt-del sent = %v on %s", asked, arch)
			}
		})
	}
	t.Run("stopped vm", func(t *testing.T) {
		r := newFCRig(t)
		fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
		if err := r.StopGraceful(context.Background(), "box", time.Second); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFirecrackerStopReportsTapRemovalFailure(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	r.net.downErr = errors.New("operation not permitted")
	err := r.Stop(ctx, "box")
	if err == nil || !strings.Contains(err.Error(), "remove tap bkfc0") {
		t.Fatalf("err = %v", err)
	}
	// Nothing keeps running even so.
	if _, running := r.livePID(r.vmDir("box")); running {
		t.Error("firecracker still running")
	}
	r.net.downErr = nil
	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if r.net.liveTaps["bkfc0"] {
		t.Error("the tap leaked after the failed Stop")
	}
}

func TestFirecrackerSnapshotRestoreClone(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Ports = []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}
		c.Provision = []config.Provision{{Name: "p", Run: "true"}}
	}))
	disk := filepath.Join(r.vmDir("box"), "disk.img")
	write := func(path, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(disk, "state-one")

	snap, err := r.Snapshot(ctx, "box", "one")
	if err != nil || snap.Name != "one" || snap.Created.IsZero() {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	if _, err := r.Snapshot(ctx, "box", "one"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := r.Snapshot(ctx, "box", "bad name!"); err == nil {
		t.Error("an invalid snapshot name was accepted")
	}
	write(disk, "state-two")
	if _, err := r.Snapshot(ctx, "box", "two"); err != nil {
		t.Fatal(err)
	}
	list, err := r.Snapshots(ctx, "box")
	if err != nil || len(list) != 2 || list[0].Name != "one" || list[1].Name != "two" {
		t.Errorf("snapshots = %+v, %v", list, err)
	}

	// Restore rewinds the disk and keeps the snapshot.
	write(disk, "state-three")
	if err := r.Restore(ctx, "box", "one"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, disk); string(got) != "state-one" {
		t.Errorf("disk after restore = %q", got)
	}
	if err := r.Restore(ctx, "box", "one"); err != nil {
		t.Errorf("restoring twice: %v", err)
	}
	if err := r.Restore(ctx, "box", "missing"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore of a missing snapshot: %v", err)
	}

	// A branch is a separate VM with the same disk, its own subnet and no ports.
	kid, err := r.Clone(ctx, "box", "kid")
	if err != nil || kid.Name != "kid" {
		t.Fatalf("clone = %+v, %v", kid, err)
	}
	if got := mustRead(t, filepath.Join(r.vmDir("kid"), "disk.img")); string(got) != "state-one" {
		t.Errorf("branch disk = %q", got)
	}
	write(filepath.Join(r.vmDir("kid"), "disk.img"), "kid-only")
	if got := mustRead(t, disk); string(got) != "state-one" {
		t.Errorf("the source saw the branch's write: %q", got)
	}
	krec, brec := r.mustRecord(t, "kid"), r.mustRecord(t, "box")
	if krec.NetIndex == nil || *krec.NetIndex == *brec.NetIndex {
		t.Errorf("subnets: kid %v, box %v", krec.NetIndex, brec.NetIndex)
	}
	if len(krec.Ports) != 0 || len(krec.Snapshots) != 0 || krec.State != StateCreated {
		t.Errorf("branch record = %+v", krec)
	}
	if _, err := r.Clone(ctx, "box", "kid"); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate clone: %v", err)
	}
	if _, err := r.Clone(ctx, "box", "Bad Name"); err == nil {
		t.Error("an invalid branch name was accepted")
	}

	// Deleting a snapshot leaves the others and the disk.
	if err := r.DeleteSnapshot(ctx, "box", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(r.snapshotDisk(r.vmDir("box"), "one"))); err == nil {
		t.Error("the snapshot's files remain")
	}
	if err := r.DeleteSnapshot(ctx, "box", "one"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if list, _ := r.Snapshots(ctx, "box"); len(list) != 1 || list[0].Name != "two" {
		t.Errorf("snapshots = %+v", list)
	}
	// Deleting the branch does not touch the source.
	if err := r.Delete(ctx, "kid"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, disk); string(got) != "state-one" {
		t.Errorf("source disk = %q", got)
	}
}

func TestFirecrackerSnapshotRestoresFirstBootState(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	work := t.TempDir()
	marker := filepath.Join(work, "ran")
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Provision = []config.Provision{{Name: "p", Run: "echo x >> " + marker}}
	}))
	// Snapshot before the first boot: restoring it makes provision run again.
	if _, err := r.Snapshot(ctx, "box", "fresh"); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if !r.mustRecord(t, "box").Provisioned {
		t.Fatal("not provisioned")
	}
	if err := r.Restore(ctx, "box", "fresh"); err != nil {
		t.Fatal(err)
	}
	if r.mustRecord(t, "box").Provisioned {
		t.Error("restore kept the provisioned flag of a later state")
	}
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, marker); string(got) != "x\nx\n" {
		t.Errorf("provision ran %q", got)
	}
}

func TestFirecrackerSnapshotWithoutDisk(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	img := fcBundleDir(t, bundleOpts{arch: hostGuestArch(), kernel: true, initrd: true})
	fcMustCreate(t, r, fcSpec(t, "box", img, func(c *config.Config) { c.Network.Mode = config.NetworkNone }))
	if _, err := r.Snapshot(ctx, "box", "s"); err != nil {
		t.Fatal(err)
	}
	if err := r.Restore(ctx, "box", "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Clone(ctx, "box", "kid"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.vmDir("kid"), "disk.img")); err == nil {
		t.Error("a diskless vm got a disk")
	}
}

func TestFirecrackerListIsSorted(t *testing.T) {
	r := newFCRig(t)
	img := goodBundle(t)
	for _, n := range []string{"zed", "alpha", "mid"} {
		fcMustCreate(t, r, fcSpec(t, n, img))
	}
	// A stray file and a directory that is not a VM are ignored.
	_ = os.WriteFile(filepath.Join(r.vmsDir(), "stray"), nil, 0o600)
	_ = os.Mkdir(filepath.Join(r.vmsDir(), "empty"), 0o700)
	vms, err := r.List(context.Background())
	if err != nil || len(vms) != 3 {
		t.Fatalf("%+v, %v", vms, err)
	}
	for i, want := range []string{"alpha", "mid", "zed"} {
		if vms[i].VM.Name != want {
			t.Errorf("vms[%d] = %s, want %s", i, vms[i].VM.Name, want)
		}
	}
}

func TestFirecrackerSubnetAllocation(t *testing.T) {
	r := newFCRig(t)
	img := goodBundle(t)
	for i, n := range []string{"a", "b", "c"} {
		fcMustCreate(t, r, fcSpec(t, n, img))
		if got := *r.mustRecord(t, n).NetIndex; got != i {
			t.Errorf("%s got subnet %d, want %d", n, got, i)
		}
	}
	// A freed index is reused, the lowest first.
	if err := r.Delete(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	fcMustCreate(t, r, fcSpec(t, "d", img))
	if got := *r.mustRecord(t, "d").NetIndex; got != 1 {
		t.Errorf("d got subnet %d, want 1", got)
	}
}

func TestFirecrackerSubnetMarkers(t *testing.T) {
	r := newFCRig(t)
	img := goodBundle(t)
	fcMustCreate(t, r, fcSpec(t, "live", img))
	marker := func(i int) string { return filepath.Join(r.netDir(), strconv.Itoa(i)) }
	old := time.Now().Add(-time.Hour)

	// A marker of a VM that exists is never taken, however old.
	_ = os.Chtimes(marker(0), old, old)
	if got, err := r.allocNet("other"); err != nil || got != 1 {
		t.Errorf("alloc = %d, %v; want 1", got, err)
	}
	// A young marker with no VM is kept: its create may be in flight.
	if got, err := r.allocNet("another"); err != nil || got != 2 {
		t.Errorf("alloc = %d, %v; want 2", got, err)
	}
	// An old marker with no VM is stale and reclaimed.
	_ = os.Chtimes(marker(1), old, old)
	if got, err := r.allocNet("reclaimer"); err != nil || got != 1 {
		t.Errorf("alloc = %d, %v; want 1", got, err)
	}
	// A marker whose VM now has another subnet is stale too.
	_ = os.WriteFile(marker(5), []byte("live"), 0o600)
	_ = os.Chtimes(marker(5), old, old)
	r.releaseNet(0, "someone-else") // not the owner: must stay
	if _, err := os.Stat(marker(0)); err != nil {
		t.Error("release removed another VM's marker")
	}
	r.releaseNet(-1, "x") // no network: nothing to do
	if !r.staleMarker(marker(5), 5) {
		t.Error("a marker the VM does not use is not stale")
	}
}

func TestFirecrackerCreateFailureReleasesTheSubnet(t *testing.T) {
	r := newFCRig(t)
	img := goodBundle(t)
	// A disk that cannot be copied fails after the VM directory exists.
	_ = os.Remove(filepath.Join(img, "rootfs.img"))
	if _, err := r.Create(context.Background(), fcSpec(t, "box", img)); err == nil {
		t.Fatal("create succeeded without a disk")
	}
	if _, err := os.Stat(r.vmDir("box")); err == nil {
		t.Error("vm directory left behind")
	}
	ents, _ := os.ReadDir(r.netDir())
	if len(ents) != 0 {
		t.Errorf("markers left: %v", ents)
	}
}

func TestExecForwarderServesUntilKilled(t *testing.T) {
	guest, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guest.Close() }()
	go func() {
		for {
			c, err := guest.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	host := freeTCPPort(t)
	dir, err := os.MkdirTemp("", "fcf")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	f := execForwarder{exe: os.Args[0], env: []string{envFakePortfwd + "=1"}}
	pid, err := f.Start(context.Background(), dir, "127.0.0.1", []config.Forward{{Host: host, Guest: guest.Addr().(*net.TCPAddr).Port}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host)))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Errorf("echo = %q, %v", buf, err)
	}
	_ = c.Close()
	killPID(pid)
	if !waitGone(pid, dir, 5*time.Second) {
		t.Error("helper did not exit")
	}
}

func TestExecForwarderFailures(t *testing.T) {
	dir, err := os.MkdirTemp("", "fcf")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// A port that is taken fails the start, with the helper's own message.
	taken, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = taken.Close() }()
	busy := taken.Addr().(*net.TCPAddr).Port
	f := execForwarder{exe: os.Args[0], env: []string{envFakePortfwd + "=1"}}
	_, err = f.Start(context.Background(), dir, "127.0.0.1", []config.Forward{{Host: busy, Guest: 80}})
	if err == nil || !strings.Contains(err.Error(), "helper exited") || !strings.Contains(err.Error(), strconv.Itoa(busy)) {
		t.Errorf("busy port: %v", err)
	}
	// A helper that never binds is given up on when the context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	sleeper := execForwarder{exe: "sleep", env: nil}
	if _, err := sleeper.Start(ctx, dir, "127.0.0.1", []config.Forward{{Host: 1, Guest: 1}}); err == nil {
		t.Error("a helper that never reports ready was accepted")
	}
	// A helper that cannot be started.
	missing := execForwarder{exe: filepath.Join(dir, "nope")}
	if _, err := missing.Start(context.Background(), dir, "127.0.0.1", []config.Forward{{Host: 1, Guest: 1}}); err == nil {
		t.Error("a missing helper was accepted")
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func TestFirecrackerRealForwarderStopsWithTheVM(t *testing.T) {
	r := newFCRig(t)
	r.firecrackerBackend.fwd = execForwarder{exe: os.Args[0], env: []string{envFakePortfwd + "=1"}}
	r.net.warning = ""
	// The guest address is not reachable here, so only the binding is checked.
	host := freeTCPPort(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t), func(c *config.Config) {
		c.Ports = []config.Port{{Host: config.Single(host), Guest: config.Single(80)}}
	}))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	dir := r.vmDir("box")
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host)))
	if err != nil {
		t.Fatalf("the forward is not bound: %v", err)
	}
	_ = c.Close()
	pid, ok := readLivePID(filepath.Join(dir, "portfwd.pid"), dir)
	if !ok {
		t.Fatal("no live forwarder")
	}
	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if waitGone(pid, dir, 0) == false {
		t.Error("the forwarder outlived the VM")
	}
	// The kernel drops a dead process's sockets just after its cmdline goes
	// empty, which is what waitGone sees, so the close is polled.
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host)))
		if err != nil {
			return
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatal("the port is still bound after stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCloneFileAndSparseCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	data := make([]byte, 3*sparseBlock+123)
	copy(data[sparseBlock:], "middle-block")
	copy(data[len(data)-5:], "tail!")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dst")
	if err := cloneFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, dst); !bytes.Equal(got, data) {
		t.Error("copy differs from the source")
	}
	// Overwriting replaces atomically and leaves no temporary file.
	if err := cloneFile(src, dst); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Errorf("directory has %d entries: %v", len(ents), ents)
	}
	if err := cloneFile(filepath.Join(dir, "missing"), filepath.Join(dir, "x")); err == nil {
		t.Error("copy of a missing file succeeded")
	}
	if err := cloneFile(src, filepath.Join(dir, "no-such-dir", "x")); err == nil {
		t.Error("copy into a missing directory succeeded")
	}
	// A hole stays a hole: the copy of an empty file of any size is sparse.
	zero := filepath.Join(dir, "zero")
	f, _ := os.Create(zero)
	_ = f.Truncate(8 << 20)
	_ = f.Close()
	zdst := filepath.Join(dir, "zero.copy")
	if err := cloneFile(zero, zdst); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(zdst)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, zdst); !bytes.Equal(got, make([]byte, 8<<20)) {
		t.Errorf("the copy of an empty file has %d bytes, want %d zeros", len(got), 8<<20)
	}
	// Intent: a snapshot or branch costs only the space the guest has written
	// (cloneFile). Stat_t.Blocks counts 512 byte units on Linux and macOS.
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("stat gave a %T", fi.Sys())
	}
	if used := st.Blocks * 512; used >= 1<<20 {
		t.Errorf("the copy of an empty file takes %d bytes on disk, want a hole", used)
	}
}

func TestStartDetachedOutlivesNothingItNeedsAndLogs(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	pid, exited, err := startDetached("sh", []string{"-c", "echo $FOO; echo oops >&2"}, []string{"FOO=bar"}, log)
	if err != nil || pid <= 0 {
		t.Fatalf("%d, %v", pid, err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("process did not end")
	}
	if got := string(mustRead(t, log)); got != "bar\noops\n" {
		t.Errorf("log = %q", got)
	}
	if _, _, err := startDetached(filepath.Join(dir, "nope"), nil, nil, log); err == nil {
		t.Error("a missing binary started")
	}
	if _, _, err := startDetached("sh", nil, nil, filepath.Join(dir, "no-dir", "log")); err == nil {
		t.Error("an unwritable log was accepted")
	}
	appendLog(filepath.Join(dir, "no-dir", "x"), "ignored") // must not panic
}

func TestRouterSelectsFirecrackerByDefinition(t *testing.T) {
	r := newFCRig(t)
	router, err := NewRouter("qemu", map[string]Factory{
		"qemu":        func() (Backend, error) { return NewStub("qemu"), nil },
		"firecracker": func() (Backend, error) { return r, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	spec := fcSpec(t, "box", goodBundle(t), func(c *config.Config) { c.Backend = config.BackendFirecracker })
	if _, err := router.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	// Every later call finds the owner by name.
	if st, err := router.Status(ctx, "box"); err != nil || st.State != StateCreated {
		t.Errorf("status = %+v, %v", st, err)
	}
	if _, err := router.Screenshot(ctx, "box"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("screenshot through the router: %v", err)
	}
	if err := router.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if res, err := router.Exec(ctx, "box", ExecRequest{Command: []string{"echo", "routed"}}); err != nil || string(res.Stdout) != "routed\n" {
		t.Errorf("exec = %+v, %v", res, err)
	}
	if err := router.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if vms, err := router.List(ctx); err != nil || len(vms) != 1 {
		t.Errorf("list = %+v, %v", vms, err)
	}
	// A graceful stop reaches the driver too.
	if err := router.StopGraceful(ctx, "box", time.Second); err != nil {
		t.Errorf("stop graceful: %v", err)
	}
}

func TestNewFirecrackerDefaultUsesTheStateDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BACKROOM_HOME", home)
	b, err := newFirecrackerDefault()
	if err != nil {
		t.Fatal(err)
	}
	fb := b.(*firecrackerBackend)
	if fb.home != home || fb.Name() != "firecracker" || fb.vmsDir() != filepath.Join(home, "firecracker", "vms") {
		t.Errorf("%+v", fb)
	}
}

func TestFirecrackerCorruptRecord(t *testing.T) {
	r := newFCRig(t)
	if err := os.MkdirAll(r.vmDir("bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.vmDir("bad"), "vm.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Status(context.Background(), "bad"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a corrupt record is not a missing vm: %v", err)
	}
	if _, err := r.List(context.Background()); err == nil {
		t.Error("List ignored a corrupt record")
	}
}

func TestFirecrackerDeleteOfRunningVMStopsIt(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	pid, _ := r.livePID(r.vmDir("box"))
	if err := r.Delete(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if waitGone(pid, r.vmDir("box"), 0) == false {
		t.Error("firecracker survived delete")
	}
	if len(r.net.downs) != 1 {
		t.Errorf("tap downs = %d", len(r.net.downs))
	}
}

func TestFirecrackerStartWithACancelledContext(t *testing.T) {
	r := newFCRig(t)
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Start(ctx, "box"); err == nil {
		t.Fatal("start succeeded with a cancelled context")
	}
	if _, running := r.livePID(r.vmDir("box")); running {
		t.Error("firecracker left running")
	}
}

func TestFirecrackerPauseAndResume(t *testing.T) {
	r := newFCRig(t)
	ctx := context.Background()
	fcMustCreate(t, r, fcSpec(t, "box", goodBundle(t)))
	if err := r.Pause(ctx, "box"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("pause of a stopped vm: %v", err)
	}
	if err := r.Start(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if err := r.Pause(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if err := r.Pause(ctx, "box"); err != nil {
		t.Errorf("second pause: %v", err)
	}
	if st, err := r.Status(ctx, "box"); err != nil || st.State != StatePaused {
		t.Fatalf("status after pause = %v, %v", st.State, err)
	}
	if _, err := r.Exec(ctx, "box", ExecRequest{Command: []string{"true"}}); !errors.Is(err, ErrPaused) {
		t.Errorf("exec while paused: %v, want ErrPaused", err)
	}
	if _, err := r.ExecStream(ctx, "box", ExecRequest{Command: []string{"true"}}, nil, nil); !errors.Is(err, ErrPaused) {
		t.Errorf("exec stream while paused: %v, want ErrPaused", err)
	}
	if err := r.Copy(ctx, "box", CopyRequest{}); !errors.Is(err, ErrPaused) {
		t.Errorf("cp while paused: %v, want ErrPaused", err)
	}
	if err := r.Start(ctx, "box"); !errors.Is(err, ErrPaused) {
		t.Errorf("start while paused: %v, want ErrPaused", err)
	}
	if err := r.Resume(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if err := r.Resume(ctx, "box"); err != nil {
		t.Errorf("second resume: %v", err)
	}
	if st, _ := r.Status(ctx, "box"); st.State != StateRunning {
		t.Errorf("status after resume = %v", st.State)
	}
	if res, err := r.Exec(ctx, "box", ExecRequest{Command: []string{"echo", "hi"}}); err != nil || string(res.Stdout) != "hi\n" {
		t.Errorf("exec after resume = %+v, %v", res, err)
	}
	// A paused VM can be stopped, and a dead paused VM reads as stopped.
	if err := r.Pause(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Status(ctx, "box"); st.State != StateStopped {
		t.Errorf("status after stop = %v", st.State)
	}
	if err := r.Pause(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm: %v", err)
	}
}

func TestFirecrackerCreateRejectsDisplaySize(t *testing.T) {
	r := newFCRig(t)
	spec := fcSpec(t, "box", goodBundle(t))
	spec.Config.Display = config.Display{Width: 1024, Height: 600}
	if _, err := r.Create(context.Background(), spec); !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "no display") {
		t.Errorf("display size: %v, want ErrNotSupported naming the missing display", err)
	}
	if _, _, err := r.load("box"); !errors.Is(err, ErrNotFound) {
		t.Error("a rejected VM must not be left behind")
	}
	spec.Config.Display = config.Display{Scale: 1}
	if _, err := r.Create(context.Background(), spec); err != nil {
		t.Errorf("scale 1 is the natural density: %v", err)
	}
}
