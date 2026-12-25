package qemu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

func TestArgsDirectKernelBoot(t *testing.T) {
	m := Machine{
		Name: "demo", Accel: AccelKVM, CPUs: 4, MemoryMiB: 2048,
		Kernel: "/img/vmlinuz", Initrd: "/img/initrd", Cmdline: "console=tty0",
		Disk: "/vm/disk.qcow2", DiskFormat: "qcow2",
		QMPSocket: "/vm/qmp.sock", AgentSocket: "/vm/agent.sock", PIDFile: "/vm/qemu.pid",
		Ports: []config.Port{{Host: config.Single(8080), Guest: config.Single(80), Protocol: "tcp"}, {Host: config.Single(5353), Guest: config.Single(53), Protocol: "udp"}},
	}
	a := strings.Join(m.Args(), " ")
	for _, want := range []string{
		"-machine q35,accel=kvm", "-cpu host", "-smp 4", "-m 2048",
		"-display none", "-vga std", "-daemonize", "-pidfile /vm/qemu.pid", "-no-reboot",
		"-chardev socket,id=qmp,path=/vm/qmp.sock,server=on,wait=off",
		"-chardev socket,id=agent,path=/vm/agent.sock,server=on,wait=off", "-serial chardev:agent",
		"hostfwd=tcp:127.0.0.1:8080-:80,hostfwd=udp:127.0.0.1:5353-:53",
		"file=/vm/disk.qcow2,format=qcow2", "-kernel /img/vmlinuz", "-initrd /img/initrd", "-append console=tty0",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("args missing %q:\n%s", want, a)
		}
	}
}

func TestArgsTCGAndDiskBoot(t *testing.T) {
	m := Machine{Name: "d", Accel: AccelTCG, CPUs: 1, MemoryMiB: 256, Disk: "/a,b/disk", DiskFormat: "raw"}
	args := m.Args()
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "accel=tcg") || !strings.Contains(joined, "-cpu max") {
		t.Errorf("tcg flags missing: %s", joined)
	}
	if slices.Contains(args, "-kernel") {
		t.Error("disk boot must not pass -kernel")
	}
	if !strings.Contains(joined, "file=/a,,b/disk") {
		t.Errorf("commas in paths must be escaped: %s", joined)
	}
}

// fakeQMP answers like QEMU: greeting, capabilities, then canned replies,
// with an event interleaved to prove it is skipped.
func fakeQMP(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "brqmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "q.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{}}}` + "\n"))
		dec := json.NewDecoder(conn)
		for {
			var req struct{ Execute string }
			if dec.Decode(&req) != nil {
				return
			}
			switch req.Execute {
			case "boom":
				_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"no way"}}` + "\n"))
			case "query-status":
				_, _ = conn.Write([]byte(`{"event":"STOP"}` + "\n" + `{"return":{"status":"running"}}` + "\n"))
			default:
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			}
		}
	}()
	return sock
}

func TestQMP(t *testing.T) {
	q, err := DialQMP(context.Background(), fakeQMP(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	got, err := q.Execute("query-status", nil)
	if err != nil || !strings.Contains(string(got), "running") {
		t.Fatalf("query-status = %s, %v", got, err)
	}
	if _, err := q.Execute("boom", map[string]string{"a": "b"}); err == nil || !strings.Contains(err.Error(), "no way") {
		t.Errorf("error reply err = %v", err)
	}
	if _, err := DialQMP(context.Background(), filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("dialing a missing socket must fail")
	}
}

func TestPPMToPNG(t *testing.T) {
	ppm := append([]byte("P6\n# comment\n2 2\n255\n"),
		255, 0, 0, 0, 255, 0,
		0, 0, 255, 10, 20, 30)
	out, err := PPMToPNG(bytes.NewReader(ppm))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 2 || b.Dy() != 2 {
		t.Errorf("bounds = %v", b)
	}
	if r, g, bl, _ := img.At(1, 1).RGBA(); r>>8 != 10 || g>>8 != 20 || bl>>8 != 30 {
		t.Errorf("pixel (1,1) = %d %d %d", r>>8, g>>8, bl>>8)
	}
	for name, in := range map[string]string{
		"wrong magic": "P3\n1 1\n255\n",
		"truncated":   "P6\n2 2\n255\nabc",
		"empty":       "",
		"bad maxval":  "P6\n1 1\n65535\nxxxxxx",
		"huge":        "P6\n99999 99999\n255\n",
	} {
		if _, err := PPMToPNG(strings.NewReader(in)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// scriptedServer accepts one unix connection and runs fn on it.
func scriptedServer(t *testing.T, fn func(net.Conn)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "brqs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		fn(conn)
	}()
	return sock
}

func TestQMPNegotiationFailures(t *testing.T) {
	// The server hangs up before sending a greeting.
	sock := scriptedServer(t, func(net.Conn) {})
	if _, err := DialQMP(context.Background(), sock); err == nil || !strings.Contains(err.Error(), "greeting") {
		t.Errorf("no greeting err = %v", err)
	}
	// The server greets but rejects capability negotiation.
	sock = scriptedServer(t, func(c net.Conn) {
		_, _ = c.Write([]byte(`{"QMP":{}}` + "\n"))
		buf := make([]byte, 256)
		_, _ = c.Read(buf)
		_, _ = c.Write([]byte(`{"error":{"class":"CommandNotFound","desc":"nope"}}` + "\n"))
	})
	if _, err := DialQMP(context.Background(), sock); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("capabilities err = %v", err)
	}
}

func TestQMPConnectionDropsMidCommand(t *testing.T) {
	sock := scriptedServer(t, func(c net.Conn) {
		_, _ = c.Write([]byte(`{"QMP":{}}` + "\n"))
		dec := json.NewDecoder(c)
		var req map[string]any
		_ = dec.Decode(&req) // qmp_capabilities
		_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
		_ = dec.Decode(&req) // the next command gets no answer
	})
	q, err := DialQMP(context.Background(), sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	if _, err := q.Execute("quit", nil); err == nil || !strings.Contains(err.Error(), "quit") {
		t.Errorf("dropped connection err = %v", err)
	}
	if _, err := q.Execute("again", nil); err == nil {
		t.Error("a closed session must keep failing")
	}
}

func TestPPMHeaderEdgeCases(t *testing.T) {
	// A comment between header tokens and no trailing newline after maxval's
	// single whitespace byte must still parse.
	ppm := append([]byte("P6 1 # width done\n1 255\n"), 1, 2, 3)
	if _, err := PPMToPNG(bytes.NewReader(ppm)); err != nil {
		t.Errorf("comment inside the header: %v", err)
	}
	for name, in := range map[string]string{
		"non numeric size": "P6\nx 1\n255\n",
		"comment to eof":   "P6\n# never ends",
		"magic only":       "P6",
		"zero width":       "P6\n0 1\n255\n",
	} {
		if _, err := PPMToPNG(strings.NewReader(in)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestArgsARM64Windows(t *testing.T) {
	m := Machine{
		Name: "win", Arch: ArchARM64, Accel: AccelHVF, CPUs: 4, MemoryMiB: 8192,
		Disk: "/vm/disk.qcow2", DiskFormat: "qcow2",
		UEFICode: "/fw/code.fd", UEFIVars: "/vm/vars.fd", TPMSocket: "/vm/tpm.sock",
		QMPSocket: "/vm/qmp.sock", AgentSocket: "/vm/agent.sock", PIDFile: "/vm/qemu.pid",
		Ports: []config.Port{{Host: config.Single(3389), Guest: config.Single(3389), Protocol: "tcp"}},
	}
	a := strings.Join(m.Args(), " ")
	for _, want := range []string{
		"-machine virt,accel=hvf,gic-version=3,highmem=on", "-cpu host", "-device ramfb", "-display none",
		"if=pflash,format=raw,unit=0,readonly=on,file=/fw/code.fd", "if=pflash,format=raw,unit=1,file=/vm/vars.fd",
		"-device virtio-serial-pci", "-device virtserialport,chardev=agent,name=" + AgentPortName,
		"-chardev socket,id=agent,path=/vm/agent.sock,server=on,wait=off",
		"-device virtio-blk-pci,drive=disk0,bootindex=0", "-device virtio-net-pci,netdev=net0",
		"hostfwd=tcp:127.0.0.1:3389-:3389",
		"-chardev socket,id=chrtpm,path=/vm/tpm.sock", "-tpmdev emulator,id=tpm0,chardev=chrtpm", "-device tpm-tis-device,tpmdev=tpm0",
		"-daemonize", "-pidfile /vm/qemu.pid",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("args missing %q:\n%s", want, a)
		}
	}
	if strings.Contains(a, " -serial ") || strings.Contains(a, "q35") {
		t.Errorf("arm64 args must not use the x86 serial agent or machine:\n%s", a)
	}

	m.Accel, m.TPMSocket, m.Disk = AccelTCG, "", ""
	a = strings.Join(m.Args(), " ")
	if !strings.Contains(a, "accel=tcg") || !strings.Contains(a, "-cpu max") || strings.Contains(a, "tpm") || strings.Contains(a, "disk0") {
		t.Errorf("tcg, no tpm, no disk:\n%s", a)
	}
}

func TestArgsARM64Linux(t *testing.T) {
	m := Machine{
		Name: "lx", Arch: ArchARM64, OS: OSLinux, Accel: AccelKVM, CPUs: 2, MemoryMiB: 1024,
		Kernel: "/img/Image", Initrd: "/img/initrd", Cmdline: "console=tty0 " + AgentCmdlineArg,
		Disk: "/vm/disk.qcow2", DiskFormat: "qcow2",
		QMPSocket: "/vm/qmp.sock", AgentSocket: "/vm/agent.sock", PIDFile: "/vm/qemu.pid",
		Ports: []config.Port{{Host: config.Single(8080), Guest: config.Single(80), Protocol: "tcp"}},
	}
	a := strings.Join(m.Args(), " ")
	for _, want := range []string{
		"-machine virt,accel=kvm,gic-version=3,highmem=on", "-cpu host", "-device virtio-gpu-pci",
		"-chardev socket,id=agent,path=/vm/agent.sock,server=on,wait=off",
		"-device virtio-serial-pci", "-device virtserialport,chardev=agent,name=" + AgentPortName,
		"-kernel /img/Image", "-initrd /img/initrd", "-append console=tty0 backroom.agent=virtio-serial",
		"-device virtio-blk-pci,drive=disk0,bootindex=0", "hostfwd=tcp:127.0.0.1:8080-:80",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("args missing %q:\n%s", want, a)
		}
	}
	for _, bad := range []string{"pflash", "ramfb", "tpm", " -serial ", "q35"} {
		if strings.Contains(a, bad) {
			t.Errorf("a direct kernel boot must not use %q:\n%s", bad, a)
		}
	}

	// Without a kernel the guest boots from its disk through UEFI.
	m.Kernel, m.Initrd, m.Cmdline = "", "", ""
	m.UEFICode, m.UEFIVars = "/fw/code.fd", "/vm/vars.fd"
	a = strings.Join(m.Args(), " ")
	for _, want := range []string{"unit=0,readonly=on,file=/fw/code.fd", "unit=1,file=/vm/vars.fd"} {
		if !strings.Contains(a, want) {
			t.Errorf("uefi args missing %q:\n%s", want, a)
		}
	}
	if strings.Contains(a, "-kernel") {
		t.Errorf("a disk boot has no kernel:\n%s", a)
	}
}

func TestArgsShares(t *testing.T) {
	shares := []Share{{Tag: ShareTag(0), Path: "/srv/a,b"}, {Tag: ShareTag(1), Path: "/srv/ro", ReadOnly: true}}
	for _, m := range []Machine{
		{Name: "x", Accel: AccelTCG, CPUs: 1, MemoryMiB: 256, Shares: shares},
		{Name: "x", Arch: ArchARM64, OS: OSLinux, Accel: AccelTCG, CPUs: 1, MemoryMiB: 256, Shares: shares},
	} {
		a := strings.Join(m.Args(), " ")
		for _, want := range []string{
			"-fsdev local,id=fs0,path=/srv/a,,b,security_model=none,multidevs=remap -device virtio-9p-pci,fsdev=fs0,mount_tag=backroom0",
			"-fsdev local,id=fs1,path=/srv/ro,security_model=none,multidevs=remap,readonly=on -device virtio-9p-pci,fsdev=fs1,mount_tag=backroom1",
		} {
			if !strings.Contains(a, want) {
				t.Errorf("%s args missing %q:\n%s", m.Arch, want, a)
			}
		}
	}
	if strings.Contains(strings.Join(Machine{Name: "x", Accel: AccelTCG}.Args(), " "), "fsdev") {
		t.Error("no shares, no fsdev")
	}
}

func TestBinaryFor(t *testing.T) {
	if BinaryFor(ArchARM64) != "qemu-system-aarch64" || BinaryFor(ArchAMD64) != Binary || BinaryFor("") != Binary {
		t.Error("BinaryFor mapping is wrong")
	}
}

// qemuInstall lays out a QEMU install that ships the given firmware files and
// returns its root and its qemu-system-aarch64.
func qemuInstall(t *testing.T, firmware ...string) (root, qbin string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir()) // FindUEFI answers with resolved paths
	if err != nil {
		t.Fatal(err)
	}
	share := filepath.Join(root, "share", "qemu")
	qbin = filepath.Join(root, "bin", "qemu-system-aarch64")
	for _, d := range []string{share, filepath.Dir(qbin)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range firmware {
		if err := os.WriteFile(filepath.Join(share, f), []byte("fw"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(qbin, nil, 0o700); err != nil { //nolint:gosec // test stand-in
		t.Fatal(err)
	}
	return root, qbin
}

func TestFindUEFINamesOfEachQEMU(t *testing.T) {
	t.Setenv(EnvUEFICode, "")
	t.Setenv(EnvUEFIVars, "")
	for version, varsName := range map[string]string{
		"11.2":        "edk2-aarch64-vars.fd",
		"before 11.2": "edk2-arm-vars.fd",
	} {
		t.Run(version, func(t *testing.T) {
			root, qbin := qemuInstall(t, "edk2-aarch64-code.fd", varsName)
			share := filepath.Join(root, "share", "qemu")
			code, vars, err := FindUEFI(qbin)
			if err != nil || code != filepath.Join(share, "edk2-aarch64-code.fd") || vars != filepath.Join(share, varsName) {
				t.Fatalf("FindUEFI = %q %q %v, want both files from %s", code, vars, err, share)
			}
		})
	}
}

func TestFindUEFIOverrides(t *testing.T) {
	root, qbin := qemuInstall(t, "edk2-aarch64-code.fd", "edk2-aarch64-vars.fd")
	t.Setenv(EnvUEFICode, "")
	t.Setenv(EnvUEFIVars, "")

	custom := filepath.Join(root, "custom.fd")
	if err := os.WriteFile(custom, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvUEFICode, custom)
	if code, _, err := FindUEFI(qbin); err != nil || code != custom {
		t.Errorf("env override: %q %v", code, err)
	}
	t.Setenv(EnvUEFICode, filepath.Join(root, "missing.fd"))
	if _, _, err := FindUEFI(qbin); err == nil || !strings.Contains(err.Error(), "firmware not found") {
		t.Errorf("a bad override must fail, got %v", err)
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(src, []byte("vars"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "vars" {
		t.Errorf("copy = %q", got)
	}
	if err := CopyFile(filepath.Join(dir, "missing"), dst); err == nil {
		t.Error("copying a missing file must fail")
	}
}

func TestArgsPortRangeExpandsToOneForwardPerPort(t *testing.T) {
	m := Machine{
		Name: "r", Accel: AccelTCG, CPUs: 1, MemoryMiB: 256, Disk: "/d", DiskFormat: "raw",
		Ports: []config.Port{{Host: config.PortRange{Start: 8000, End: 8002}, Guest: config.PortRange{Start: 9000, End: 9002}, Protocol: "tcp"}},
	}
	a := strings.Join(m.Args(), " ")
	want := "hostfwd=tcp:127.0.0.1:8000-:9000,hostfwd=tcp:127.0.0.1:8001-:9001,hostfwd=tcp:127.0.0.1:8002-:9002"
	if !strings.Contains(a, want) {
		t.Errorf("args missing %q:\n%s", want, a)
	}
}

func TestArgsNoNetwork(t *testing.T) {
	for name, m := range map[string]Machine{
		"amd64":         {Name: "d", Accel: AccelKVM, CPUs: 1, MemoryMiB: 256},
		"arm64 windows": {Name: "d", Arch: ArchARM64, Accel: AccelHVF, CPUs: 1, MemoryMiB: 256},
		"arm64 linux":   {Name: "d", Arch: ArchARM64, OS: OSLinux, Accel: AccelHVF, CPUs: 1, MemoryMiB: 256},
	} {
		if a := strings.Join(m.Args(), " "); !strings.Contains(a, "-netdev user,id=net0") || !strings.Contains(a, "virtio-net-pci") {
			t.Errorf("%s: default must have a NAT NIC:\n%s", name, a)
		}
		m.NoNetwork = true
		a := strings.Join(m.Args(), " ")
		if strings.Contains(a, "-netdev") || strings.Contains(a, "net") && strings.Contains(a, "virtio-net") {
			t.Errorf("%s: network none must have no NIC:\n%s", name, a)
		}
		if !strings.Contains(a, "-daemonize") {
			t.Errorf("%s: other args lost:\n%s", name, a)
		}
	}
}

func TestArgsDisplaySize(t *testing.T) {
	amd := Machine{Name: "a", Accel: AccelKVM, CPUs: 1, MemoryMiB: 256, QMPSocket: "/q", AgentSocket: "/a", PIDFile: "/p"}
	if a := strings.Join(amd.Args(), " "); !strings.Contains(a, "-vga std") || strings.Contains(a, "xres") {
		t.Errorf("default amd64 display must stay the std VGA card:\n%s", a)
	}
	amd.Width, amd.Height = 1024, 600
	a := strings.Join(amd.Args(), " ")
	if !strings.Contains(a, "-device virtio-vga,edid=on,xres=1024,yres=600") || strings.Contains(a, " -vga ") {
		t.Errorf("sized amd64 display:\n%s", a)
	}

	arm := Machine{Name: "l", Arch: ArchARM64, OS: OSLinux, Accel: AccelHVF, CPUs: 1, MemoryMiB: 256, QMPSocket: "/q", AgentSocket: "/a", PIDFile: "/p"}
	if a = strings.Join(arm.Args(), " "); !strings.Contains(a, "-device virtio-gpu-pci ") || strings.Contains(a, "xres") {
		t.Errorf("default arm64 display:\n%s", a)
	}
	arm.Width, arm.Height = 1024, 600
	if a = strings.Join(arm.Args(), " "); !strings.Contains(a, "-device virtio-gpu-pci,edid=on,xres=1024,yres=600") {
		t.Errorf("sized arm64 display:\n%s", a)
	}
	// One dimension alone is not a size.
	arm.Height = 0
	if a = strings.Join(arm.Args(), " "); strings.Contains(a, "xres") {
		t.Errorf("half a size must be ignored:\n%s", a)
	}
}

func windowsAMD64Machine() Machine {
	return Machine{
		Name: "win", Accel: AccelKVM, Arch: ArchAMD64, OS: OSWindows, CPUs: 4, MemoryMiB: 8192,
		Disk: "/vm/disk.qcow2", DiskFormat: "qcow2",
		UEFICode: "/fw/OVMF_CODE.fd", UEFIVars: "/vm/vars.fd", TPMSocket: "/vm/tpm.sock",
		QMPSocket: "/vm/qmp.sock", AgentSocket: "/vm/agent.sock", PIDFile: "/vm/qemu.pid",
	}
}

func TestArgsWindowsAMD64(t *testing.T) {
	joined := " " + strings.Join(windowsAMD64Machine().Args(), " ") + " "
	for _, want := range []string{
		"-machine q35,accel=kvm",
		"-cpu host,hv-relaxed,hv-vapic,hv-spinlocks=0x1fff",
		// Windows reads the RTC as the local time of its own time zone, UTC in
		// backroom's images; a host-local RTC put a guest 5 hours behind on a
		// host 5 hours behind UTC (decision 0073).
		"-rtc base=utc",
		// OVMF as two pflash units: code read-only, the VM's own variable store writable.
		"-drive if=pflash,format=raw,unit=0,readonly=on,file=/fw/OVMF_CODE.fd",
		"-drive if=pflash,format=raw,unit=1,file=/vm/vars.fd",
		// The agent is COM1 to Windows: the first ISA serial port.
		"-chardev socket,id=agent,path=/vm/agent.sock,server=on,wait=off -serial chardev:agent",
		"-device ide-hd,drive=disk0,bus=ide.0,bootindex=0",
		"-device e1000e,netdev=net0,romfile=",
		"-tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0",
		"-chardev socket,id=chrtpm,path=/vm/tpm.sock",
		"-vga std",
	} {
		if !strings.Contains(joined, " "+want+" ") && !strings.Contains(joined, want) {
			t.Errorf("args missing %q:\n%s", want, joined)
		}
	}
	for _, bad := range []string{"virtio-blk-pci", "virtio-net-pci", "virtserialport", "tpm-tis-device", "-kernel"} {
		if strings.Contains(joined, bad) {
			t.Errorf("args must not contain %q:\n%s", bad, joined)
		}
	}
}

func TestArgsWindowsAMD64WithoutTPMUnderTCG(t *testing.T) {
	m := windowsAMD64Machine()
	m.TPMSocket, m.Accel = "", AccelTCG
	joined := strings.Join(m.Args(), " ")
	for _, want := range []string{"ide-hd,drive=disk0,bus=ide.0,bootindex=0", "e1000e,netdev=net0,romfile=", "-cpu max", "accel=tcg"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q:\n%s", want, joined)
		}
	}
	for _, bad := range []string{"virtio-blk", "virtio-net", "tpm"} {
		if strings.Contains(joined, bad) {
			t.Errorf("args must not contain %q:\n%s", bad, joined)
		}
	}
}

func TestArgsAMD64LinuxIsUnchangedByWindowsSupport(t *testing.T) {
	m := windowsAMD64Machine()
	m.OS = OSLinux
	m.UEFICode, m.UEFIVars, m.TPMSocket = "", "", ""
	joined := strings.Join(m.Args(), " ")
	for _, want := range []string{"virtio-blk-pci,drive=disk0", "virtio-net-pci,netdev=net0,romfile="} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q:\n%s", want, joined)
		}
	}
	for _, bad := range []string{"pflash", "e1000e", "localtime"} {
		if strings.Contains(joined, bad) {
			t.Errorf("Linux amd64 args must not contain %q:\n%s", bad, joined)
		}
	}
}

// firmwareDir is a folder that holds the given firmware files.
func firmwareDir(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFindOVMFFilesOfEachQEMU(t *testing.T) {
	for version, tc := range map[string]struct {
		files []string
		vars  string // empty: the embedded template
	}{
		"before 11.2":           {[]string{"edk2-x86_64-code.fd", "edk2-i386-vars.fd"}, "edk2-i386-vars.fd"},
		"11.2":                  {[]string{"edk2-x86_64-code.fd"}, ""},
		"with the fix for 11.2": {[]string{"edk2-x86_64-code.fd", "edk2-x86_64-vars.fd"}, "edk2-x86_64-vars.fd"},
		"Debian's ovmf package": {[]string{"OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd"}, "OVMF_VARS_4M.fd"},
		"Fedora's layout":       {[]string{"OVMF_CODE.4m.fd", "OVMF_VARS.4m.fd"}, "OVMF_VARS.4m.fd"},
	} {
		t.Run(version, func(t *testing.T) {
			dir := firmwareDir(t, tc.files...)
			wantVars := ""
			if tc.vars != "" {
				wantVars = filepath.Join(dir, tc.vars)
			}
			code, vars, err := findOVMF([]string{t.TempDir(), dir})
			if err != nil || code != filepath.Join(dir, tc.files[0]) || vars != wantVars {
				t.Fatalf("findOVMF = %q %q %v, want %s with vars %q", code, vars, err, tc.files[0], wantVars)
			}
		})
	}
}

// An upgrade to QEMU 11.2 takes the template away from QEMU's own code image. A
// host that also has a distribution's OVMF then uses that pair, not the template
// this package embeds.
func TestFindOVMFTakesAnInstalledPairBeforeTheEmbeddedTemplate(t *testing.T) {
	qemu112 := firmwareDir(t, "edk2-x86_64-code.fd")
	distro := firmwareDir(t, "OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd")
	code, vars, err := findOVMF([]string{qemu112, distro})
	if err != nil || code != filepath.Join(distro, "OVMF_CODE_4M.fd") || vars != filepath.Join(distro, "OVMF_VARS_4M.fd") {
		t.Fatalf("findOVMF = %q %q %v, want the pair in %s", code, vars, err, distro)
	}
}

// The embedded template fits QEMU's own code image only: another build's code
// image can have a variable store of another size.
func TestFindOVMFNeedsTheTemplateOfAnyOtherBuild(t *testing.T) {
	if _, _, err := findOVMF([]string{firmwareDir(t, "OVMF_CODE.fd")}); err == nil || !strings.Contains(err.Error(), "OVMF") {
		t.Fatalf("OVMF_CODE.fd without its template: err = %v", err)
	}
}

func TestFindOVMFInQEMUsOwnShareFolder(t *testing.T) {
	t.Setenv(EnvOVMFCode, "")
	t.Setenv(EnvOVMFVars, "")
	for layout, dirs := range map[string]struct{ bin, share string }{
		"Homebrew and Linux":       {"bin", "share/qemu"},
		"QEMU's Windows installer": {".", "share"},
	} {
		t.Run(layout, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir()) // FindOVMF answers with resolved paths
			if err != nil {
				t.Fatal(err)
			}
			bin, share := filepath.Join(root, dirs.bin), filepath.Join(root, filepath.FromSlash(dirs.share))
			for _, d := range []string{bin, share} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			qemuBin := filepath.Join(bin, "qemu-system-x86_64")
			want := [2]string{filepath.Join(share, "edk2-x86_64-code.fd"), filepath.Join(share, "edk2-i386-vars.fd")}
			for _, f := range []string{qemuBin, want[0], want[1]} {
				if err := os.WriteFile(f, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, vars, err := FindOVMF(qemuBin)
			if err != nil || code != want[0] || vars != want[1] {
				t.Fatalf("FindOVMF = %q %q %v, want %q", code, vars, err, want)
			}
		})
	}
}

// Without QEMU, doctor looks for the firmware with an empty program name. That name
// resolves to the working directory, whose files must never count as firmware.
func TestFindOVMFIgnoresTheWorkingDirectoryWithoutQEMU(t *testing.T) {
	root := t.TempDir()
	for _, share := range []string{"share/qemu", "bin/share"} {
		dir := filepath.Join(root, filepath.FromSlash(share))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "edk2-x86_64-code.fd"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(filepath.Join(root, "bin"))
	for name, qemuBin := range map[string]string{"no program": "", "a program that is gone": "qemu-system-x86_64"} {
		t.Run(name, func(t *testing.T) {
			if code, vars, err := findOVMF(qemuShareDirs(qemuBin)); err == nil {
				t.Fatalf("findOVMF = %q %q, want no firmware", code, vars)
			}
		})
	}
}

// QEMU's x86-64 code image maps a variable store of exactly this content and
// size; a changed byte or a line ending conversion breaks every new VM on 11.2.
func TestWriteVarsEmbeddedTemplateIsQEMUs(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "vars.fd")
	if err := WriteVars("", dst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	const upstream = "5d2ac383371b408398accee7ec27c8c09ea5b74a0de0ceea6513388b15be5d1e"
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != upstream {
		t.Errorf("sha256 = %s (%d bytes), want %s", got, len(data), upstream)
	}
}

func TestWriteVarsCopiesAnInstalledTemplate(t *testing.T) {
	src := filepath.Join(firmwareDir(t, "OVMF_VARS_4M.fd"), "OVMF_VARS_4M.fd")
	dst := filepath.Join(t.TempDir(), "vars.fd")
	if err := WriteVars(src, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "OVMF_VARS_4M.fd" {
		t.Errorf("vars = %q, want the installed template's content", got)
	}
}

func TestFindOVMFOverrides(t *testing.T) {
	root, bin := qemuInstall(t, "edk2-x86_64-code.fd", "edk2-i386-vars.fd")
	c, v := filepath.Join(root, "c.fd"), filepath.Join(root, "v.fd")
	for _, p := range []string{c, v} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(EnvOVMFCode, c)
	t.Setenv(EnvOVMFVars, v)
	if gc, gv, err := FindOVMF(bin); err != nil || gc != c || gv != v {
		t.Errorf("env override = %q %q %v", gc, gv, err)
	}
	t.Setenv(EnvOVMFVars, filepath.Join(root, "missing.fd"))
	if _, _, err := FindOVMF(bin); err == nil || !strings.Contains(err.Error(), EnvOVMFVars) {
		t.Errorf("half an override must fail naming the variables, got %v", err)
	}
}

// A direct-boot amd64 Linux guest whose image asks for it gets its agent on a
// virtio-serial port and no UART (BACK-176: the UART's 8250 handler hung a
// loaded single-CPU guest in a copy).
func TestArgsAMD64LinuxAgentOnVirtioSerial(t *testing.T) {
	m := Machine{
		Name: "lx", Arch: ArchAMD64, OS: OSLinux, Accel: AccelKVM, CPUs: 1, MemoryMiB: 512,
		Kernel: "/img/vmlinuz", Initrd: "/img/initrd.img", Cmdline: "console=tty0 " + AgentCmdlineArg,
		QMPSocket: "/vm/qmp.sock", AgentSocket: "/vm/agent.sock", PIDFile: "/vm/qemu.pid",
		AgentVirtio: true,
	}
	a := strings.Join(m.Args(), " ")
	for _, want := range []string{
		"-machine q35,accel=kvm", "-chardev socket,id=agent,path=/vm/agent.sock,server=on,wait=off",
		"-device virtio-serial-pci", "-device virtserialport,chardev=agent,name=" + AgentPortName,
		"-append console=tty0 backroom.agent=virtio-serial",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("args missing %q:\n%s", want, a)
		}
	}
	if strings.Contains(a, " -serial ") {
		t.Errorf("the agent is on virtio-serial, so no UART carries it:\n%s", a)
	}
	m.AgentVirtio = false
	if a = strings.Join(m.Args(), " "); !strings.Contains(a, "-serial chardev:agent") || strings.Contains(a, "virtserialport") {
		t.Errorf("an image that did not ask keeps the UART:\n%s", a)
	}
}
