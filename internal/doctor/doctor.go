// Package doctor checks whether each backend can run on this host and says
// what to install or enable when it cannot. It only reads the host; it never
// changes anything.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/qemu"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// Result of one check.
const (
	StatusOK   = "ok"   // satisfied
	StatusWarn = "warn" // an optional part is missing; the backend still works
	StatusFail = "fail" // a required part is missing; the backend cannot run
)

// Check is one requirement of a backend.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Required is false for parts that only some guests or workflows need.
	Required bool `json:"required"`
	// For says what an optional check is needed for.
	For    string `json:"for,omitempty"`
	Detail string `json:"detail"`
	// Hint is the exact command or step that fixes a missing requirement.
	Hint string `json:"hint,omitempty"`
}

// Backend is the verdict for one driver on this host.
type Backend struct {
	Name    string `json:"name"`
	Default bool   `json:"default"`
	Ready   bool   `json:"ready"`
	// Reason says why the backend is not ready; empty when it is.
	Reason string  `json:"reason,omitempty"`
	Checks []Check `json:"checks"`
}

// Report is the whole preflight.
type Report struct {
	OS       string    `json:"os"`
	Arch     string    `json:"arch"`
	Ready    bool      `json:"ready"`
	Backends []Backend `json:"backends"`
	// Config is set when the report is scoped to a definition.
	Config *Scope `json:"config,omitempty"`
}

const (
	minMacOS = 13
	vzEntKey = "com.apple.security.virtualization"
	// timeout bounds the external commands the macOS checks run.
	timeout = 15 * time.Second
	// hypervTimeout bounds the Hyper-V query; a cold powershell.exe start is slow.
	hypervTimeout = 60 * time.Second
	forWin        = "Windows guests"
	forArm        = "arm64 guests"
	forBld        = "building Windows images"
	forX86        = "amd64 guests"
)

// Run checks every backend this host's OS offers. Report.Ready is true when
// at least one of them is ready.
func Run(ctx context.Context, h Host) Report {
	r := Report{OS: h.OS(), Arch: h.Arch()}
	switch h.OS() {
	case "linux":
		r.Backends = []Backend{
			finish(config.BackendQEMU, true, checkQEMU(ctx, h)),
			finish(config.BackendFirecracker, false, checkFirecracker(ctx, h, true)),
		}
		r.Backends = append(r.Backends, desktopBackends(ctx, h)...)
	case "darwin":
		r.Backends = []Backend{
			finish(config.BackendVZ, true, checkVZ(ctx, h)),
			finish(config.BackendQEMU, false, checkQEMU(ctx, h)),
			finish(config.BackendContainer, false, checkContainer(ctx, h)),
			finish(config.BackendUTM, false, checkUTM(ctx, h)),
		}
		r.Backends = append(r.Backends, desktopBackends(ctx, h)...)
	case "windows":
		r.Backends = []Backend{
			finish(config.BackendHyperV, true, checkHyperV(ctx, h)),
			finish(config.BackendWSL2, false, checkWSL2(ctx, h)),
		}
		r.Backends = append(r.Backends, desktopBackends(ctx, h)...)
	default:
		r.Backends = []Backend{{
			Name: "none", Default: true, Checks: []Check{},
			Reason: fmt.Sprintf("backroom has no backend for %s", h.OS()),
		}}
	}
	r.Backends = append(r.Backends, remoteBackends(ctx, h)...)
	for _, b := range r.Backends {
		r.Ready = r.Ready || b.Ready
	}
	return r
}

// desktopBackends are the VirtualBox and VMware verdicts. They are never the
// default: they are the fallback where the native hypervisor is unavailable.
func desktopBackends(ctx context.Context, h Host) []Backend {
	return []Backend{
		finish(config.BackendVirtualBox, false, checkVirtualBox(ctx, h, nil)),
		finish(config.BackendVMware, false, checkVMware(h, nil)),
	}
}

// finish derives Ready and Reason from the checks.
func finish(name string, def bool, checks []Check) Backend {
	b := Backend{Name: name, Default: def, Ready: true, Checks: checks}
	var why []string
	for _, c := range checks {
		if c.Required && c.Status == StatusFail {
			b.Ready = false
			why = append(why, c.Name+": "+c.Detail)
		}
	}
	b.Reason = strings.Join(why, "; ")
	return b
}

func ok(name, detail string) Check {
	return Check{Name: name, Status: StatusOK, Required: true, Detail: detail}
}

func missing(name, detail, hint string) Check {
	return Check{Name: name, Status: StatusFail, Required: true, Detail: detail, Hint: hint}
}

// optional turns a check into one that only warns.
func optional(c Check, use string) Check {
	c.Required, c.For = false, use
	if c.Status == StatusFail {
		c.Status = StatusWarn
	}
	return c
}

// tool checks that name is on PATH.
func tool(h Host, name, hint string) Check {
	p, err := h.LookPath(name)
	if err != nil {
		return missing(name, name+" not found on PATH", hint)
	}
	return ok(name, p)
}

// minContainerMacOS is the oldest macOS that runs Apple's container tool: it
// needs the networking of macOS 26.
const minContainerMacOS = 26

// containerHint says how to get the container tool.
const containerHint = "download the signed installer from https://github.com/apple/container/releases and run it, then `container system start`"

// checkContainer is the check list for the container backend: Apple silicon,
// macOS 26, the container tool and its running system services.
func checkContainer(ctx context.Context, h Host) []Check {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var checks []Check
	if h.Arch() != "arm64" {
		checks = append(checks, missing("apple-silicon", "the container backend needs an Apple silicon Mac, this is "+h.Arch(), "use the qemu backend or another host"))
	} else {
		checks = append(checks, ok("apple-silicon", "arm64"))
	}
	checks = append(checks, containerMacOSCheck(ctx, h))
	tool, path := "container", h.Getenv("BACKROOM_CONTAINER")
	if path != "" {
		tool = path
		if !h.Exists(path) {
			return append(checks, missing("container", "BACKROOM_CONTAINER="+path+" does not exist", containerHint))
		}
	} else {
		var err error
		if path, err = h.LookPath("container"); err != nil {
			return append(checks, missing("container", "container not found on PATH", containerHint))
		}
	}
	checks = append(checks, ok("container", path))
	if out, err := h.Output(ctx, tool, "system", "status"); err != nil {
		detail := "the container system services are not running"
		if t := strings.TrimSpace(out); t != "" {
			detail += ": " + t
		}
		checks = append(checks, missing("container-system", detail, "container system start"))
	} else {
		checks = append(checks, ok("container-system", "running"))
	}
	return checks
}

func containerMacOSCheck(ctx context.Context, h Host) Check {
	out, err := h.Output(ctx, "sw_vers", "-productVersion")
	ver := strings.TrimSpace(out)
	if err != nil || ver == "" {
		return missing("macos-version", "could not read the macOS version with sw_vers", "")
	}
	major, _ := strconv.Atoi(strings.SplitN(ver, ".", 2)[0])
	if major < minContainerMacOS {
		return missing("macos-version", fmt.Sprintf("macOS %s is too old for the container tool, need %d or newer", ver, minContainerMacOS), "update macOS")
	}
	return ok("macos-version", "macOS "+ver)
}

func checkQEMU(ctx context.Context, h Host) []Check {
	linux := h.OS() == "linux"
	native, other, otherFor := qemu.Binary, qemu.BinaryARM64, forArm
	if h.Arch() == "arm64" {
		native, other, otherFor = other, native, forX86
	}
	var checks []Check
	nat := tool(h, native, qemuHint(h, native))
	checks = append(checks, nat)
	// The other architecture only matters when a guest asks for it, and a
	// Mac runs arm64 guests only (Windows 11 ARM64, arm64 Linux).
	if linux {
		checks = append(checks, optional(tool(h, other, qemuHint(h, other)), otherFor))
	}
	checks = append(checks, tool(h, "qemu-img", qemuHint(h, "qemu-img")))
	if linux {
		checks = append(checks, kvmCheck(h))
	}
	if nat.Status == StatusOK {
		checks = append(checks, saveStateQEMU(ctx, h, native))
	}
	checks = append(checks, optional(tool(h, "swtpm", swtpmHint(h)), forWin))
	if h.OS() == "darwin" {
		checks = append(checks, optional(uefiCheck(h, nat), forWin))
	}
	if linux && native == qemu.Binary {
		checks = append(checks, optional(ovmfCheck(h, nat), forWin))
	}
	checks = append(checks, optional(tool(h, "packer", packerHint(h)), forBld))
	return checks
}

// minUTMMajor is the first UTM release with the scripting interface the utm
// driver needs: screen capture, input automation, snapshots, port forwards.
const minUTMMajor = 5

// utmApps are where UTM.app is looked for; the user's own Applications folder
// is tried second.
func utmApps(h Host) []string {
	apps := []string{"/Applications/UTM.app"}
	if home := h.Getenv("HOME"); home != "" {
		apps = append(apps, filepath.Join(home, "Applications", "UTM.app"))
	}
	return apps
}

// checkUTM is what the utm driver needs on a Mac: osascript (it drives UTM
// through AppleScript) and UTM.app of a release with that scripting interface.
func checkUTM(ctx context.Context, h Host) []Check {
	const hint = "brew install --cask utm  # or download UTM from https://mac.getutm.app"
	checks := []Check{tool(h, "osascript", "osascript ships with macOS; check PATH")}
	app := ""
	for _, p := range utmApps(h) {
		if h.Exists(p) {
			app = p
			break
		}
	}
	if app == "" {
		return append(checks, missing("utm", "UTM.app not found in /Applications or ~/Applications", hint))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := h.Output(ctx, "defaults", "read", filepath.Join(app, "Contents", "Info"), "CFBundleShortVersionString")
	ver := strings.TrimSpace(out)
	major, convErr := strconv.Atoi(strings.SplitN(ver, ".", 2)[0])
	switch {
	case err != nil || convErr != nil:
		return append(checks, missing("utm", app+" has no readable version", hint))
	case major < minUTMMajor:
		return append(checks, missing("utm", fmt.Sprintf("UTM %s is too old, the utm driver needs %d or newer", ver, minUTMMajor), "brew upgrade --cask utm"))
	}
	return append(checks, ok("utm", "UTM "+ver+" at "+app))
}

// kvmCheck reports /dev/kvm. Without it the guest runs under TCG, which works
// but is slow, so it only warns.
func kvmCheck(h Host) Check {
	const dev = "/dev/kvm"
	err := h.OpenRW(dev)
	c := Check{Name: "kvm", Status: StatusOK, Detail: dev + " is usable, guests run with KVM"}
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		c.Status = StatusWarn
		c.Detail = dev + " does not exist, guests run under slow software emulation (TCG)"
		c.Hint = "enable virtualization (VT-x or AMD-V) in the firmware, then `sudo modprobe kvm_intel` or `sudo modprobe kvm_amd`"
	default:
		c.Status = StatusWarn
		c.Detail = dev + " is not accessible (" + errText(err) + "), guests run under slow software emulation (TCG)"
		c.Hint = "sudo usermod -aG kvm \"$USER\"  # then sign out and in"
	}
	c.For = "hardware acceleration"
	return c
}

func uefiCheck(h Host, qemuBin Check) Check {
	bin := ""
	if qemuBin.Status == StatusOK {
		bin = qemuBin.Detail
	}
	code, _, err := h.FindUEFI(bin)
	if err != nil {
		install := "brew install qemu  # ships edk2-aarch64-code.fd"
		if h.OS() != "darwin" {
			install = "sudo apt install qemu-efi-aarch64  # Fedora: sudo dnf install edk2-aarch64"
		}
		return missing("uefi-firmware", "arm64 UEFI firmware (edk2) not found", install+"; or set "+qemu.EnvUEFICode+" and "+qemu.EnvUEFIVars)
	}
	return ok("uefi-firmware", code)
}

func ovmfCheck(h Host, qemuBin Check) Check {
	bin := ""
	if qemuBin.Status == StatusOK {
		bin = qemuBin.Detail
	}
	code, _, err := h.FindOVMF(bin)
	if err != nil {
		install := "brew install qemu  # ships edk2-x86_64-code.fd"
		if h.OS() != "darwin" {
			install = "sudo apt install ovmf  # Fedora: sudo dnf install edk2-ovmf"
		}
		return missing("uefi-firmware", "x86-64 UEFI firmware (OVMF) not found", install+"; or set "+qemu.EnvOVMFCode+" and "+qemu.EnvOVMFVars)
	}
	return ok("uefi-firmware", code)
}

func checkVZ(ctx context.Context, h Host) []Check {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var checks []Check
	if h.Arch() != "arm64" {
		checks = append(checks, missing("apple-silicon", "the vz backend needs an Apple silicon Mac, this is "+h.Arch(), "use the qemu backend or another host"))
	} else {
		checks = append(checks, ok("apple-silicon", "arm64"))
	}
	checks = append(checks, macOSCheck(ctx, h))
	host, hostCheck := vzHost(h)
	checks = append(checks, hostCheck)
	if host != "" {
		checks = append(checks, entitlementCheck(ctx, h, host))
	}
	checks = append(checks, saveStateVZ(ctx, h))
	if h.Arch() == "arm64" {
		checks = append(checks, rosettaCheck(h))
	}
	return checks
}

func macOSCheck(ctx context.Context, h Host) Check {
	out, err := h.Output(ctx, "sw_vers", "-productVersion")
	ver := strings.TrimSpace(out)
	if err != nil || ver == "" {
		return missing("macos-version", "could not read the macOS version with sw_vers", "")
	}
	major, _ := strconv.Atoi(strings.SplitN(ver, ".", 2)[0])
	if major < minMacOS {
		return missing("macos-version", fmt.Sprintf("macOS %s is too old, need %d or newer", ver, minMacOS), "update macOS")
	}
	return ok("macos-version", "macOS "+ver)
}

// vzHost finds backroom-vzhost the way the driver does: $BACKROOM_VZHOST,
// next to this executable, then PATH.
func vzHost(h Host) (string, Check) {
	const hint = "make build  # builds and signs bin/backroom-vzhost; keep it next to backroom or set BACKROOM_VZHOST"
	if p := h.Getenv("BACKROOM_VZHOST"); p != "" {
		if !h.Exists(p) {
			return "", missing("backroom-vzhost", "BACKROOM_VZHOST="+p+" does not exist", hint)
		}
		return p, ok("backroom-vzhost", p)
	}
	if self, err := h.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(self), "backroom-vzhost"); h.Exists(p) {
			return p, ok("backroom-vzhost", p)
		}
	}
	if p, err := h.LookPath("backroom-vzhost"); err == nil {
		return p, ok("backroom-vzhost", p)
	}
	return "", missing("backroom-vzhost", "backroom-vzhost not found next to backroom or on PATH", hint)
}

// entitlementCheck reads the code signature of backroom-vzhost; without the
// virtualization entitlement the framework refuses to start a guest.
func entitlementCheck(ctx context.Context, h Host, host string) Check {
	const hint = "codesign --force --entitlements packaging/vz.entitlements -s - " + "<path to backroom-vzhost>  # or rebuild with make build"
	out, err := h.Output(ctx, "codesign", "-d", "--entitlements", ":-", host)
	if err != nil && !strings.Contains(out, vzEntKey) {
		return missing("vz-entitlement", host+" is unsigned or unreadable ("+errText(err)+")", hint)
	}
	if !strings.Contains(out, vzEntKey) {
		return missing("vz-entitlement", host+" is signed without "+vzEntKey, hint)
	}
	return ok("vz-entitlement", vzEntKey+" on "+host)
}

const rosettaRuntime = "/Library/Apple/usr/libexec/oah/libRosettaRuntime"

// rosettaCheck is informational: backroom does not set Rosetta up for guests
// yet, but x86-64 tools on the host and in future guests need it.
func rosettaCheck(h Host) Check {
	if h.Exists(rosettaRuntime) {
		return Check{Name: "rosetta", Status: StatusOK, For: "amd64 binaries in arm64 guests", Detail: "installed"}
	}
	return Check{
		Name: "rosetta", Status: StatusWarn, For: "amd64 binaries in arm64 guests",
		Detail: "Rosetta 2 is not installed", Hint: "softwareupdate --install-rosetta --agree-to-license",
	}
}

func checkHyperV(ctx context.Context, h Host) []Check {
	const feature = "Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All  # elevated PowerShell, then reboot"
	var checks []Check
	if _, err := h.LookPath("powershell.exe"); err != nil {
		checks = append(checks, missing("powershell", "powershell.exe not found on PATH", "install Windows PowerShell 5.1"))
		return checks
	}
	checks = append(checks, ok("powershell", "powershell.exe"))
	ctx, cancel := context.WithTimeout(ctx, hypervTimeout)
	defer cancel()
	p, err := h.HyperV(ctx)
	if err != nil {
		return append(checks, missing("hyper-v", "could not query Hyper-V: "+errText(err), feature))
	}
	if p.ServiceRunning {
		checks = append(checks, ok("hyper-v", "the Hyper-V Virtual Machine Management service (vmms) is running"))
	} else {
		checks = append(checks, missing("hyper-v", "the Hyper-V role is not installed or vmms is not running", feature))
	}
	if p.CanManage {
		checks = append(checks, ok("hyper-v-access", "running as Administrator or a Hyper-V Administrators member"))
	} else {
		checks = append(checks, missing("hyper-v-access", "not running as Administrator or a member of Hyper-V Administrators",
			"run backroom from an elevated shell, or `net localgroup \"Hyper-V Administrators\" %USERNAME% /add` then sign out and in"))
	}
	return checks
}

// checkWSL2 checks that wsl.exe exists and that WSL answers. Importing a distro
// with --version 2 is what fails when virtualization is off, which a check
// cannot see without changing anything, so the hint on that error is in
// docs/backends/wsl2.md.
func checkWSL2(ctx context.Context, h Host) []Check {
	const install = "wsl --install --no-distribution  # elevated PowerShell, then reboot"
	exe, err := h.LookPath("wsl.exe")
	if err != nil {
		return []Check{missing("wsl", "wsl.exe not found on PATH; Windows Subsystem for Linux is not installed", install)}
	}
	checks := []Check{ok("wsl", exe)}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := h.Output(ctx, "wsl.exe", "--status")
	if err != nil {
		detail := "`wsl --status` failed (" + errText(err) + ")"
		if t := strings.TrimSpace(wsl.Decode([]byte(out))); t != "" {
			detail += ": " + firstLine(t)
		}
		return append(checks, missing("wsl-status", detail, install+"; or `wsl --update`"))
	}
	return append(checks, ok("wsl-status", "WSL answers `wsl --status`"))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

func qemuHint(h Host, bin string) string {
	if h.OS() == "darwin" {
		return "brew install qemu"
	}
	pkg := map[string]string{
		qemu.Binary:      "qemu-system-x86",
		qemu.BinaryARM64: "qemu-system-arm",
		"qemu-img":       "qemu-utils",
	}[bin]
	fedora := map[string]string{
		qemu.Binary:      "qemu-system-x86-core",
		qemu.BinaryARM64: "qemu-system-aarch64-core",
		"qemu-img":       "qemu-img",
	}[bin]
	return "sudo apt install " + pkg + "  # Fedora: sudo dnf install " + fedora
}

func swtpmHint(h Host) string {
	if h.OS() == "darwin" {
		return "brew install swtpm"
	}
	return "sudo apt install swtpm  # Fedora: sudo dnf install swtpm"
}

func packerHint(h Host) string {
	if h.OS() == "darwin" {
		return "brew tap hashicorp/tap && brew install hashicorp/tap/packer"
	}
	return "see https://developer.hashicorp.com/packer/install"
}

func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
