package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	_ "image/png" // registers the PNG decoder for display sizes
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// libvirtPrefix starts every libvirt domain and volume name backroom creates.
const libvirtPrefix = "backroom-"

// libvirtTagsPrefix starts the domain description that carries the labels.
const libvirtTagsPrefix = "backroom-tags: "

// libvirtNameTag carries the backroom name of a guest whose domain name does
// not spell it out; see libvirtDomainFor.
const libvirtNameTag = "bk-name-"

// VirshRunner runs one virsh command. args are everything after the program
// name, including the leading `-c <uri>`. stdin may be nil.
type VirshRunner interface {
	Run(ctx context.Context, args []string, stdin io.Reader) ([]byte, error)
}

// execVirsh runs the real virsh binary.
type execVirsh struct{}

// ExecVirsh returns the runner that executes the virsh program on PATH.
func ExecVirsh() VirshRunner { return execVirsh{} }

// Run implements VirshRunner. The error carries virsh's stderr and the
// subcommand, never the connection URI, which may name a user.
func (execVirsh) Run(ctx context.Context, args []string, stdin io.Reader) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "virsh", args...) //nolint:gosec // fixed program, argv never goes through a shell
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.Bytes(), fmt.Errorf("virsh %s: %s", virshSubcommand(args), msg)
	}
	return stdout.Bytes(), nil
}

func virshSubcommand(args []string) string {
	if len(args) > 2 && args[0] == "-c" {
		return args[2]
	}
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// Libvirt is a Host that drives a libvirt daemon through virsh.
type Libvirt struct {
	uri     string
	pool    string
	network string
	// domainType is the libvirt domain type: kvm (the default), hvf or qemu
	// (software emulation).
	domainType string
	// windowsDisk and windowsNIC are the bus and NIC model of Windows guests.
	windowsDisk string
	windowsNIC  string
	run         VirshRunner
	// consoleCmd builds the virsh console command; tests replace it.
	consoleCmd func(args []string) *exec.Cmd
	// attachWait is how long DialAgent waits for virsh console to attach.
	attachWait time.Duration
	// pollEvery is how often Shutdown reads the domain state.
	pollEvery time.Duration
	// typePause separates typed characters, as on the qemu driver.
	typePause time.Duration
}

var (
	_ Host         = (*Libvirt)(nil)
	_ GuestChecker = (*Libvirt)(nil)
)

// NewLibvirt returns a Host over the libvirt daemon the profile names.
func NewLibvirt(p Profile, run VirshRunner) *Libvirt {
	return &Libvirt{
		uri: p.Get(SetURI), pool: p.Or(SetPool, "default"), network: p.Or(SetNetwork, "default"),
		domainType: p.Or(SetDomainType, "kvm"), windowsDisk: p.Or(SetWindowsDisk, DiskSATA), windowsNIC: p.Or(SetWindowsNIC, NICE1000E),
		run: run, attachWait: consoleAttachWait, pollEvery: time.Second, typePause: 30 * time.Millisecond,
		consoleCmd: func(args []string) *exec.Cmd {
			c := exec.Command("virsh", args...) //nolint:gosec // fixed program, argv never goes through a shell
			c.Env = append(os.Environ(), "LC_ALL=C")
			return c
		},
	}
}

// Kind implements Host.
func (l *Libvirt) Kind() string { return KindLibvirt }

var (
	libvirtPassword = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://[^/@?]*:[^/@?]*@`)
	libvirtSafeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func (l *Libvirt) virsh(ctx context.Context, args ...string) ([]byte, error) {
	if libvirtPassword.MatchString(l.uri) {
		return nil, errors.New("the libvirt URI carries a password; remove it and use ssh keys, or the libvirt auth file (auth.conf), so no secret sits in the environment")
	}
	return l.run.Run(ctx, append([]string{"-c", l.uri}, args...), nil)
}

func libvirtDomain(name string) string { return libvirtPrefix + name }

// libvirtTPMDomainMax is the longest name a domain with an emulated TPM can
// start under. libvirt sets the TPM up with the id "<domain>:<uuid>", and
// swtpm_localca writes that id as the common name of the TPM's certificate,
// which X.509 limits to 64 characters. A uuid is 36.
const libvirtTPMDomainMax = 64 - len(":") - 36

// libvirtNameHash is how many hex digits of a name's SHA-256 a shortened
// domain name ends in.
const libvirtNameHash = 10

// libvirtDomainFor is the domain name of a guest. A guest with a TPM whose name
// does not fit gets the start of its name, a dot and a hash of the whole name.
// The dot keeps it apart from every other guest's domain: backroom names are
// DNS labels, which have none.
func libvirtDomainFor(name string, tpm bool) string {
	dom := libvirtDomain(name)
	if !tpm || len(dom) <= libvirtTPMDomainMax {
		return dom
	}
	sum := sha256.Sum256([]byte(name))
	tail := "." + hex.EncodeToString(sum[:])[:libvirtNameHash]
	return dom[:libvirtTPMDomainMax-len(tail)] + tail
}

// libvirtDomains lists the domain names a guest called name can have. Only the
// domain itself says whether it has a TPM, so a lookup tries each.
func libvirtDomains(name string) []string {
	doms := []string{libvirtDomain(name)}
	if short := libvirtDomainFor(name, true); short != doms[0] {
		doms = append(doms, short)
	}
	return doms
}

// libvirtTags renders the labels of the guest called name for the description
// of its domain dom.
func libvirtTags(name, dom string, labels Labels) string {
	tags := labels.Tags()
	if dom != libvirtDomain(name) {
		tags = append(tags, libvirtNameTag+name)
	}
	return strings.Join(tags, " ")
}

// libvirtGuestName is the backroom name of the domain dom. Any user of the
// hypervisor can write a description, and callers build file paths from the
// name, so a name tag counts only on the domain that name leads to.
func libvirtGuestName(dom string, tags []string) string {
	for _, t := range tags {
		name, ok := strings.CutPrefix(t, libvirtNameTag)
		if ok && libvirtSafeName.MatchString(name) && libvirtDomainFor(name, true) == dom {
			return name
		}
	}
	return strings.TrimPrefix(dom, libvirtPrefix)
}

// libvirtGuestVol is the volume of a guest's disk, named after its domain.
func libvirtGuestVol(dom string) string { return dom + ".qcow2" }

func libvirtErrIs(err error, needles ...string) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, n := range needles {
		if strings.Contains(low, n) {
			return true
		}
	}
	return false
}

func libvirtNoDomain(err error) bool {
	return libvirtErrIs(err, "domain not found", "failed to get domain")
}

func libvirtNoVol(err error) bool {
	return libvirtErrIs(err, "storage volume not found", "failed to get vol")
}

func libvirtNotRunning(err error) bool {
	return libvirtErrIs(err, "domain is not running", "not running")
}

func libvirtCheckName(kind, s string) error {
	if !libvirtSafeName.MatchString(s) {
		return fmt.Errorf("%s %q is not a valid name", kind, s)
	}
	return nil
}

// consoleAttachWait is how long DialAgent waits for virsh to attach to the console.
const consoleAttachWait = 30 * time.Second

// LibvirtUserNetwork is the BACKROOM_LIBVIRT_NETWORK value that gives guests
// user-mode (slirp) networking instead of a libvirt network. A qemu:///session
// connection has no libvirt networks, so it needs this.
const LibvirtUserNetwork = "user"

// Check implements Host.
func (l *Libvirt) Check(ctx context.Context) error {
	if _, err := l.virsh(ctx, "version"); err != nil {
		return fmt.Errorf("reach libvirt: %w%s", err, libvirtConnHint(l.uri))
	}
	if _, err := l.virsh(ctx, "pool-info", l.pool); err != nil {
		return fmt.Errorf("storage pool %q (BACKROOM_LIBVIRT_POOL): %w", l.pool, err)
	}
	if l.network == LibvirtUserNetwork {
		return nil
	}
	if _, err := l.virsh(ctx, "net-info", l.network); err != nil {
		return fmt.Errorf("network %q (BACKROOM_LIBVIRT_NETWORK): %w", l.network, err)
	}
	return nil
}

func libvirtConnHint(uri string) string {
	switch {
	case strings.Contains(uri, "+ssh"):
		return "; for qemu+ssh check that ssh to the host works without a prompt and its key is in known_hosts"
	case strings.Contains(uri, "+tls"):
		return "; for qemu+tls check the CA and client certificates (add ?pkipath=/dir to the URI) and that the server name matches its certificate"
	}
	return ""
}

// libvirtBoot is the direct-kernel-boot part of a definition: pool paths of the
// kernel and initramfs the hypervisor reads, and the kernel command line. The
// zero value boots the disk.
type libvirtBoot struct {
	kernel, initrd, cmdline string
}

// KernelBoot implements KernelBooter: libvirt can, through pool volumes.
func (*Libvirt) KernelBoot() error { return nil }

// libvirtDomainCfg is everything the domain definition depends on.
type libvirtDomainCfg struct {
	DomainType string
	Name       string
	Spec       CreateSpec
	DiskPath   string
	Network    string
	Tags       string
	// WindowsDisk and WindowsNIC are the bus and NIC model of a Windows guest.
	WindowsDisk string
	WindowsNIC  string
	// Boot is set for a kernel-only guest, which boots its kernel not the disk.
	Boot libvirtBoot
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// libvirtArch is the libvirt architecture and machine type of a guest.
func libvirtArch(spec CreateSpec) (arch, machine string) {
	if spec.ARM64() {
		return "aarch64", "virt"
	}
	return "x86_64", "q35"
}

// libvirtDomainXML renders the guest definition.
//
// A Linux amd64 guest has one ISA serial port for the agent. A Windows amd64
// guest adds UEFI, a TPM 2.0 emulated by swtpm and SATA and e1000e devices
// Windows boots without drivers; its agent reads COM1, which is that serial
// port. An arm64 guest boots UEFI on the virt machine and carries the agent on
// its PL011 serial port (/dev/ttyAMA0): `virsh console` opens consoles and
// serial ports, not virtio-serial channels.
func libvirtDomainXML(c libvirtDomainCfg) string {
	esc := xmlEscape
	spec := c.Spec
	arch, machine := libvirtArch(spec)
	windows := spec.Windows()
	arm := spec.ARM64()
	var b strings.Builder
	fmt.Fprintf(&b, "<domain type='%s'>\n", esc(c.DomainType))
	fmt.Fprintf(&b, "  <name>%s</name>\n", esc(libvirtDomainFor(c.Name, windows)))
	fmt.Fprintf(&b, "  <description>%s%s</description>\n", libvirtTagsPrefix, esc(c.Tags))
	fmt.Fprintf(&b, "  <memory unit='MiB'>%d</memory>\n  <vcpu>%d</vcpu>\n", spec.MemoryMiB, spec.CPUs)
	if boot := c.Boot; boot.kernel != "" {
		fmt.Fprintf(&b, "  <os><type arch='%s' machine='%s'>hvm</type><kernel>%s</kernel>", arch, machine, esc(boot.kernel))
		if boot.initrd != "" {
			fmt.Fprintf(&b, "<initrd>%s</initrd>", esc(boot.initrd))
		}
		if boot.cmdline != "" {
			fmt.Fprintf(&b, "<cmdline>%s</cmdline>", esc(boot.cmdline))
		}
		b.WriteString("</os>\n")
	} else if windows || arm {
		fmt.Fprintf(&b, "  <os firmware='efi'><type arch='%s' machine='%s'>hvm</type>\n", arch, machine)
		b.WriteString("    <firmware><feature enabled='no' name='secure-boot'/><feature enabled='no' name='enrolled-keys'/></firmware>\n")
		b.WriteString("    <boot dev='hd'/></os>\n")
	} else {
		fmt.Fprintf(&b, "  <os><type arch='%s' machine='%s'>hvm</type><boot dev='hd'/></os>\n", arch, machine)
	}
	switch {
	case arm:
		// GICv3: Hypervisor.framework supports no other interrupt controller.
		b.WriteString("  <features><acpi/><gic version='3'/></features>\n")
	case windows && c.DomainType == "kvm":
		b.WriteString("  <features><acpi/><apic/><hyperv mode='custom'><relaxed state='on'/><vapic state='on'/><spinlocks state='on' retries='8191'/></hyperv></features>\n")
	default:
		b.WriteString("  <features><acpi/><apic/></features>\n")
	}
	if c.DomainType == "qemu" {
		if arm {
			b.WriteString("  <cpu mode='custom' match='exact'><model>max</model></cpu>\n")
		}
	} else {
		b.WriteString("  <cpu mode='host-passthrough'/>\n")
	}
	if windows {
		// UTC, as the guest's own time zone is in backroom's Windows images; a
		// local clock put the guest off by the host's UTC offset (decision 0073).
		b.WriteString("  <clock offset='utc'/>\n")
	}
	b.WriteString("  <on_poweroff>destroy</on_poweroff>\n  <on_reboot>restart</on_reboot>\n  <on_crash>destroy</on_crash>\n")
	b.WriteString("  <devices>\n")
	target, bus := "vda", "virtio"
	if windows && c.WindowsDisk != DiskVirtio {
		target, bus = "sda", "sata"
	}
	fmt.Fprintf(&b, "    <disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='%s'/><target dev='%s' bus='%s'/></disk>\n", esc(c.DiskPath), target, bus)
	if spec.Network {
		model := "virtio"
		if windows && c.WindowsNIC != NICVirtio {
			model = NICE1000E
		}
		if c.Network == LibvirtUserNetwork {
			fmt.Fprintf(&b, "    <interface type='user'><model type='%s'/></interface>\n", model)
		} else {
			fmt.Fprintf(&b, "    <interface type='network'><source network='%s'/><model type='%s'/></interface>\n", esc(c.Network), model)
		}
	}
	if arm {
		b.WriteString("    <serial type='pty'><target type='system-serial' port='0'><model name='pl011'/></target></serial>\n")
	} else {
		b.WriteString("    <serial type='pty'><target port='0'/></serial>\n")
	}
	b.WriteString("    <console type='pty'><target type='serial' port='0'/></console>\n")
	if windows {
		b.WriteString("    <tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm>\n")
	}
	if arm {
		b.WriteString("    <input type='tablet' bus='virtio'/>\n    <input type='keyboard' bus='virtio'/>\n")
	} else {
		b.WriteString("    <input type='tablet' bus='usb'/>\n    <input type='keyboard' bus='usb'/>\n")
	}
	b.WriteString("    <graphics type='vnc' autoport='yes' listen='127.0.0.1'><listen type='address' address='127.0.0.1'/></graphics>\n")
	if arm {
		b.WriteString("    <video><model type='virtio'/></video>\n")
	} else {
		b.WriteString("    <video><model type='vga'/></video>\n")
	}
	b.WriteString("  </devices>\n</domain>\n")
	return b.String()
}

// hostArch is the architecture of the libvirt host as libvirt names it, such
// as x86_64 or aarch64.
func (l *Libvirt) hostArch(ctx context.Context) (string, error) {
	out, err := l.virsh(ctx, "capabilities")
	if err != nil {
		return "", fmt.Errorf("read host capabilities: %w", err)
	}
	var caps struct {
		Arch string `xml:"host>cpu>arch"`
	}
	if err := xml.Unmarshal(out, &caps); err != nil || caps.Arch == "" {
		return "", errors.New("the libvirt capabilities do not name a host architecture")
	}
	return caps.Arch, nil
}

// domainTypeFor is the domain type a guest runs under: the configured one when
// the guest is the host's own architecture, and software emulation (qemu)
// otherwise, which is slow but runs an arm64 guest on an amd64 host and back.
func (l *Libvirt) domainTypeFor(ctx context.Context, spec CreateSpec) (string, error) {
	want, _ := libvirtArch(spec)
	have, err := l.hostArch(ctx)
	if err != nil {
		return "", err
	}
	if have != want && (have != "i686" || want != "x86_64") {
		return "qemu", nil
	}
	return l.domainType, nil
}

// CheckGuest implements GuestChecker: libvirt's own capability report says
// whether this host has the firmware, the TPM emulator and the machine type a
// guest of this kind needs.
func (l *Libvirt) CheckGuest(ctx context.Context, guestOS, arch string) error {
	spec := CreateSpec{GuestOS: guestOS, Arch: arch}
	domainType, err := l.domainTypeFor(ctx, spec)
	if err != nil {
		return err
	}
	la, machine := libvirtArch(spec)
	out, err := l.virsh(ctx, "domcapabilities", "--virttype", domainType, "--arch", la, "--machine", machine)
	if err != nil {
		return fmt.Errorf("this libvirt host cannot run %s guests (domain type %s, machine %s): %w", la, domainType, machine, err)
	}
	var caps struct {
		Loader struct {
			Supported string `xml:"supported,attr"`
		} `xml:"os>loader"`
		TPM struct {
			Supported string   `xml:"supported,attr"`
			Backends  []string `xml:"enum>value"`
		} `xml:"devices>tpm"`
	}
	if err := xml.Unmarshal(out, &caps); err != nil {
		return fmt.Errorf("read domain capabilities: %w", err)
	}
	if guestOS == OSWindows || arch == ArchARM64 {
		if caps.Loader.Supported != "yes" {
			return fmt.Errorf("this libvirt host has no UEFI firmware for %s guests (install edk2-ovmf, or edk2-aarch64 / qemu-efi-aarch64)", la)
		}
	}
	if guestOS == OSWindows && (caps.TPM.Supported != "yes" || !slices.Contains(caps.TPM.Backends, "emulator")) {
		return errors.New("this libvirt host cannot give a guest a TPM: install swtpm and swtpm-tools (a Windows 11 guest needs a TPM 2.0)")
	}
	return nil
}

func (l *Libvirt) withTemp(content string, fn func(path string) error) error {
	f, err := os.CreateTemp("", "backroom-virsh-*.xml")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return fn(f.Name())
}

// exists reports whether a domain a guest called name could have is defined,
// backroom's or not.
func (l *Libvirt) exists(ctx context.Context, name string) (bool, error) {
	out, err := l.virsh(ctx, "list", "--all", "--name")
	if err != nil {
		return false, err
	}
	doms := libvirtDomains(name)
	return slices.ContainsFunc(libvirtLines(out), func(n string) bool { return slices.Contains(doms, n) }), nil
}

func libvirtLines(out []byte) []string {
	var r []string
	for _, ln := range strings.Split(string(out), "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			r = append(r, ln)
		}
	}
	return r
}

var (
	libvirtLockPoll = 2 * time.Second
	libvirtLockWait = 15 * time.Minute
)

// lockImage takes a pool-wide lock for one image by creating a marker volume,
// which libvirt refuses to create twice. It waits while another run holds it.
func (l *Libvirt) lockImage(ctx context.Context, lock string) error {
	deadline := time.Now().Add(libvirtLockWait)
	for {
		_, err := l.virsh(ctx, "vol-create-as", l.pool, lock, "1B", "--format", "raw")
		if err == nil {
			return nil
		}
		if !libvirtErrIs(err, "exists already", "already exists") {
			return fmt.Errorf("lock image volume: %w", err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("image volume %q is still locked by another run; if none is running, delete it with virsh vol-delete: %w", lock, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(libvirtLockPoll):
		}
	}
}

// ensureVolume uploads a host file into the pool once and returns its volume
// name, keyed by the file's content digest and kind (a disk's format, or
// "kernel" or "initrd"). The upload runs under a lock so a concurrent create
// never sees, or boots from, a half-uploaded volume.
func (l *Libvirt) ensureVolume(ctx context.Context, path, sha, kind, format string) (string, error) {
	digest := sha
	if len(digest) > 16 {
		digest = digest[:16]
	}
	if err := libvirtCheckName("image digest", digest); err != nil {
		return "", err
	}
	vol := libvirtPrefix + digest + "." + kind
	lock := vol + ".lock"
	if err := l.lockImage(ctx, lock); err != nil {
		return "", err
	}
	defer func() {
		_, _ = l.virsh(context.WithoutCancel(ctx), "vol-delete", "--pool", l.pool, lock)
	}()
	if _, err := l.virsh(ctx, "vol-info", "--pool", l.pool, vol); err == nil {
		return vol, nil
	} else if !libvirtNoVol(err) {
		return "", err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if _, err := l.virsh(ctx, "vol-create-as", l.pool, vol, strconv.FormatInt(fi.Size(), 10)+"B", "--format", format); err != nil {
		return "", fmt.Errorf("create %s volume: %w", kind, err)
	}
	if _, err := l.virsh(ctx, "vol-upload", "--pool", l.pool, vol, path); err != nil {
		_, _ = l.virsh(context.WithoutCancel(ctx), "vol-delete", "--pool", l.pool, vol)
		return "", fmt.Errorf("upload %s: %w", kind, err)
	}
	return vol, nil
}

// ensureImage uploads the base disk into the pool once and returns its volume.
func (l *Libvirt) ensureImage(ctx context.Context, spec CreateSpec) (string, error) {
	format := spec.DiskFormat
	if format != "qcow2" && format != "raw" {
		return "", fmt.Errorf("disk format %q is not supported (want qcow2 or raw)", format)
	}
	return l.ensureVolume(ctx, spec.Disk, spec.DiskSHA256, format, format)
}

// ensureKernel uploads the kernel and initramfs into the pool, once each, and
// returns the host paths libvirt hands to QEMU. A pool volume is a plain file
// in a directory pool, which is what direct kernel boot needs.
func (l *Libvirt) ensureKernel(ctx context.Context, spec CreateSpec) (libvirtBoot, error) {
	boot := libvirtBoot{cmdline: spec.Cmdline}
	for _, f := range []struct {
		src, sha, kind string
		dst            *string
	}{{spec.Kernel, spec.KernelSHA256, "kernel", &boot.kernel}, {spec.Initrd, spec.InitrdSHA256, "initrd", &boot.initrd}} {
		if f.src == "" {
			continue
		}
		vol, err := l.ensureVolume(ctx, f.src, f.sha, f.kind, "raw")
		if err != nil {
			return libvirtBoot{}, err
		}
		path, err := l.virsh(ctx, "vol-path", "--pool", l.pool, vol)
		if err != nil {
			return libvirtBoot{}, fmt.Errorf("locate %s volume: %w", f.kind, err)
		}
		*f.dst = strings.TrimSpace(string(path))
	}
	return boot, nil
}

// Create implements Host.
func (l *Libvirt) Create(ctx context.Context, spec CreateSpec) error {
	if err := libvirtCheckName("guest", spec.Name); err != nil {
		return err
	}
	exists, err := l.exists(ctx, spec.Name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: %q", ErrExists, spec.Name)
	}
	var boot libvirtBoot
	if spec.Kernel != "" {
		if boot, err = l.ensureKernel(ctx, spec); err != nil {
			return err
		}
	}
	size := spec.DiskBytes
	diskArgs := []string{"--format", "qcow2"}
	if spec.Disk != "" {
		img, err := l.ensureImage(ctx, spec)
		if err != nil {
			return err
		}
		diskArgs = append(diskArgs, "--backing-vol", img, "--backing-vol-format", spec.DiskFormat)
		if size == 0 {
			if fi, err := os.Stat(spec.Disk); err == nil {
				size = uint64(fi.Size()) //nolint:gosec // file sizes are not negative
			}
		}
	}
	if size == 0 {
		return errors.New("create disk: the guest disk size is zero")
	}
	dom := libvirtDomainFor(spec.Name, spec.Windows())
	vol := libvirtGuestVol(dom)
	if _, err := l.virsh(ctx, append([]string{"vol-create-as", l.pool, vol, strconv.FormatUint(size, 10) + "B"}, diskArgs...)...); err != nil {
		return fmt.Errorf("create disk: %w", err)
	}
	cleanup := func() {
		_, _ = l.virsh(context.WithoutCancel(ctx), "vol-delete", "--pool", l.pool, vol)
	}
	path, err := l.virsh(ctx, "vol-path", "--pool", l.pool, vol)
	if err != nil {
		cleanup()
		return err
	}
	domainType, err := l.domainTypeFor(ctx, spec)
	if err != nil {
		cleanup()
		return err
	}
	xmlDoc := libvirtDomainXML(libvirtDomainCfg{
		DomainType: domainType, Name: spec.Name, Spec: spec, DiskPath: strings.TrimSpace(string(path)),
		Network: l.network, Tags: libvirtTags(spec.Name, dom, spec.Labels), WindowsDisk: l.windowsDisk, WindowsNIC: l.windowsNIC, Boot: boot,
	})
	if err := l.withTemp(xmlDoc, func(p string) error {
		_, err := l.virsh(ctx, "define", p)
		return err
	}); err != nil {
		cleanup()
		return fmt.Errorf("define guest: %w", err)
	}
	return nil
}

func (l *Libvirt) guestDomain(ctx context.Context, name string) (string, error) {
	g, err := l.Get(ctx, name)
	if err != nil {
		return "", err
	}
	return g.ID, nil
}

// Start implements Host.
func (l *Libvirt) Start(ctx context.Context, name string) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	_, err = l.virsh(ctx, "start", dom)
	return err
}

// Stop implements Host.
func (l *Libvirt) Stop(ctx context.Context, name string) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	return l.destroy(ctx, dom)
}

func (l *Libvirt) destroy(ctx context.Context, dom string) error {
	if _, err := l.virsh(ctx, "destroy", dom); err != nil && !libvirtNotRunning(err) {
		return err
	}
	return nil
}

// Shutdown implements Host.
func (l *Libvirt) Shutdown(ctx context.Context, name string, grace time.Duration) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	if _, err := l.virsh(ctx, "shutdown", dom); err != nil {
		if libvirtNotRunning(err) {
			return nil
		}
		return err
	}
	deadline := time.Now().Add(grace)
	for {
		st, err := l.state(ctx, dom)
		if err != nil {
			return err
		}
		if st != StateRunning {
			return nil
		}
		if !time.Now().Before(deadline) {
			return l.destroy(ctx, dom)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.pollEvery):
		}
	}
}

// Delete implements Host.
func (l *Libvirt) Delete(ctx context.Context, name string) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	return l.deleteDomain(ctx, dom)
}

// libvirtHasTPM reports whether a domain's dumpxml has a TPM.
func libvirtHasTPM(dumpxml []byte) bool { return bytes.Contains(dumpxml, []byte("<tpm ")) }

// libvirtOwnsNVRAM reports whether the UEFI variable file a domain's dumpxml
// names is the domain's own: one libvirt named after it, as
// <nvram dir>/<domain>_VARS with no extension, .fd or .qcow2. A domain without
// such a file owns nothing to keep. A branch made before backroom gave
// branches their own file names its source's, which it must not delete.
func libvirtOwnsNVRAM(dom string, dumpxml []byte) bool {
	var d struct {
		NVRAM string `xml:"os>nvram"`
	}
	file := ""
	if xml.Unmarshal(dumpxml, &d) == nil {
		file = strings.TrimSpace(d.NVRAM)
	}
	if file == "" {
		return true
	}
	ext, ok := strings.CutPrefix(path.Base(file), dom+"_VARS")
	return ok && (ext == "" || ext == ".fd" || ext == ".qcow2")
}

func (l *Libvirt) deleteDomain(ctx context.Context, dom string) error {
	if err := l.destroy(ctx, dom); err != nil {
		return err
	}
	x, err := l.virsh(ctx, "dumpxml", dom, "--inactive")
	if err != nil {
		x = nil // what a failed dumpxml printed is no definition to read
	}
	nvram := "--nvram"
	if !libvirtOwnsNVRAM(dom, x) {
		nvram = "--keep-nvram"
	}
	undefine := []string{"undefine", dom, nvram, "--snapshots-metadata"}
	// A Windows guest has a TPM whose state libvirt keeps apart from the disk.
	// Older virsh does not know --tpm: retry without it so the guest still goes.
	if libvirtHasTPM(x) {
		_, err := l.virsh(ctx, append(undefine, "--tpm")...)
		if err != nil && !libvirtErrIs(err, "unknown option", "unsupported option", "invalid option", "unrecognized option", "doesn't support option") {
			return err
		}
		if err == nil {
			undefine = nil
		}
	}
	if undefine != nil {
		if _, err := l.virsh(ctx, undefine...); err != nil {
			return err
		}
	}
	if _, err := l.virsh(ctx, "vol-delete", "--pool", l.pool, libvirtGuestVol(dom)); err != nil && !libvirtNoVol(err) {
		return err
	}
	return nil
}

// DeleteGuest implements Host. The ID is the domain name, which addresses
// exactly one domain; it is checked against the guest's name before and against
// the domain's own label now.
func (l *Libvirt) DeleteGuest(ctx context.Context, g Guest) error {
	if g.ID == "" {
		return l.Delete(ctx, g.Name)
	}
	if !slices.Contains(libvirtDomains(g.Name), g.ID) {
		return fmt.Errorf("libvirt guest %q has the unexpected domain %q", g.Name, g.ID)
	}
	now, err := l.guest(ctx, g.ID)
	if err != nil {
		return err
	}
	if now.Name != g.Name {
		return fmt.Errorf("%w: %q", ErrNotFound, g.Name)
	}
	return l.deleteDomain(ctx, g.ID)
}

func (l *Libvirt) state(ctx context.Context, dom string) (State, error) {
	out, err := l.virsh(ctx, "domstate", dom)
	if err != nil {
		if libvirtNoDomain(err) {
			return StateUnknown, fmt.Errorf("%w: %q", ErrNotFound, strings.TrimPrefix(dom, libvirtPrefix))
		}
		return StateUnknown, err
	}
	switch strings.TrimSpace(string(out)) {
	case "running", "idle", "in shutdown":
		return StateRunning, nil
	case "shut off", "crashed":
		return StateStopped, nil
	}
	return StateUnknown, nil
}

// describe reads a domain's guest name and labels, and reports whether the
// domain is backroom's.
func (l *Libvirt) describe(ctx context.Context, dom string) (name string, labels Labels, managed bool, err error) {
	name = strings.TrimPrefix(dom, libvirtPrefix)
	out, err := l.virsh(ctx, "desc", dom)
	if err != nil {
		if libvirtNoDomain(err) {
			err = fmt.Errorf("%w: %q", ErrNotFound, name)
		}
		return name, Labels{}, false, err
	}
	d, ok := strings.CutPrefix(strings.TrimSpace(string(out)), strings.TrimSpace(libvirtTagsPrefix))
	if !ok {
		return name, Labels{}, false, nil
	}
	tags := strings.Fields(d)
	labels, managed = ParseTags(tags)
	return libvirtGuestName(dom, tags), labels, managed, nil
}

// Get implements Host.
func (l *Libvirt) Get(ctx context.Context, name string) (Guest, error) {
	if err := libvirtCheckName("guest", name); err != nil {
		return Guest{}, err
	}
	for _, dom := range libvirtDomains(name) {
		g, err := l.guest(ctx, dom)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Guest{}, err
		}
		if err == nil && g.Name == name {
			return g, nil
		}
	}
	return Guest{}, fmt.Errorf("%w: %q", ErrNotFound, name)
}

func (l *Libvirt) guest(ctx context.Context, dom string) (Guest, error) {
	name, lab, managed, err := l.describe(ctx, dom)
	if err != nil {
		return Guest{}, err
	}
	if !managed {
		return Guest{}, fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	st, err := l.state(ctx, dom)
	if err != nil {
		return Guest{}, err
	}
	g := Guest{Name: name, ID: dom, State: st, Labels: lab}
	if st == StateRunning {
		if out, err := l.virsh(ctx, "domifaddr", dom, "--source", "lease"); err == nil {
			g.Addr = libvirtAddr(out)
		}
	}
	return g, nil
}

// libvirtAddr picks the first IPv4 address from domifaddr output.
func libvirtAddr(out []byte) string {
	for _, ln := range libvirtLines(out) {
		f := strings.Fields(ln)
		if len(f) >= 4 && f[2] == "ipv4" {
			return strings.SplitN(f[3], "/", 2)[0]
		}
	}
	return ""
}

// List implements Host.
func (l *Libvirt) List(ctx context.Context) ([]Guest, error) {
	out, err := l.virsh(ctx, "list", "--all", "--name")
	if err != nil {
		return nil, err
	}
	var gs []Guest
	for _, dom := range libvirtLines(out) {
		if !strings.HasPrefix(dom, libvirtPrefix) {
			continue
		}
		g, err := l.guest(ctx, dom)
		if errors.Is(err, ErrNotFound) {
			continue // not ours, or removed while we listed
		}
		if err != nil {
			return nil, err
		}
		gs = append(gs, g)
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].Name < gs[j].Name })
	return gs, nil
}

func (l *Libvirt) snapNames(ctx context.Context, dom string) ([]string, error) {
	out, err := l.virsh(ctx, "snapshot-list", dom, "--name")
	if err != nil {
		return nil, err
	}
	return libvirtLines(out), nil
}

// Snapshot implements Host. The snapshot is internal to the qcow2 disk, so the
// guest must be stopped.
func (l *Libvirt) Snapshot(ctx context.Context, name, snap string) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	if err := libvirtCheckName("snapshot", snap); err != nil {
		return err
	}
	names, err := l.snapNames(ctx, dom)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == snap {
			return fmt.Errorf("%w: %q", ErrSnapshotExists, snap)
		}
	}
	_, err = l.virsh(ctx, "snapshot-create-as", dom, "--name", snap)
	return err
}

// Snapshots implements Host, oldest first.
func (l *Libvirt) Snapshots(ctx context.Context, name string) ([]Snapshot, error) {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return nil, err
	}
	names, err := l.snapNames(ctx, dom)
	if err != nil {
		return nil, err
	}
	snaps := make([]Snapshot, 0, len(names))
	for _, n := range names {
		s := Snapshot{Name: n}
		if out, err := l.virsh(ctx, "snapshot-dumpxml", dom, n); err == nil {
			s.Created = libvirtCreated(out)
		}
		snaps = append(snaps, s)
	}
	sort.SliceStable(snaps, func(i, j int) bool { return snaps[i].Created.Before(snaps[j].Created) })
	return snaps, nil
}

var libvirtCreationTime = regexp.MustCompile(`<creationTime>\s*(\d+)\s*</creationTime>`)

// libvirtCreated reads the creation time, in epoch seconds, out of the
// snapshot's XML (`snapshot-info` of libvirt 12 has no such line).
func libvirtCreated(xml []byte) time.Time {
	m := libvirtCreationTime.FindSubmatch(xml)
	if m == nil {
		return time.Time{}
	}
	n, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

func (l *Libvirt) requireSnap(ctx context.Context, dom, snap string) error {
	if err := libvirtCheckName("snapshot", snap); err != nil {
		return err
	}
	names, err := l.snapNames(ctx, dom)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == snap {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrSnapshotNotFound, snap)
}

// Restore implements Host.
func (l *Libvirt) Restore(ctx context.Context, name, snap string) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	if err := l.requireSnap(ctx, dom, snap); err != nil {
		return err
	}
	_, err = l.virsh(ctx, "snapshot-revert", dom, snap)
	return err
}

// DeleteSnapshot implements Host.
func (l *Libvirt) DeleteSnapshot(ctx context.Context, name, snap string) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	if err := l.requireSnap(ctx, dom, snap); err != nil {
		return err
	}
	_, err = l.virsh(ctx, "snapshot-delete", dom, snap)
	return err
}

var (
	libvirtUUIDRe = regexp.MustCompile(`(?s)\s*<uuid>.*?</uuid>`)
	libvirtMACRe  = regexp.MustCompile(`(?s)\s*<mac\b[^>]*/>`)
	libvirtDescRe = regexp.MustCompile(`(?s)\s*<description>.*?</description>`)
	libvirtNameRe = regexp.MustCompile(`<name>[^<]*</name>`)
	// libvirtNVRAMRe matches the UEFI variable store, whose text is the file's
	// path, and captures its attributes.
	libvirtNVRAMRe = regexp.MustCompile(`(?s)<nvram\b([^>]*?)\s*(?:/>|>.*?</nvram>)`)
)

// libvirtCloneXML rewrites the dumpxml of a guest into the definition of its
// clone: a new domain name, labels and disk path, and no uuid, MAC address or
// UEFI variable file, so libvirt assigns fresh ones. A clone that kept the
// source's variable file would share it: both QEMU processes write it, and
// undefining either with --nvram deletes it under the other. With the path
// gone and the template kept, libvirt names a file after the clone's domain
// and fills it from the firmware's template at its first start.
func libvirtCloneXML(src, newDom, oldPath, newPath, tags string) string {
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	x := libvirtUUIDRe.ReplaceAllString(src, "")
	x = libvirtMACRe.ReplaceAllString(x, "")
	x = libvirtDescRe.ReplaceAllString(x, "")
	named := false
	x = libvirtNameRe.ReplaceAllStringFunc(x, func(m string) string {
		if named {
			return m // only the domain's own name changes, not a device's
		}
		named = true
		return "<name>" + esc(newDom) + "</name>\n  <description>" + libvirtTagsPrefix + esc(tags) + "</description>"
	})
	x = libvirtNVRAMRe.ReplaceAllString(x, "<nvram$1/>")
	return strings.ReplaceAll(x, esc(oldPath), esc(newPath))
}

// Clone implements Host. The new disk is a full copy made by libvirt.
func (l *Libvirt) Clone(ctx context.Context, name, newName string, labels Labels) error {
	src, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	if err := libvirtCheckName("guest", newName); err != nil {
		return err
	}
	exists, err := l.exists(ctx, newName)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: %q", ErrExists, newName)
	}
	xmlOut, err := l.virsh(ctx, "dumpxml", src, "--inactive")
	if err != nil {
		return err
	}
	oldPath, err := l.virsh(ctx, "vol-path", "--pool", l.pool, libvirtGuestVol(src))
	if err != nil {
		return err
	}
	dst := libvirtDomainFor(newName, libvirtHasTPM(xmlOut))
	newVol := libvirtGuestVol(dst)
	if _, err := l.virsh(ctx, "vol-clone", "--pool", l.pool, libvirtGuestVol(src), newVol); err != nil {
		return fmt.Errorf("copy disk: %w", err)
	}
	cleanup := func() {
		_, _ = l.virsh(context.WithoutCancel(ctx), "vol-delete", "--pool", l.pool, newVol)
	}
	newPath, err := l.virsh(ctx, "vol-path", "--pool", l.pool, newVol)
	if err != nil {
		cleanup()
		return err
	}
	doc := libvirtCloneXML(string(xmlOut), dst, strings.TrimSpace(string(oldPath)), strings.TrimSpace(string(newPath)), libvirtTags(newName, dst, labels))
	if err := l.withTemp(doc, func(p string) error {
		_, err := l.virsh(ctx, "define", p)
		return err
	}); err != nil {
		cleanup()
		return fmt.Errorf("define clone: %w", err)
	}
	return nil
}

// DialAgent implements Host: the guest's first serial port through
// `virsh console`, which libvirt relays over the connection (ssh or TLS).
func (l *Libvirt) DialAgent(ctx context.Context, name string) (io.ReadWriteCloser, error) {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return nil, err
	}
	if libvirtPassword.MatchString(l.uri) {
		return nil, errors.New("the libvirt URI carries a password; use ssh keys or the libvirt auth file")
	}
	return libvirtDialConsole(ctx, l, []string{"-c", l.uri, "console", dom, "--force"})
}

// Screenshot implements Host.
func (l *Libvirt) Screenshot(ctx context.Context, name string) ([]byte, error) {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return nil, err
	}
	data, err := l.grab(ctx, dom)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, []byte("\x89PNG")) {
		return data, nil
	}
	return qemu.PPMToPNG(bytes.NewReader(data))
}

func (l *Libvirt) grab(ctx context.Context, dom string) ([]byte, error) {
	f, err := os.CreateTemp("", "backroom-shot-*")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(path) }()
	if _, err := l.virsh(ctx, "screenshot", dom, path); err != nil {
		return nil, err
	}
	return os.ReadFile(path) //nolint:gosec // our own temp file
}

// libvirtDisplaySize reads the pixel size from a PPM or PNG screenshot.
func libvirtDisplaySize(data []byte) (w, h int, err error) {
	if bytes.HasPrefix(data, []byte("\x89PNG")) {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		return cfg.Width, cfg.Height, err
	}
	return qemu.PPMSize(bytes.NewReader(data))
}

// libvirtQMP runs QMP commands through virsh qemu-monitor-command.
type libvirtQMP struct {
	ctx context.Context //nolint:containedctx // adapts the context-free qemu.Executor interface
	l   *Libvirt
	dom string
}

var _ qemu.Executor = libvirtQMP{}

// Execute implements qemu.Executor.
func (q libvirtQMP) Execute(command string, args any) (json.RawMessage, error) {
	req := map[string]any{"execute": command}
	if args != nil {
		req["arguments"] = args
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := q.l.virsh(q.ctx, "qemu-monitor-command", q.dom, string(body))
	if err != nil {
		return nil, err
	}
	var resp struct {
		Return json.RawMessage `json:"return"`
		Error  *struct {
			Desc string `json:"desc"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("qemu monitor reply: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("qemu %s: %s", command, resp.Error.Desc)
	}
	return resp.Return, nil
}

// Input implements Host through QMP, so it reaches the guest's own keyboard
// and tablet and never the host's.
func (l *Libvirt) Input(ctx context.Context, name string, ev InputEvent) error {
	dom, err := l.guestDomain(ctx, name)
	if err != nil {
		return err
	}
	q := libvirtQMP{ctx: ctx, l: l, dom: dom}
	switch ev.Kind {
	case input.KindKey:
		return qemu.SendKeySpec(q, ev.Keys)
	case input.KindType:
		return qemu.SendText(q, ev.Keys, l.typePause)
	case input.KindClick, input.KindMove:
	default:
		return fmt.Errorf("unknown input kind %q", ev.Kind)
	}
	data, err := l.grab(ctx, dom)
	if err != nil {
		return err
	}
	w, h, err := libvirtDisplaySize(data)
	if err != nil {
		return err
	}
	button := ""
	if ev.Kind == input.KindClick {
		button = ev.Button
		if button == "" {
			button = input.ButtonLeft
		}
	}
	return qemu.SendPointer(q, ev.X, ev.Y, w, h, button)
}
