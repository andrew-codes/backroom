package qemu

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/config"
)

// Accelerator names.
const (
	AccelKVM = "kvm"
	AccelHVF = "hvf"
	AccelTCG = "tcg"
)

// Guest architectures.
const (
	ArchAMD64 = "amd64"
	ArchARM64 = "arm64"
)

// AgentPortName is the virtio-serial port name the Windows guest agent opens.
const AgentPortName = agent.PortName

// Machine is everything needed to build a headless x86-64 guest command line.
type Machine struct {
	Name  string
	Accel string // AccelKVM, AccelHVF or AccelTCG
	// Arch is ArchAMD64 (the default) or ArchARM64. An arm64 guest is a
	// Windows guest: machine "virt" with UEFI firmware, a ramfb display, a
	// virtio-serial agent port and virtio disk and network.
	Arch      string
	CPUs      int
	MemoryMiB uint64

	// Direct kernel boot. When Kernel is empty the disk must boot itself.
	Kernel, Initrd, Cmdline string

	Disk, DiskFormat string

	// UEFICode and UEFIVars are the pflash firmware images of an arm64 guest.
	UEFICode, UEFIVars string
	// TPMSocket is the control socket of a software TPM (swtpm). Empty means
	// no TPM device.
	TPMSocket string

	QMPSocket   string
	AgentSocket string
	PIDFile     string
	Ports       []config.Port
}

// Binary is the QEMU system emulator for amd64 guests.
const Binary = "qemu-system-x86_64"

// BinaryARM64 is the QEMU system emulator for arm64 guests.
const BinaryARM64 = "qemu-system-aarch64"

// BinaryFor returns the system emulator binary name for a guest architecture.
func BinaryFor(arch string) string {
	if arch == ArchARM64 {
		return BinaryARM64
	}
	return Binary
}

// Args returns the command line, without the binary name. The guest runs
// detached (-daemonize) with no display window: a virtual VGA card exists so
// screendump works, but nothing is shown on the host.
func (m Machine) Args() []string {
	if m.Arch == ArchARM64 {
		return m.argsARM64()
	}
	cpu := "max"
	if m.Accel == AccelKVM {
		cpu = "host"
	}
	args := []string{
		"-name", m.Name,
		"-nodefaults", "-no-user-config", "-no-reboot",
		"-machine", "q35,accel=" + m.Accel,
		"-cpu", cpu,
		"-smp", strconv.Itoa(m.CPUs),
		"-m", strconv.FormatUint(m.MemoryMiB, 10),
		"-display", "none",
		"-vga", "std",
		"-chardev", "socket,id=qmp,path=" + escape(m.QMPSocket) + ",server=on,wait=off",
		"-mon", "chardev=qmp,mode=control",
		"-chardev", "socket,id=agent,path=" + escape(m.AgentSocket) + ",server=on,wait=off",
		"-serial", "chardev:agent",
		"-netdev", "user,id=net0" + m.hostFwds(),
		"-device", "virtio-net-pci,netdev=net0,romfile=",
		"-daemonize",
		"-pidfile", m.PIDFile,
	}
	if m.Disk != "" {
		args = append(args,
			"-drive", fmt.Sprintf("if=none,id=disk0,file=%s,format=%s", escape(m.Disk), m.DiskFormat),
			"-device", "virtio-blk-pci,drive=disk0",
		)
	}
	if m.Kernel != "" {
		args = append(args, "-kernel", m.Kernel)
		if m.Initrd != "" {
			args = append(args, "-initrd", m.Initrd)
		}
		if m.Cmdline != "" {
			args = append(args, "-append", m.Cmdline)
		}
	}
	return args
}

// argsARM64 builds the command line of a Windows on ARM guest: UEFI via two
// pflash units, ramfb for a driverless framebuffer (screendump works), the
// agent on a virtio-serial port, virtio disk and network (the image carries
// the virtio-win drivers) and an optional swtpm-backed TPM 2.0.
func (m Machine) argsARM64() []string {
	cpu := "max"
	if m.Accel == AccelHVF || m.Accel == AccelKVM {
		cpu = "host"
	}
	args := []string{
		"-name", m.Name,
		"-nodefaults", "-no-user-config", "-no-reboot",
		"-machine", "virt,accel=" + m.Accel + ",gic-version=3,highmem=on",
		"-cpu", cpu,
		"-smp", strconv.Itoa(m.CPUs),
		"-m", strconv.FormatUint(m.MemoryMiB, 10),
		"-display", "none",
		"-device", "ramfb",
		"-drive", "if=pflash,format=raw,unit=0,readonly=on,file=" + escape(m.UEFICode),
		"-drive", "if=pflash,format=raw,unit=1,file=" + escape(m.UEFIVars),
		"-chardev", "socket,id=qmp,path=" + escape(m.QMPSocket) + ",server=on,wait=off",
		"-mon", "chardev=qmp,mode=control",
		"-device", "virtio-serial-pci",
		"-chardev", "socket,id=agent,path=" + escape(m.AgentSocket) + ",server=on,wait=off",
		"-device", "virtserialport,chardev=agent,name=" + AgentPortName,
		"-netdev", "user,id=net0" + m.hostFwds(),
		"-device", "virtio-net-pci,netdev=net0,romfile=",
		"-daemonize",
		"-pidfile", m.PIDFile,
	}
	if m.Disk != "" {
		args = append(args,
			"-drive", fmt.Sprintf("if=none,id=disk0,file=%s,format=%s", escape(m.Disk), m.DiskFormat),
			"-device", "virtio-blk-pci,drive=disk0,bootindex=0",
		)
	}
	if m.TPMSocket != "" {
		args = append(args,
			"-chardev", "socket,id=chrtpm,path="+escape(m.TPMSocket),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
			"-device", "tpm-tis-device,tpmdev=tpm0",
		)
	}
	return args
}

func (m Machine) hostFwds() string {
	var b strings.Builder
	for _, p := range m.Ports {
		fmt.Fprintf(&b, ",hostfwd=%s:127.0.0.1:%d-:%d", p.Protocol, p.Host, p.Guest)
	}
	return b.String()
}

// escape doubles commas, which QEMU option parsing treats as separators.
func escape(s string) string { return strings.ReplaceAll(s, ",", ",,") }
