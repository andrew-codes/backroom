package qemu

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
)

// Accelerator names.
const (
	AccelKVM = "kvm"
	AccelTCG = "tcg"
)

// Machine is everything needed to build a headless x86-64 guest command line.
type Machine struct {
	Name      string
	Accel     string // AccelKVM or AccelTCG
	CPUs      int
	MemoryMiB uint64

	// Direct kernel boot. When Kernel is empty the disk must boot itself.
	Kernel, Initrd, Cmdline string

	Disk, DiskFormat string

	QMPSocket   string
	AgentSocket string
	PIDFile     string
	Ports       []config.Port
}

// Binary is the QEMU system emulator for the supported guest architecture.
const Binary = "qemu-system-x86_64"

// Args returns the command line, without the binary name. The guest runs
// detached (-daemonize) with no display window: a virtual VGA card exists so
// screendump works, but nothing is shown on the host.
func (m Machine) Args() []string {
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

func (m Machine) hostFwds() string {
	var b strings.Builder
	for _, p := range m.Ports {
		fmt.Fprintf(&b, ",hostfwd=%s:127.0.0.1:%d-:%d", p.Protocol, p.Host, p.Guest)
	}
	return b.String()
}

// escape doubles commas, which QEMU option parsing treats as separators.
func escape(s string) string { return strings.ReplaceAll(s, ",", ",,") }
