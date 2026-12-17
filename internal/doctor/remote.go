package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/remote"
)

// remoteTimeout bounds the whole look at a hypervisor, which is several calls
// (version, node, three storages, the guest list); a lab host that does not
// answer must not hang `doctor`. A busy Proxmox node can take 15s for one
// storage status, so each call has its own limit in the driver and this is
// only the backstop over all of them.
const remoteTimeout = 3 * time.Minute

// RemoteProbe is what the host found when it looked at one remote kind: the
// settings, then the control plane they point at. It never holds a secret.
type RemoteProbe struct {
	// Configured is false when no setting for the kind exists at all.
	Configured bool
	// Err says why the settings are unusable (incomplete, unreadable).
	Err error
	// Origin is "environment" or "credentials file".
	Origin string
	// Insecure is the explicit opt-out of TLS verification; Pinned and CAFile
	// say how the certificate is trusted instead of through the system roots.
	Insecure, Pinned, CAFile bool
	// TTL is the default lifetime of new guests; zero means they never expire.
	TTL time.Duration
	// CheckErr is the outcome of asking the hypervisor; nil means it answered.
	CheckErr error
	// ListErr is why the guests could not be listed after Check passed.
	ListErr error
	// Guests are the backroom guests on the hypervisor, whoever made them.
	Guests []remote.Guest
	// Now is the time the expiry was judged at.
	Now time.Time
}

// isRemote reports whether name is a remote driver.
func isRemote(name string) bool {
	return name == config.BackendProxmox || name == config.BackendLibvirt
}

// remoteBackends reports the remote drivers this host has settings for. A kind
// with no settings is left out of the host-wide report, so a laptop that never
// uses a lab sees no noise; `doctor --config` always checks the one it needs.
func remoteBackends(ctx context.Context, h Host) []Backend {
	var out []Backend
	for _, kind := range []string{config.BackendProxmox, config.BackendLibvirt} {
		probe := h.Remote(ctx, kind)
		if !probe.Configured && probe.Err == nil {
			continue
		}
		out = append(out, finish(kind, false, checkRemote(h, kind, probe)))
	}
	return out
}

func envHint(kind string) string {
	if kind == config.BackendLibvirt {
		return "export BACKROOM_LIBVIRT_URI=qemu+ssh://user@host/system, or set " + remote.EnvCredentials + " to a 0600 YAML file with a libvirt section"
	}
	return "export BACKROOM_PROXMOX_URL, BACKROOM_PROXMOX_TOKEN_ID, BACKROOM_PROXMOX_TOKEN_SECRET (or ..._SECRET_FILE), BACKROOM_PROXMOX_NODE and BACKROOM_PROXMOX_STORAGE, or set " +
		remote.EnvCredentials + " to a 0600 YAML file with a proxmox section"
}

// checkRemote is the check list for one remote kind.
func checkRemote(h Host, kind string, p RemoteProbe) []Check {
	var checks []Check
	switch {
	case p.Err != nil:
		return []Check{missing("settings", p.Err.Error(), envHint(kind))}
	case !p.Configured:
		return []Check{missing("settings", "no "+kind+" settings found in the environment or "+remote.EnvCredentials, envHint(kind))}
	}
	checks = append(checks, ok("settings", "read from the "+p.Origin+"; credentials are never written to backroom.yaml"))
	if kind == config.BackendLibvirt {
		checks = append(checks, tool(h, "virsh", virshHint(h)))
		if h.OS() == "windows" {
			checks = append(checks, missing("host-os", "the libvirt driver reaches the guest agent through a pty, which Windows lacks", "run backroom on Linux or macOS for libvirt, or use the proxmox backend"))
		}
	}
	if kind == config.BackendProxmox {
		checks = append(checks, tlsCheck(p))
	}
	if p.CheckErr != nil {
		checks = append(checks, missing("control-plane", p.CheckErr.Error(), controlHint(kind)))
		return checks
	}
	checks = append(checks, ok("control-plane", "the "+kind+" control plane answers and accepts the credentials"), kernelBootCheck(kind))
	if p.ListErr != nil {
		checks = append(checks, optional(missing("leaked-guests", "could not list guests: "+p.ListErr.Error(), "give the credentials read access to guests"), "finding leaked guests"))
		return checks
	}
	checks = append(checks, leakCheck(p))
	return checks
}

func tlsCheck(p RemoteProbe) Check {
	switch {
	case p.Insecure:
		return optional(missing("tls", "certificate verification is OFF (BACKROOM_PROXMOX_INSECURE): anyone on the path can read the API token", "pin the certificate with BACKROOM_PROXMOX_FINGERPRINT or trust its CA with BACKROOM_PROXMOX_CA_FILE and remove the INSECURE setting"), "a trusted control plane")
	case p.Pinned:
		return ok("tls", "the server certificate is pinned by its SHA-256 fingerprint")
	case p.CAFile:
		return ok("tls", "the server certificate is verified against the configured CA file")
	}
	return ok("tls", "the server certificate is verified against the system roots")
}

func controlHint(kind string) string {
	if kind == config.BackendLibvirt {
		return "check the URI, the ssh key or TLS client certificate, and run: virsh -c \"$BACKROOM_LIBVIRT_URI\" version"
	}
	return "check the URL, the token (Datastore.AllocateSpace, Datastore.AllocateTemplate, VM.Allocate, VM.Config.*, VM.PowerMgmt, VM.Console, VM.Snapshot privileges), the certificate settings, " +
		"and the storages: the import storage needs the Import content type, and the import working storage (BACKROOM_PROXMOX_IMPORT_WORKING_STORAGE, default the import storage) a file based storage with Disk image content"
}

func virshHint(h Host) string {
	if h.OS() == "darwin" {
		return "brew install libvirt"
	}
	return "install libvirt-clients (Debian, Ubuntu) or libvirt-client (Fedora)"
}

// leakCheck warns about expired guests: ones a crashed or killed run left on
// shared capacity. A sweep is `backroom reap`.
func leakCheck(p RemoteProbe) Check {
	now := p.Now
	if now.IsZero() {
		now = time.Now()
	}
	var names []string
	for _, g := range p.Guests {
		if g.Labels.Expired(now) {
			names = append(names, g.Name)
		}
	}
	if len(names) == 0 {
		return ok("leaked-guests", fmt.Sprintf("%d backroom guest(s), none past their TTL", len(p.Guests)))
	}
	detail := fmt.Sprintf("%d guest(s) are past their TTL: %s", len(names), strings.Join(first(names, 5), ", "))
	return optional(missing("leaked-guests", detail, "backroom reap --dry-run, then backroom reap"), "cleaning up leaked guests")
}

func first(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(s[:n:n], fmt.Sprintf("and %d more", len(s)-n))
}

// remoteBundleProblem mirrors what the remote drivers refuse at create time.
func remoteBundleProblem(backend string, m *image.Manifest) string {
	switch {
	case m.Disk == "" && m.Kernel != "" && backend == config.BackendProxmox:
		return "proxmox cannot boot a bare kernel and initramfs: " + remote.ProxmoxKernelBootReason
	case m.Disk == "" && m.Kernel != "" && strings.Contains(m.Cmdline, "console=ttyS0"):
		return "the kernel command line sends the console to ttyS0, the port the guest agent uses; use console=tty0"
	case m.Disk == "" && m.Kernel != "":
		return ""
	case m.Disk == "":
		return backend + " needs a disk or a kernel to boot"
	case m.DiskFormat != "qcow2" && m.DiskFormat != "raw":
		return backend + " needs a qcow2 or raw disk; this image has a " + m.DiskFormat + " disk"
	case m.Arch != "amd64" && backend == config.BackendLibvirt && m.GuestOS() == "windows":
		return "libvirt does not run Windows arm64 guests: the arm64 virt machine has no SATA controller and the agent's virtio-serial port is not reachable through virsh console (issue 114)"
	case m.Arch != "amd64" && backend != config.BackendLibvirt:
		return fmt.Sprintf("%s runs amd64 guests only; this image is %s/%s", backend, m.GuestOS(), m.Arch)
	}
	return ""
}

// kernelBootCheck says whether the remote kind boots a kernel-only bundle such
// as images/minimal, and for Proxmox why it never does.
func kernelBootCheck(kind string) Check {
	if kind == config.BackendLibvirt {
		return ok("kernel-boot", "a kernel-only bundle (images/minimal) boots: the kernel and initramfs are uploaded as pool volumes")
	}
	return optional(missing("kernel-boot", "a kernel-only bundle (images/minimal) cannot run on proxmox: "+remote.ProxmoxKernelBootReason, "build a disk image: make linux-amd64-disk-image, then backroom image import"), "kernel-only images")
}

// answers reports whether the hypervisor was reached and took the credentials.
func (p RemoteProbe) answers() bool {
	return p.Configured && p.Err == nil && p.CheckErr == nil
}

// remoteGuestCheck asks the hypervisor whether it can run the image's guest.
// It runs only when the control plane answered, since the probe would fail
// for the same reason.
func remoteGuestCheck(ctx context.Context, h Host, kind string, probe RemoteProbe, guestOS, arch string) []Check {
	if !probe.answers() {
		return nil
	}
	if err := h.RemoteGuest(ctx, kind, guestOS, arch); err != nil {
		return []Check{missing("guest-support", err.Error(), guestHint(kind, guestOS, err))}
	}
	return []Check{ok("guest-support", fmt.Sprintf("the %s host can run %s/%s guests", kind, guestOS, arch))}
}

func guestHint(kind, guestOS string, err error) string {
	if errors.Is(err, remote.ErrTokenConsole) {
		return "update the node's packages: apt update && apt install pve-xtermjs pve-manager"
	}
	if kind == config.BackendLibvirt {
		return "on the libvirt host install qemu-system for the guest architecture, UEFI firmware (edk2-ovmf, edk2-aarch64) and, for Windows, swtpm and swtpm-tools"
	}
	if guestOS == "windows" {
		return "use a Proxmox VE 8.2+ node with the q35 machine type and the pve-edk2-firmware package"
	}
	return "run arm64 guests on a libvirt host"
}
