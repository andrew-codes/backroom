//go:build linux || darwin

package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/qemu"
)

const windowsAMD64Manifest = `{"schema":1,"arch":"amd64","os":"windows","disk":"win.qcow2","disk_format":"qcow2"}`

func windowsAMD64Bundle(t *testing.T) string {
	t.Helper()
	return bundle(t, windowsAMD64Manifest, map[string]string{"win.qcow2": "disk"})
}

// fakeOVMF points the OVMF lookup at stand-in files.
func fakeOVMF(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	code, vars := filepath.Join(dir, "OVMF_CODE.fd"), filepath.Join(dir, "OVMF_VARS.fd")
	for p, body := range map[string]string{code: "code", vars: "ovmf-template-vars"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(qemu.EnvOVMFCode, code)
	t.Setenv(qemu.EnvOVMFVars, vars)
}

func winAMD64Config(name string, mem config.Size) config.Config {
	return config.Config{Name: name, Resources: config.Resources{CPUs: 2, Memory: mem, Disk: 64 * config.GiB}}
}

// The qemu driver used to refuse windows/amd64 at Create; it now boots it.
func TestQEMUCreatesWindowsAMD64WithItsOwnVarsCopy(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-x86_64", `exit 0`)
	fakeOVMF(t)

	if _, err := b.Create(ctx, CreateSpec{Config: winAMD64Config("w1", 4*config.GiB), ImagePath: windowsAMD64Bundle(t)}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.vmDir("w1"), uefiVarsFile)); string(got) != "ovmf-template-vars" {
		t.Errorf("vars = %q, want the OVMF template", got)
	}
	if rec, _, err := b.load("w1"); err != nil || !rec.AgentOnCOM {
		t.Errorf("the record of a Windows amd64 VM must say its agent is on COM (rec %+v, err %v)", rec, err)
	}
	// Two VMs from one image must not share a variable store.
	if _, err := b.Create(ctx, CreateSpec{Config: winAMD64Config("w2", 4*config.GiB), ImagePath: windowsAMD64Bundle(t)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.vmDir("w1"), uefiVarsFile), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.vmDir("w2"), uefiVarsFile)); string(got) != "ovmf-template-vars" {
		t.Errorf("w2 vars = %q, a write to w1's store leaked", got)
	}

	// A bundle's own vars win over the template.
	withVars := bundle(t, `{"schema":1,"arch":"amd64","os":"windows","disk":"win.qcow2","disk_format":"qcow2","uefi_vars":"vars.fd"}`,
		map[string]string{"win.qcow2": "disk", "vars.fd": "bundle-vars"})
	if _, err := b.Create(ctx, CreateSpec{Config: winAMD64Config("w3", 4*config.GiB), ImagePath: withVars}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.vmDir("w3"), uefiVarsFile)); string(got) != "bundle-vars" {
		t.Errorf("w3 vars = %q, want the bundle's", got)
	}

	// Windows 11 needs 2GiB; a screen size cannot be set on the std VGA card.
	if _, err := b.Create(ctx, CreateSpec{Config: winAMD64Config("w4", config.GiB), ImagePath: windowsAMD64Bundle(t)}); err == nil || !strings.Contains(err.Error(), "2GiB") {
		t.Errorf("small memory err = %v", err)
	}
	sized := winAMD64Config("w5", 4*config.GiB)
	sized.Display = config.Display{Width: 1280, Height: 720}
	if _, err := b.Create(ctx, CreateSpec{Config: sized, ImagePath: windowsAMD64Bundle(t)}); err == nil || !strings.Contains(err.Error(), "std VGA") {
		t.Errorf("display size err = %v", err)
	}
	if _, err := os.Stat(b.vmDir("w5")); !os.IsNotExist(err) {
		t.Error("a refused Create must leave no VM directory")
	}
}

func TestQEMUCreateWindowsAMD64WithoutOVMFFails(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-x86_64", `exit 0`)
	t.Setenv(qemu.EnvOVMFCode, filepath.Join(t.TempDir(), "gone.fd"))
	t.Setenv(qemu.EnvOVMFVars, filepath.Join(t.TempDir(), "gone.fd"))
	_, err := b.Create(context.Background(), CreateSpec{Config: winAMD64Config("w", 4*config.GiB), ImagePath: windowsAMD64Bundle(t)})
	if err == nil || !strings.Contains(err.Error(), "OVMF") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(b.vmDir("w")); !os.IsNotExist(err) {
		t.Error("a failed Create must clean up")
	}
}

func startWindowsAMD64(t *testing.T, b *qemuBackend) (dir, qemuArgs string) {
	t.Helper()
	t.Setenv(EnvBootTimeout, "1s")
	fakeOVMF(t)
	dir = seed(t, b, "win", StateCreated)
	rec := &vmRecord{ID: "win", ImagePath: windowsAMD64Bundle(t), CPUs: 2, MemoryMiB: 4096, State: StateCreated}
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, uefiVarsFile), []byte("v"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, filepath.Join(t.TempDir(), "qemu.args")
}

func TestWindowsAMD64StartBuildsTheMachineAndStartsSwtpm(t *testing.T) {
	b := newTestBackend(t)
	dir, qemuArgs := startWindowsAMD64(t, b)
	swtpmArgs := filepath.Join(t.TempDir(), "swtpm.args")
	fakeSwtpm(t, swtpmArgs)
	// qemu records its command line, then fails so Start returns at once.
	fakeBin(t, "qemu-system-x86_64", `echo "$@" > `+qemuArgs+`; echo boom >&2; exit 1`)

	if err := b.Start(context.Background(), "win"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Start err = %v", err)
	}
	got, _ := os.ReadFile(qemuArgs)
	for _, want := range []string{
		"-machine q35,accel=",
		"-drive if=pflash,format=raw,unit=1,file=" + filepath.Join(dir, uefiVarsFile),
		"OVMF_CODE.fd",
		"-serial chardev:agent",
		"path=" + filepath.Join(dir, "agent.sock"),
		"-device ide-hd,drive=disk0,bus=ide.0",
		"-device e1000e,netdev=net0",
		"-device tpm-crb,tpmdev=tpm0",
		"path=" + filepath.Join(dir, tpmSocket),
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("qemu args missing %q:\n%s", want, got)
		}
	}
	tpm, _ := os.ReadFile(swtpmArgs)
	if !strings.Contains(string(tpm), "--tpm2") {
		t.Errorf("swtpm was not started for a Windows amd64 guest: %q", tpm)
	}
	// qemu failed to launch, so the TPM must not be left running.
	assertSwtpmGone(t, dir)
}

func TestWindowsAMD64StartWithoutSwtpmFails(t *testing.T) {
	b := newTestBackend(t)
	startWindowsAMD64(t, b)
	fakeBin(t, "qemu-system-x86_64", `exit 0`)
	t.Setenv("PATH", filepath.Dir(mustLook(t, "qemu-system-x86_64"))+string(os.PathListSeparator)+"/usr/bin:/bin")
	if err := b.Start(context.Background(), "win"); err == nil || !strings.Contains(err.Error(), "swtpm not found") {
		t.Fatalf("Start err = %v, want swtpm not found (Windows 11 needs a TPM)", err)
	}
}

func TestWindowsAMD64DeviceOverrides(t *testing.T) {
	b := newTestBackend(t)
	dir, qemuArgs := startWindowsAMD64(t, b)
	fakeSwtpm(t, filepath.Join(t.TempDir(), "swtpm.args"))
	fakeBin(t, "qemu-system-x86_64", `echo "$@" > `+qemuArgs+`; exit 1`)

	t.Setenv(EnvWindowsDisk, "virtio")
	t.Setenv(EnvWindowsNIC, "virtio")
	_ = b.Start(context.Background(), "win")
	got, _ := os.ReadFile(qemuArgs)
	if !strings.Contains(string(got), "virtio-blk-pci,drive=disk0,bootindex=0") || !strings.Contains(string(got), "virtio-net-pci,netdev=net0") {
		t.Errorf("virtio opt-in not applied: %s", got)
	}

	for _, env := range []string{EnvWindowsDisk, EnvWindowsNIC} {
		t.Setenv(EnvWindowsDisk, "")
		t.Setenv(EnvWindowsNIC, "")
		t.Setenv(env, "ide")
		if err := b.Start(context.Background(), "win"); err == nil || !strings.Contains(err.Error(), env) {
			t.Errorf("%s=ide: err = %v, want a refusal naming the variable", env, err)
		}
		assertSwtpmGone(t, dir)
	}
}

func TestWindowsAMD64BootTimeoutIsWindows(t *testing.T) {
	m := windowsManifest(t, windowsAMD64Bundle(t))
	if got := qemuBootTimeout(m); got != defaultWindowsBootTimeout {
		t.Errorf("boot timeout = %v, want %v", got, defaultWindowsBootTimeout)
	}
}

func TestSeedUEFIVarsAMD64NeedsX86Emulator(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv("PATH", t.TempDir())
	if err := b.seedUEFIVars(t.TempDir(), "", windowsManifest(t, windowsAMD64Bundle(t))); err == nil || !strings.Contains(err.Error(), qemu.Binary) {
		t.Errorf("err = %v, want it to name %s", err, qemu.Binary)
	}
}

// The Windows amd64 agent channel is COM1, which drops host to guest lines over
// about 4 KB; no other qemu guest has that limit.
func TestOnlyWindowsAMD64UsesCOM(t *testing.T) {
	for name, c := range map[string]struct {
		manifest string
		want     bool
	}{
		"windows amd64": {windowsAMD64Manifest, true},
		"windows arm64": {`{"schema":1,"arch":"arm64","os":"windows","disk":"d","disk_format":"qcow2"}`, false},
		"linux amd64":   {`{"schema":1,"arch":"amd64","disk":"d","disk_format":"qcow2"}`, false},
	} {
		dir := bundle(t, c.manifest, map[string]string{"d": "x", "win.qcow2": "x"})
		if got := usesCOM(windowsManifest(t, dir)); got != c.want {
			t.Errorf("%s: usesCOM = %v, want %v", name, got, c.want)
		}
	}
}

func TestAgentClientChunksOnlyOnCOM(t *testing.T) {
	b := newTestBackend(t)
	if got := b.agentClient("/vm", true).Chunk; got != agent.COMChunk {
		t.Errorf("COM chunk = %d, want %d", got, agent.COMChunk)
	}
	if got := b.agentClient("/vm", false).Chunk; got != 0 {
		t.Errorf("non-COM chunk = %d, want 0", got)
	}
}
