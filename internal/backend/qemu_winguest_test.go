//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// windowsBundle writes a ready-to-boot Windows 11 ARM64 bundle.
func windowsBundle(t *testing.T, withVars bool) string {
	t.Helper()
	dir := t.TempDir()
	manifest := `{"schema":1,"arch":"arm64","os":"windows","disk":"win.qcow2","disk_format":"qcow2"`
	if withVars {
		manifest += `,"uefi_vars":"vars.fd"`
		if err := os.WriteFile(filepath.Join(dir, "vars.fd"), []byte("bundle-vars"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest += "}"
	for name, body := range map[string]string{"manifest.json": manifest, "win.qcow2": "disk"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fakeFirmware points the UEFI lookup at stand-in files.
func fakeFirmware(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	code, vars := filepath.Join(dir, "code.fd"), filepath.Join(dir, "vars-template.fd")
	for p, body := range map[string]string{code: "code", vars: "template-vars"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(qemu.EnvUEFICode, code)
	t.Setenv(qemu.EnvUEFIVars, vars)
}

// fakeSwtpm installs a swtpm stand-in that records its arguments, writes a
// pidfile for a long sleeper whose command line names the vm directory, like
// the real daemonized swtpm does.
func fakeSwtpm(t *testing.T, argLog string) {
	t.Helper()
	fakeBin(t, "swtpm", `
echo "$@" > `+argLog+`
for a in "$@"; do case "$a" in file=*) pf=${a#file=};; esac; done
sh -c 'sleep 30; :' "$(dirname "$pf")" >/dev/null 2>&1 &
echo $! > "$pf"
sleep 0.3
`)
}

func TestWindowsCreateSeedsUEFIVars(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-aarch64", `exit 0`)
	fakeFirmware(t)
	cfg := func(name string, mem config.Size) config.Config {
		return config.Config{Name: name, Resources: config.Resources{CPUs: 2, Memory: mem, Disk: 64 * config.GiB}}
	}

	// Without a vars file in the bundle the QEMU template is copied.
	if _, err := b.Create(ctx, CreateSpec{Config: cfg("win-a", 4*config.GiB), ImagePath: windowsBundle(t, false)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.vmDir("win-a"), uefiVarsFile)); string(got) != "template-vars" {
		t.Errorf("vars = %q, want template", got)
	}
	// A bundle that ships its own vars wins.
	if _, err := b.Create(ctx, CreateSpec{Config: cfg("win-b", 4*config.GiB), ImagePath: windowsBundle(t, true)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.vmDir("win-b"), uefiVarsFile)); string(got) != "bundle-vars" {
		t.Errorf("vars = %q, want bundle vars", got)
	}
	// Windows needs memory.
	if _, err := b.Create(ctx, CreateSpec{Config: cfg("win-c", config.GiB), ImagePath: windowsBundle(t, false)}); err == nil || !strings.Contains(err.Error(), "2GiB") {
		t.Errorf("small memory err = %v", err)
	}
	// Missing firmware fails Create and leaves nothing behind.
	t.Setenv(qemu.EnvUEFIVars, filepath.Join(t.TempDir(), "gone.fd"))
	if _, err := b.Create(ctx, CreateSpec{Config: cfg("win-d", 4*config.GiB), ImagePath: windowsBundle(t, false)}); err == nil || !strings.Contains(err.Error(), "firmware not found") {
		t.Errorf("missing firmware err = %v", err)
	}
	if _, err := os.Stat(b.vmDir("win-d")); !os.IsNotExist(err) {
		t.Error("a failed Create must clean up")
	}
	// Without the emulator on PATH the template cannot be located.
	t.Setenv("PATH", t.TempDir())
	if _, err := b.Create(ctx, CreateSpec{Config: cfg("win-e", 4*config.GiB), ImagePath: windowsBundle(t, false)}); err == nil {
		t.Error("Create without qemu-img must fail")
	}
}

func TestSeedUEFIVarsNeedsEmulator(t *testing.T) {
	b := newTestBackend(t)
	t.Setenv("PATH", t.TempDir())
	m := windowsManifest(t, windowsBundle(t, false))
	if err := b.seedUEFIVars(t.TempDir(), "", m); err == nil || !strings.Contains(err.Error(), qemu.BinaryARM64) {
		t.Errorf("err = %v", err)
	}
}

func TestWindowsStartRunsSwtpmAndQEMU(t *testing.T) {
	b := newTestBackend(t)
	ctx := context.Background()
	t.Setenv(EnvBootTimeout, "1s")
	fakeFirmware(t)
	dir := seed(t, b, "win", StateCreated)
	rec := &vmRecord{ID: "win", ImagePath: windowsBundle(t, false), CPUs: 2, MemoryMiB: 4096, State: StateCreated}
	if err := b.save(dir, rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, uefiVarsFile), []byte("v"), 0o600); err != nil {
		t.Fatal(err)
	}

	if detectAccel(qemu.ArchARM64) == qemu.AccelHVF {
		// hvf cannot attach a TPM: no swtpm is needed or started.
		fakeBin(t, "qemu-system-aarch64", `echo bad-machine >&2; exit 1`)
		t.Setenv("PATH", filepath.Dir(mustLook(t, "qemu-system-aarch64"))+string(os.PathListSeparator)+"/usr/bin:/bin")
		if err := b.Start(ctx, "win"); err == nil || !strings.Contains(err.Error(), "bad-machine") || strings.Contains(err.Error(), "swtpm") {
			t.Fatalf("Start err = %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, swtpmPID)); err == nil {
			t.Error("hvf guest must not start swtpm")
		}
	} else {
		// No swtpm, no TPM, no Windows 11.
		fakeBin(t, "qemu-system-aarch64", `exit 0`)
		t.Setenv("PATH", filepath.Dir(mustLook(t, "qemu-system-aarch64"))+string(os.PathListSeparator)+"/usr/bin:/bin")
		if err := b.Start(ctx, "win"); err == nil || !strings.Contains(err.Error(), "swtpm not found") {
			t.Fatalf("Start err = %v", err)
		}

		// swtpm starts, then qemu fails: the TPM must not be left running.
		argLog := filepath.Join(t.TempDir(), "swtpm.args")
		fakeSwtpm(t, argLog)
		fakeBin(t, "qemu-system-aarch64", `echo bad-machine >&2; exit 1`)
		if err := b.Start(ctx, "win"); err == nil || !strings.Contains(err.Error(), "bad-machine") {
			t.Fatalf("Start err = %v", err)
		}
		args, _ := os.ReadFile(argLog)
		for _, want := range []string{"socket", "--tpm2", "--terminate", "--tpmstate dir=" + filepath.Join(dir, "tpm"), "--ctrl type=unixio,path=" + filepath.Join(dir, "tpm.sock")} {
			if !strings.Contains(string(args), want) {
				t.Errorf("swtpm args missing %q: %s", want, args)
			}
		}
		assertSwtpmGone(t, dir)
	}

	// qemu that exits at once, without a pidfile.
	fakeBin(t, "qemu-system-aarch64", `exit 0`)
	if err := b.Start(ctx, "win"); err == nil || !strings.Contains(err.Error(), "exited right after start") {
		t.Fatalf("Start err = %v", err)
	}
	assertSwtpmGone(t, dir)

	// Missing UEFI variable store for the vm.
	if err := os.Remove(filepath.Join(dir, uefiVarsFile)); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "win"); err == nil || !strings.Contains(err.Error(), "variable store") {
		t.Fatalf("Start err = %v", err)
	}
	// Missing firmware.
	t.Setenv(qemu.EnvUEFICode, filepath.Join(t.TempDir(), "gone.fd"))
	if err := b.Start(ctx, "win"); err == nil || !strings.Contains(err.Error(), "firmware not found") {
		t.Fatalf("Start err = %v", err)
	}
}

func TestStopSwtpmIgnoresJunk(t *testing.T) {
	b := newTestBackend(t)
	dir := t.TempDir()
	b.stopSwtpm(dir) // no pidfile
	for _, body := range []string{"junk", "1\n", ""} {
		if err := os.WriteFile(filepath.Join(dir, swtpmPID), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		b.stopSwtpm(dir)
	}
	if fileExistsAt(filepath.Join(dir, "nope")) {
		t.Error("missing file reported as existing")
	}
}

func TestStopEndsSwtpm(t *testing.T) {
	b := newTestBackend(t)
	dir := seed(t, b, "win", StateRunning)
	fakeSwtpm(t, filepath.Join(t.TempDir(), "args"))
	if err := b.startSwtpm(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, swtpmPID)); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(context.Background(), "win"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, swtpmPID)); !os.IsNotExist(err) {
		t.Error("Stop must remove the swtpm pidfile")
	}
}

func TestStartSwtpmFailure(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "swtpm", `echo no-tpm >&2; exit 1`)
	if err := b.startSwtpm(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "no-tpm") {
		t.Errorf("err = %v", err)
	}
}

func assertSwtpmGone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, swtpmPID)); err == nil {
		data, _ := os.ReadFile(filepath.Join(dir, swtpmPID))
		t.Errorf("swtpm pidfile left behind: %s", data)
	}
}

func windowsManifest(t *testing.T, dir string) *image.Manifest {
	t.Helper()
	m, err := image.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func mustLook(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestARM64LinuxNeedsNoWindowsMemoryMinimum(t *testing.T) {
	b := newTestBackend(t)
	fakeBin(t, "qemu-img", `shift $(($#-2)); : > "$1"`)
	fakeBin(t, "qemu-system-aarch64", `exit 0`)
	linux := bundle(t, `{"schema":1,"arch":"arm64","os":"linux","kernel":"Image","initrd":"initrd.img"}`,
		map[string]string{"Image": "K", "initrd.img": "I"})
	if _, err := b.Create(context.Background(), CreateSpec{
		Config:    config.Config{Name: "linux-a64", Resources: config.Resources{CPUs: 1, Memory: config.GiB, Disk: config.GiB}},
		ImagePath: linux,
	}); err != nil {
		t.Errorf("arm64 linux guest with 1GiB: %v", err)
	}
}

func TestQEMURefusesWindowsAMD64(t *testing.T) {
	b := newTestBackend(t)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"manifest.json": `{"schema":1,"arch":"amd64","os":"windows","disk":"win.qcow2","disk_format":"qcow2"}`, "win.qcow2": "disk",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{Name: "w", Resources: config.Resources{CPUs: 2, Memory: 4 * config.GiB, Disk: 64 * config.GiB}}
	_, err := b.Create(context.Background(), CreateSpec{Config: cfg, ImagePath: dir})
	if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "proxmox, libvirt and hyperv") {
		t.Fatalf("err = %v", err)
	}
}

func TestWindowsTPM(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name    string
		tpm     *bool
		accel   string
		want    bool
		wantErr bool
	}{
		{"default on tcg", nil, qemu.AccelTCG, true, false},
		{"default on kvm", nil, qemu.AccelKVM, true, false},
		{"default on hvf has none", nil, qemu.AccelHVF, false, false},
		{"false on tcg", &no, qemu.AccelTCG, false, false},
		{"false on hvf", &no, qemu.AccelHVF, false, false},
		{"true on kvm", &yes, qemu.AccelKVM, true, false},
		{"true on hvf is refused", &yes, qemu.AccelHVF, false, true},
	} {
		got, err := windowsTPM(&image.Manifest{TPM: c.tpm}, c.accel)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: got %v, %v", c.name, got, err)
		}
	}
}
