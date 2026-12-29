package remote

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func windowsSpec(t *testing.T, name string) CreateSpec {
	s := testSpec(t, name)
	s.GuestOS, s.Arch = OSWindows, ArchAMD64
	return s
}

// localtime=0 puts the guest's hardware clock on UTC (decision 0088).
func TestProxmoxWindowsCreateParams(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	if err := c.Create(context.Background(), windowsSpec(t, "win")); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"ostype": "win11", "localtime": "0", "machine": "q35", "bios": "ovmf", "cpu": "x86-64-v2-AES",
		"efidisk0":  "local-lvm:1,efitype=4m,pre-enrolled-keys=1",
		"tpmstate0": "local-lvm:1,version=v2.0",
		"sata0":     "local-lvm:0,import-from=local:import/backroom-abababababababab.ova/backroom-abababababababab.qcow2",
		"boot":      "order=sata0", "serial0": "socket", "net0": "e1000e,bridge=vmbr0",
	} {
		if f.forms[k] != want {
			t.Errorf("form %s = %q, want %q", k, f.forms[k], want)
		}
	}
	if _, ok := f.forms["scsi0"]; ok {
		t.Error("a SATA Windows guest has no scsi0 disk")
	}
	if _, ok := f.forms["scsihw"]; ok {
		t.Error("scsihw set for a SATA guest")
	}
	// The SATA disk is the one that grows.
	if got := f.byName("win").cfg["sata0"]; !strings.HasSuffix(got, "size=8589934592") {
		t.Errorf("sata0 = %q", got)
	}
}

func TestProxmoxWindowsDriverSettings(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, map[string]string{SetWindowsDisk: DiskSCSI, SetWindowsNIC: NICVirtio, SetBIOS: "seabios"})
	if err := c.Create(context.Background(), windowsSpec(t, "w1")); err != nil {
		t.Fatal(err)
	}
	if f.forms["scsi0"] == "" || f.forms["scsihw"] != "virtio-scsi-single" || f.forms["boot"] != "order=scsi0" || f.forms["net0"] != "virtio,bridge=vmbr0" {
		t.Errorf("scsi/virtio form = %v", f.forms)
	}
	if f.forms["bios"] != "ovmf" {
		t.Errorf("windows ignores the seabios setting, bios = %q", f.forms["bios"])
	}
	c = newTestHost(t, f, map[string]string{SetWindowsDisk: DiskVirtio})
	if err := c.Create(context.Background(), windowsSpec(t, "w2")); err != nil {
		t.Fatal(err)
	}
	if f.forms["virtio0"] == "" || f.forms["boot"] != "order=virtio0" {
		t.Errorf("virtio form = %v", f.forms)
	}
	if got := f.byName("w2").cfg["virtio0"]; !strings.HasSuffix(got, "size=8589934592") {
		t.Errorf("virtio0 = %q", got)
	}
}

func TestProxmoxLinuxKeepsScsi(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, map[string]string{SetWindowsDisk: DiskSATA})
	s := testSpec(t, "lin")
	s.GuestOS, s.Arch = OSLinux, ArchAMD64
	if err := c.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if f.forms["scsi0"] == "" || f.forms["ostype"] != "l26" || f.forms["tpmstate0"] != "" || f.forms["machine"] != "" || f.forms["localtime"] != "" {
		t.Errorf("a Linux guest changed: %v", f.forms)
	}
}

func TestProxmoxRefusesArm64(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	s := testSpec(t, "arm")
	s.Arch = ArchARM64
	err := c.Create(context.Background(), s)
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "libvirt") {
		t.Fatalf("got %v", err)
	}
	if f.uploads != 0 {
		t.Error("uploaded a disk it could not run")
	}
	if err := c.CheckGuest(context.Background(), OSLinux, ArchARM64); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("CheckGuest arm64: %v", err)
	}
}

func TestProxmoxCheckGuest(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	if err := c.CheckGuest(ctx, OSLinux, ArchAMD64); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckGuest(ctx, OSWindows, ArchAMD64); err != nil {
		t.Fatal(err)
	}
	f.machines = []map[string]string{{"id": "i440fx"}}
	if err := c.CheckGuest(ctx, OSWindows, ArchAMD64); err == nil || !strings.Contains(err.Error(), "q35") {
		t.Fatalf("no q35: %v", err)
	}
	f.machines = []map[string]string{{"id": "pc-q35-9.0"}}
	if err := c.CheckGuest(ctx, OSWindows, ArchAMD64); err != nil {
		t.Fatalf("versioned q35: %v", err)
	}
}

func TestProfileWindowsSettingsValidated(t *testing.T) {
	src := Source{Getenv: func(k string) string {
		return map[string]string{
			"BACKROOM_PROXMOX_URL": "https://pve:8006", "BACKROOM_PROXMOX_TOKEN_ID": "u@pve!t", "BACKROOM_PROXMOX_TOKEN_SECRET": "s",
			"BACKROOM_PROXMOX_NODE": "n", "BACKROOM_PROXMOX_STORAGE": "st", "BACKROOM_PROXMOX_WINDOWS_DISK": "ide",
			"BACKROOM_LIBVIRT_URI": "qemu:///system", "BACKROOM_LIBVIRT_WINDOWS_DISK": "scsi", "BACKROOM_LIBVIRT_WINDOWS_NIC": "rtl8139",
		}[k]
	}}
	if _, err := LoadProfile(src, KindProxmox); err == nil || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_WINDOWS_DISK") {
		t.Errorf("proxmox disk: %v", err)
	}
	if _, err := LoadProfile(src, KindLibvirt); err == nil || !strings.Contains(err.Error(), "BACKROOM_LIBVIRT_WINDOWS_DISK") {
		t.Errorf("libvirt disk: %v", err)
	}
	src2 := Source{Getenv: func(k string) string {
		return map[string]string{"BACKROOM_LIBVIRT_URI": "qemu:///system", "BACKROOM_LIBVIRT_WINDOWS_NIC": "rtl8139"}[k]
	}}
	if _, err := LoadProfile(src2, KindLibvirt); err == nil || !strings.Contains(err.Error(), "BACKROOM_LIBVIRT_WINDOWS_NIC") {
		t.Errorf("libvirt nic: %v", err)
	}
	src3 := Source{Getenv: func(k string) string {
		return map[string]string{"BACKROOM_LIBVIRT_URI": "qemu:///system", "BACKROOM_LIBVIRT_WINDOWS_NIC": "virtio", "BACKROOM_LIBVIRT_WINDOWS_DISK": "virtio"}[k]
	}}
	if _, err := LoadProfile(src3, KindLibvirt); err != nil {
		t.Errorf("valid settings: %v", err)
	}
}

func TestLibvirtWindowsXML(t *testing.T) {
	spec := windowsSpec(t, "w")
	x := libvirtDomainXML(libvirtDomainCfg{DomainType: "kvm", Name: "w", Spec: spec, DiskPath: "/p/w.qcow2", Network: "default", Tags: "t"})
	for _, want := range []string{
		"<os firmware='efi'><type arch='x86_64' machine='q35'>hvm</type>",
		"<feature enabled='no' name='secure-boot'/>",
		"<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm>",
		"<target dev='sda' bus='sata'/>", "<model type='e1000e'/>",
		"<hyperv mode='custom'>", "<serial type='pty'><target port='0'/></serial>",
		// A UTC clock, as the image's time zone is: a local one put the guest
		// off by the host's UTC offset (decision 0073).
		"<clock offset='utc'/>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("windows xml lacks %q:\n%s", want, x)
		}
	}
	if strings.Contains(x, "<channel") {
		t.Error("a windows amd64 guest uses COM1, not a channel")
	}
	v := libvirtDomainXML(libvirtDomainCfg{DomainType: "qemu", Name: "w", Spec: spec, DiskPath: "/p", Network: LibvirtUserNetwork, Tags: "t", WindowsDisk: DiskVirtio, WindowsNIC: NICVirtio})
	for _, want := range []string{"<target dev='vda' bus='virtio'/>", "<interface type='user'><model type='virtio'/></interface>"} {
		if !strings.Contains(v, want) {
			t.Errorf("virtio xml lacks %q", want)
		}
	}
	if strings.Contains(v, "<hyperv") || strings.Contains(v, "host-passthrough") {
		t.Error("software emulation must not ask for hyperv enlightenments or host passthrough")
	}
}

func TestLibvirtArm64XML(t *testing.T) {
	spec := libvirtSpec(t, "a")
	spec.Arch = ArchARM64
	x := libvirtDomainXML(libvirtDomainCfg{DomainType: "qemu", Name: "a", Spec: spec, DiskPath: "/p", Network: "default", Tags: "t"})
	for _, want := range []string{
		"<os firmware='efi'><type arch='aarch64' machine='virt'>hvm</type>",
		"<cpu mode='custom' match='exact'><model>max</model></cpu>",
		"<model name='pl011'/>",
		"<gic version='3'/>",
		"<input type='tablet' bus='virtio'/>", "<video><model type='virtio'/></video>", "<target dev='vda' bus='virtio'/>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("arm64 xml lacks %q:\n%s", want, x)
		}
	}
	if strings.Contains(x, "<tpm") || strings.Contains(x, "<apic/>") || strings.Contains(x, "<channel") {
		t.Error("arm64 linux has no tpm and no apic")
	}
	if k := libvirtDomainXML(libvirtDomainCfg{DomainType: "kvm", Name: "a", Spec: spec, DiskPath: "/p", Network: "d", Tags: "t"}); !strings.Contains(k, "host-passthrough") {
		t.Error("kvm arm64 should pass the host cpu through")
	}
}

func TestLibvirtCreateWindowsAndArm64(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	w := libvirtSpec(t, "win")
	w.GuestOS, w.Arch = OSWindows, ArchAMD64
	if err := l.Create(ctx, w); err != nil {
		t.Fatal(err)
	}
	if x := f.domains["backroom-win"].xml; !strings.Contains(x, "<domain type='kvm'>") || !strings.Contains(x, "<tpm ") {
		t.Errorf("windows xml: %s", x)
	}
	// An arm64 guest on an amd64 host runs under software emulation.
	a := libvirtSpec(t, "arm")
	a.Arch = ArchARM64
	if err := l.Create(ctx, a); err != nil {
		t.Fatal(err)
	}
	if x := f.domains["backroom-arm"].xml; !strings.Contains(x, "<domain type='qemu'>") || !strings.Contains(x, "aarch64") {
		t.Errorf("arm64 xml: %s", x)
	}
	// On an arm64 host the configured domain type applies.
	f.hostArch = "aarch64"
	a2 := libvirtSpec(t, "arm2")
	a2.Arch = ArchARM64
	if err := l.Create(ctx, a2); err != nil {
		t.Fatal(err)
	}
	if x := f.domains["backroom-arm2"].xml; !strings.Contains(x, "<domain type='kvm'>") {
		t.Errorf("native arm64: %s", x)
	}
}

func TestLibvirtDeleteRemovesTPMState(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	w := libvirtSpec(t, "win")
	w.GuestOS, w.Arch = OSWindows, ArchAMD64
	if err := l.Create(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := l.Create(ctx, libvirtSpec(t, "lin")); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := l.Delete(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete(ctx, "lin"); err != nil {
		t.Fatal(err)
	}
	var undefines []string
	for _, c := range f.calls {
		if c[2] == "undefine" {
			undefines = append(undefines, strings.Join(c[3:], " "))
		}
	}
	if len(undefines) != 2 || !strings.Contains(undefines[0], "--tpm") || strings.Contains(undefines[1], "--tpm") {
		t.Errorf("undefine calls = %v", undefines)
	}
}

func TestLibvirtDeleteRetriesWithoutTPMFlagOnOldVirsh(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	f.noTPMFlag = true
	w := libvirtSpec(t, "win")
	w.GuestOS, w.Arch = OSWindows, ArchAMD64
	if err := l.Create(ctx, w); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := l.Delete(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.domains["backroom-win"]; ok {
		t.Error("domain still defined")
	}
	var undefines []string
	for _, c := range f.calls {
		if c[2] == "undefine" {
			undefines = append(undefines, strings.Join(c[3:], " "))
		}
	}
	if len(undefines) != 2 || !strings.Contains(undefines[0], "--tpm") || strings.Contains(undefines[1], "--tpm") {
		t.Errorf("undefine calls = %v", undefines)
	}
}

func TestLibvirtCheckGuest(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	if err := l.CheckGuest(ctx, OSWindows, ArchAMD64); err != nil {
		t.Fatal(err)
	}
	if err := l.CheckGuest(ctx, OSLinux, ArchARM64); err != nil {
		t.Fatal(err)
	}
	if err := l.CheckGuest(ctx, OSLinux, ArchAMD64); err != nil {
		t.Fatal(err)
	}
	f.domcaps = `<domainCapabilities><os supported='yes'><loader supported='no'/></os><devices><tpm supported='yes'><enum name='backendModel'><value>emulator</value></enum></tpm></devices></domainCapabilities>`
	if err := l.CheckGuest(ctx, OSWindows, ArchAMD64); err == nil || !strings.Contains(err.Error(), "UEFI") {
		t.Errorf("no loader: %v", err)
	}
	if err := l.CheckGuest(ctx, OSLinux, ArchAMD64); err != nil {
		t.Errorf("a bios linux guest needs no loader: %v", err)
	}
	f.domcaps = `<domainCapabilities><os supported='yes'><loader supported='yes'/></os><devices><tpm supported='no'/></devices></domainCapabilities>`
	if err := l.CheckGuest(ctx, OSWindows, ArchAMD64); err == nil || !strings.Contains(err.Error(), "swtpm") {
		t.Errorf("no tpm: %v", err)
	}
	f.domcaps = "<domainCapabilities>"
	if err := l.CheckGuest(ctx, OSWindows, ArchAMD64); err == nil {
		t.Error("garbage domcapabilities accepted")
	}
	f.failOn["domcapabilities"] = errors.New("error: unsupported configuration: unknown architecture aarch64")
	if err := l.CheckGuest(ctx, OSLinux, ArchARM64); err == nil || !strings.Contains(err.Error(), "aarch64") {
		t.Errorf("no aarch64 emulator: %v", err)
	}
	delete(f.failOn, "domcapabilities")
	f.failOn["capabilities"] = errors.New("boom")
	if err := l.CheckGuest(ctx, OSLinux, ArchAMD64); err == nil {
		t.Error("capabilities failure hidden")
	}
	delete(f.failOn, "capabilities")
	f.hostArch = "i686"
	if got, _ := l.domainTypeFor(ctx, CreateSpec{Arch: ArchAMD64}); got != "kvm" {
		t.Errorf("i686 host runs amd64 guests natively, got %q", got)
	}
}
