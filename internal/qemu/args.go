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

// Guest operating systems of an arm64 guest.
const (
	OSLinux   = "linux"
	OSWindows = "windows"
)

// AgentCmdlineArg is added to the kernel command line of an arm64 Linux guest
// that boots directly, to tell the image its agent channel is the virtio-serial
// port named AgentPortName (the guest sees it as /dev/vportNpM, and as
// /dev/virtio-ports/org.backroom.agent.0 with udev), not vsock.
const AgentCmdlineArg = "backroom.agent=virtio-serial"

// MountTagPrefix starts the virtio-9p mount tag of every host share; share i
// has tag MountTagPrefix+i.
const MountTagPrefix = "backroom"

// AgentPortName is the virtio-serial port name the Windows guest agent opens.
const AgentPortName = agent.PortName

// Machine is everything needed to build a headless x86-64 guest command line.
type Machine struct {
	Name  string
	Accel string // AccelKVM, AccelHVF or AccelTCG
	// Arch is ArchAMD64 (the default) or ArchARM64. An arm64 guest is machine
	// "virt" with virtio disk and network, and is either Windows (OS
	// OSWindows: UEFI, ramfb, a virtio-serial agent port) or Linux (OS
	// OSLinux: virtio-gpu, the agent on the PL011 UART, UEFI only when it boots
	// from its disk).
	Arch      string
	OS        string
	CPUs      int
	MemoryMiB uint64

	// Direct kernel boot. When Kernel is empty the disk must boot itself.
	Kernel, Initrd, Cmdline string

	// AgentVirtio puts an amd64 Linux guest's agent on a virtio-serial port
	// instead of the UART: each UART byte is a port I/O exit, and a loaded
	// single-CPU guest can spin in the kernel's 8250 interrupt handler.
	AgentVirtio bool

	Disk, DiskFormat string

	// UEFICode and UEFIVars are the pflash firmware images of an arm64 guest
	// and of a Windows amd64 guest (OVMF).
	UEFICode, UEFIVars string
	// TPMSocket is the control socket of a software TPM (swtpm). Empty means
	// no TPM device.
	TPMSocket string

	QMPSocket   string
	AgentSocket string
	PIDFile     string
	Ports       []config.Port
	// Width and Height set the guest display size in pixels; zero keeps the
	// device's own default. They are applied as the EDID preferred mode of the
	// display device, which the guest's driver reads.
	Width, Height int
	// NoNetwork omits the network device, so the guest has no NIC at all.
	NoNetwork bool
	// Shares are host directories exported to the guest over virtio-9p.
	Shares []Share
	// Incoming is a -incoming URI: the process loads a saved migration stream
	// from it instead of booting, and stays paused (-S) so the caller can
	// invalidate the saved state before the guest runs and writes its disk.
	Incoming string
}

// Share is a host directory exported to the guest as a virtio-9p device with
// mount tag Tag.
type Share struct {
	Tag      string
	Path     string
	ReadOnly bool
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
	args := m.baseArgs()
	if m.Incoming != "" {
		args = append(args, "-incoming", m.Incoming, "-S")
	}
	return args
}

// baseArgs is the command line of the machine itself, the same whether it
// boots or loads a saved state.
func (m Machine) baseArgs() []string {
	if m.Arch == ArchARM64 {
		return m.argsARM64()
	}
	if m.OS == OSWindows {
		return m.argsWindowsAMD64()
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
		"-chardev", "socket,id=qmp,path=" + escape(m.QMPSocket) + ",server=on,wait=off",
		"-mon", "chardev=qmp,mode=control",
		"-chardev", "socket,id=agent,path=" + escape(m.AgentSocket) + ",server=on,wait=off",
	}
	if m.AgentVirtio {
		args = append(args,
			"-device", "virtio-serial-pci",
			"-device", "virtserialport,chardev=agent,name="+AgentPortName,
		)
	} else {
		args = append(args, "-serial", "chardev:agent")
	}
	args = append(args,
		"-daemonize",
		"-pidfile", m.PIDFile,
	)
	args = append(args, m.gpuArgs()...)
	args = append(args, m.netArgs()...)
	if m.Disk != "" {
		args = append(args,
			"-drive", fmt.Sprintf("if=none,id=disk0,file=%s,format=%s", escape(m.Disk), m.DiskFormat),
			"-device", "virtio-blk-pci,drive=disk0",
		)
	}
	args = append(args, m.inputArgs()...)
	args = append(args, m.kernelArgs()...)
	return append(args, m.shareArgs()...)
}

// argsWindowsAMD64 builds the command line of a Windows 11 amd64 guest: q35 with
// OVMF as two pflash units (the second is the VM's own variable store), the
// agent on COM1, a SATA disk and an e1000e NIC (both inbox drivers, so an image
// without virtio-win boots; no other device is offered), the std VGA card (OVMF's GOP drives it with no
// driver) and an optional swtpm-backed TPM 2.0, which Windows 11 requires.
//
// The RTC runs on UTC, not the host's local time. Windows reads the RTC as the
// local time of its own time zone, and backroom's Windows images are set to
// UTC, so a host-local RTC put the guest off by the host's UTC offset
// (agent-docs/decisions/0073-windows-guests-get-a-utc-clock.md).
func (m Machine) argsWindowsAMD64() []string {
	cpu := "max"
	if m.Accel == AccelKVM {
		// The Hyper-V enlightenments libvirt's Windows guests get: Windows
		// spins and idles far less under KVM with them.
		cpu = "host,hv-relaxed,hv-vapic,hv-spinlocks=0x1fff"
	}
	args := []string{
		"-name", m.Name,
		"-nodefaults", "-no-user-config", "-no-reboot",
		"-machine", "q35,accel=" + m.Accel,
		"-cpu", cpu,
		"-smp", strconv.Itoa(m.CPUs),
		"-m", strconv.FormatUint(m.MemoryMiB, 10),
		"-rtc", "base=utc",
		"-display", "none",
		"-vga", "std",
		"-drive", "if=pflash,format=raw,unit=0,readonly=on,file=" + escape(m.UEFICode),
		"-drive", "if=pflash,format=raw,unit=1,file=" + escape(m.UEFIVars),
		"-chardev", "socket,id=qmp,path=" + escape(m.QMPSocket) + ",server=on,wait=off",
		"-mon", "chardev=qmp,mode=control",
		"-chardev", "socket,id=agent,path=" + escape(m.AgentSocket) + ",server=on,wait=off",
		"-serial", "chardev:agent",
		"-daemonize",
		"-pidfile", m.PIDFile,
	}
	args = append(args, m.netArgs()...)
	if m.Disk != "" {
		args = append(args, "-drive", fmt.Sprintf("if=none,id=disk0,file=%s,format=%s", escape(m.Disk), m.DiskFormat))
		// "ide.0" is the SATA controller every q35 machine has.
		args = append(args, "-device", "ide-hd,drive=disk0,bus=ide.0,bootindex=0")
	}
	args = append(args, m.inputArgs()...)
	if m.TPMSocket != "" {
		args = append(args,
			"-chardev", "socket,id=chrtpm,path="+escape(m.TPMSocket),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
			"-device", "tpm-crb,tpmdev=tpm0",
		)
	}
	return args
}

// kernelArgs are the direct kernel boot options, empty when Kernel is.
func (m Machine) kernelArgs() []string {
	if m.Kernel == "" {
		return nil
	}
	args := []string{"-kernel", m.Kernel}
	if m.Initrd != "" {
		args = append(args, "-initrd", m.Initrd)
	}
	if m.Cmdline != "" {
		args = append(args, "-append", m.Cmdline)
	}
	return args
}

// shareArgs exports each share as a local 9p filesystem. security_model=none
// makes the guest's file operations run as the user running QEMU.
func (m Machine) shareArgs() []string {
	var args []string
	for i, s := range m.Shares {
		fs := fmt.Sprintf("local,id=fs%d,path=%s,security_model=none,multidevs=remap", i, escape(s.Path))
		if s.ReadOnly {
			fs += ",readonly=on"
		}
		args = append(args,
			"-fsdev", fs,
			"-device", fmt.Sprintf("virtio-9p-pci,fsdev=fs%d,mount_tag=%s", i, s.Tag),
		)
	}
	return args
}

// ShareTag is the mount tag of share i.
func ShareTag(i int) string { return fmt.Sprintf("%s%d", MountTagPrefix, i) }

// argsARM64 builds the command line of a Windows on ARM guest: UEFI via two
// pflash units, ramfb for a driverless framebuffer (screendump works), the
// agent on a virtio-serial port, virtio disk and network (the image carries
// the virtio-win drivers) and an optional swtpm-backed TPM 2.0.
func (m Machine) argsARM64() []string {
	if m.OS == OSLinux {
		return m.argsARM64Linux()
	}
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
		"-daemonize",
		"-pidfile", m.PIDFile,
	}
	args = append(args, m.netArgs()...)
	if m.Disk != "" {
		args = append(args,
			"-drive", fmt.Sprintf("if=none,id=disk0,file=%s,format=%s", escape(m.Disk), m.DiskFormat),
			"-device", "virtio-blk-pci,drive=disk0,bootindex=0",
		)
	}
	args = append(args, m.inputArgs()...)
	if m.TPMSocket != "" {
		args = append(args,
			"-chardev", "socket,id=chrtpm,path="+escape(m.TPMSocket),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
			"-device", "tpm-tis-device,tpmdev=tpm0",
		)
	}
	return args
}

// argsARM64Linux builds the command line of an arm64 Linux guest: machine
// "virt", a virtio-gpu display (screendump works, and the kernel's virtio-gpu
// driver gives a text console), the agent on a virtio-serial port (about as fast
// as the guest can go; a UART costs an exit to QEMU per byte, too slow for cp),
// virtio disk and network, and either a direct kernel boot or, when there is no
// kernel, UEFI from the disk.
func (m Machine) argsARM64Linux() []string {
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
		"-device", "virtio-gpu-pci" + m.displayProps(),
		"-chardev", "socket,id=qmp,path=" + escape(m.QMPSocket) + ",server=on,wait=off",
		"-mon", "chardev=qmp,mode=control",
		"-chardev", "socket,id=agent,path=" + escape(m.AgentSocket) + ",server=on,wait=off",
		"-device", "virtio-serial-pci",
		"-device", "virtserialport,chardev=agent,name=" + AgentPortName,
		"-daemonize",
		"-pidfile", m.PIDFile,
	}
	args = append(args, m.netArgs()...)
	if m.UEFICode != "" {
		args = append(args,
			"-drive", "if=pflash,format=raw,unit=0,readonly=on,file="+escape(m.UEFICode),
			"-drive", "if=pflash,format=raw,unit=1,file="+escape(m.UEFIVars),
		)
	}
	if m.Disk != "" {
		args = append(args,
			"-drive", fmt.Sprintf("if=none,id=disk0,file=%s,format=%s", escape(m.Disk), m.DiskFormat),
			"-device", "virtio-blk-pci,drive=disk0,bootindex=0",
		)
	}
	args = append(args, m.inputArgs()...)
	args = append(args, m.kernelArgs()...)
	return append(args, m.shareArgs()...)
}

// gpuArgs is the amd64 guest's display card: the std VGA card, or when a size
// was asked for virtio-vga, because the std card has no size property.
// virtio-vga is VGA compatible until the guest's virtio-gpu driver loads, then
// the driver takes the EDID mode.
func (m Machine) gpuArgs() []string {
	if m.displayProps() == "" {
		return []string{"-vga", "std"}
	}
	return []string{"-device", "virtio-vga" + m.displayProps()}
}

// displayProps is the ",edid=on,xres=W,yres=H" suffix of the display device
// that gives the guest its screen size, or "" when none was asked for.
func (m Machine) displayProps() string {
	if m.Width <= 0 || m.Height <= 0 {
		return ""
	}
	return fmt.Sprintf(",edid=on,xres=%d,yres=%d", m.Width, m.Height)
}

// inputArgs adds the virtual input devices that `backroom input` drives: a USB
// tablet, which gives the guest an absolute pointer that matches display
// pixels, and on arm64 a USB keyboard too (the virt machine has no PS/2).
func (m Machine) inputArgs() []string {
	args := []string{"-device", "qemu-xhci", "-device", "usb-tablet"}
	if m.Arch == ArchARM64 {
		args = append(args, "-device", "usb-kbd")
	}
	return args
}

func (m Machine) hostFwds() string {
	var b strings.Builder
	for _, p := range m.Ports {
		for _, f := range p.Forwards() {
			fmt.Fprintf(&b, ",hostfwd=%s:127.0.0.1:%d-:%d", f.Protocol, f.Host, f.Guest)
		}
	}
	return b.String()
}

// escape doubles commas, which QEMU option parsing treats as separators.
func escape(s string) string { return strings.ReplaceAll(s, ",", ",,") }

// netArgs is the guest NIC on QEMU user-mode (NAT) networking with the
// definition's host forwards, or nothing when the guest has no network.
func (m Machine) netArgs() []string {
	if m.NoNetwork {
		return nil
	}
	nic := "virtio-net-pci"
	if m.OS == OSWindows && m.Arch != ArchARM64 {
		nic = "e1000e"
	}
	return []string{
		"-netdev", "user,id=net0" + m.hostFwds(),
		"-device", nic + ",netdev=net0,romfile=",
	}
}
