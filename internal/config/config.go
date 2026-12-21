// Package config defines the declarative VM definition file (backroom.yaml).
//
// The file describes how a VM is customized. It references a base image by
// name and tag or digest but never contains or distributes the image itself.
package config

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// CurrentVersion is the only supported schema version.
const CurrentVersion = 1

// DefaultFile is the file name searched for when no path is given.
const DefaultFile = "backroom.yaml"

// Config is the in-memory form of a backroom.yaml file.
type Config struct {
	Version int    `yaml:"version" json:"version"`
	Name    string `yaml:"name" json:"name"`
	// Backend optionally selects the driver for this guest: vz, hyperv, qemu,
	// container, firecracker, wsl2, utm, proxmox or libvirt. Empty means the platform default (vz on
	// macOS, hyperv on Windows, qemu on Linux). Windows guests on macOS use
	// qemu; Linux guests on Windows can use wsl2.
	// proxmox and libvirt run the guest on a remote hypervisor; where that is
	// and how to log in come from the environment, never from this file.
	Backend   string    `yaml:"backend,omitempty" json:"backend,omitempty"`
	Image     ImageRef  `yaml:"image" json:"image"`
	Resources Resources `yaml:"resources" json:"resources"`
	Mounts    []Mount   `yaml:"mounts,omitempty" json:"mounts,omitempty"`
	Ports     []Port    `yaml:"ports,omitempty" json:"ports,omitempty"`
	// Network sets how the guest reaches the network: nat (the default) or none.
	Network Network `yaml:"network,omitempty" json:"network,omitzero"`
	// Display is the guest's screen size and density.
	Display   Display     `yaml:"display,omitempty" json:"display,omitzero"`
	Provision []Provision `yaml:"provision,omitempty" json:"provision,omitempty"`
	// Secrets are named values read from the host when a command runs. The
	// file only references where a value lives; it never holds the value.
	Secrets []Secret `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	// Env, Workdir and User are the defaults exec applies to every command.
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Workdir string            `yaml:"workdir,omitempty" json:"workdir,omitempty"`
	User    string            `yaml:"user,omitempty" json:"user,omitempty"`
	// Ready is the probe `up --wait` runs until the guest is usable.
	Ready *Ready `yaml:"ready,omitempty" json:"ready,omitempty"`
	// StopTimeout is how long `down` lets the guest OS shut down cleanly
	// before forcing it off. Zero keeps each driver's default.
	StopTimeout Duration `yaml:"stop_timeout,omitempty" json:"stop_timeout,omitempty"`
}

// Backend names accepted by Config.Backend.
const (
	BackendVZ     = "vz"
	BackendHyperV = "hyperv"
	BackendQEMU   = "qemu"
	BackendWSL2   = "wsl2"
	// BackendContainer runs a Linux guest as a container of Apple's
	// container CLI, a lightweight VM per container (macOS 26, Apple silicon).
	BackendContainer = "container"
	// BackendFirecracker boots Linux microVMs on a Linux KVM host.
	BackendFirecracker = "firecracker"
	// BackendVirtualBox and BackendVMware drive the desktop hypervisors through
	// VBoxManage and vmrun, on any host that has them.
	BackendVirtualBox = "virtualbox"
	BackendVMware     = "vmware"
	// BackendUTM drives UTM on macOS.
	BackendUTM = "utm"
	// BackendProxmox and BackendLibvirt are the remote drivers (decision 0033).
	BackendProxmox = "proxmox"
	BackendLibvirt = "libvirt"
)

// Backends lists every name Config.Backend accepts, in the order messages name
// them. A new driver goes here, so validation knows it and the tests that cover
// every driver fail until they cover it too.
var Backends = []string{
	BackendVZ, BackendHyperV, BackendQEMU, BackendContainer, BackendFirecracker, BackendWSL2,
	BackendVirtualBox, BackendVMware, BackendUTM, BackendProxmox, BackendLibvirt,
}

// Network modes accepted by Network.Mode.
const (
	// NetworkNAT gives the guest a NAT network: it reaches the outside world
	// and the host can reach it only through port forwards. The default.
	NetworkNAT = "nat"
	// NetworkNone gives the guest no network device at all. The guest agent
	// does not use the network, so exec, cp and the rest still work.
	NetworkNone = "none"
)

// Network is the guest's network setup.
type Network struct {
	// Mode is NetworkNAT or NetworkNone. Empty means NetworkNAT.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// EffectiveMode returns the mode with the default applied.
func (n Network) EffectiveMode() string {
	if n.Mode == "" {
		return NetworkNAT
	}
	return n.Mode
}

// IsZero reports whether the section is unset, so omitzero drops it.
func (n Network) IsZero() bool { return n.Mode == "" }

// ImageRef points at a base image in the local image store. At least one of
// Tag or Digest is required; Digest pins the image content exactly.
type ImageRef struct {
	Name   string `yaml:"name" json:"name"`
	Tag    string `yaml:"tag,omitempty" json:"tag,omitempty"`
	Digest string `yaml:"digest,omitempty" json:"digest,omitempty"`
}

// Resources are the compute resources given to the VM.
type Resources struct {
	CPUs   int  `yaml:"cpus" json:"cpus"`
	Memory Size `yaml:"memory" json:"memory"`
	Disk   Size `yaml:"disk" json:"disk"`
	// DiskOmitted says that the definition has no resources.disk, so Disk is the
	// default and not a size somebody asked for. Parse sets it.
	DiskOmitted bool `yaml:"-" json:"-"`
}

// Mount modes accepted by Mount.Mode.
const (
	// MountShare exposes the host directory live: changes show on both sides.
	MountShare = "share"
	// MountCopy copies the host directory into the guest once, on first boot.
	// Later changes on either side stay on that side.
	MountCopy = "copy"
)

// Mount brings a host directory into the guest.
type Mount struct {
	// Source is a host directory. It may use $VAR or ${VAR} for a defined host
	// environment variable (never a secret); $$ is a literal dollar sign.
	Source string `yaml:"source" json:"source"`
	// Target is an absolute guest path: /dir on any guest, or C:\dir (C:/dir)
	// on a Windows guest, where only copy mounts work.
	Target string `yaml:"target" json:"target"`
	// Mode is "share" (the default) or "copy".
	Mode     string `yaml:"mode,omitempty" json:"mode,omitempty"`
	ReadOnly bool   `yaml:"readonly,omitempty" json:"readonly,omitempty"`
	// Owner makes the copied tree belong to this guest account, as `chown -R`
	// reads it: a name, a numeric id, or user:group. Only for mode copy on a
	// Linux guest, and not on vz, which refuses it; without it the copy belongs
	// to the agent's account (root).
	Owner string `yaml:"owner,omitempty" json:"owner,omitempty"`
}

// Port forwards host ports to guest ports. Host and Guest are each a port or
// a range of the same length, for example 8000-8010 to 9000-9010.
type Port struct {
	Host     PortRange `yaml:"host" json:"host"`
	Guest    PortRange `yaml:"guest" json:"guest"`
	Protocol string    `yaml:"protocol,omitempty" json:"protocol,omitempty"`
}

// Shells accepted by Provision.Shell.
const (
	ShellSh         = "sh"
	ShellBash       = "bash"
	ShellPowerShell = "powershell"
	ShellCmd        = "cmd"
)

// Provision is one step run inside the guest after first boot.
type Provision struct {
	Name string `yaml:"name" json:"name"`
	Run  string `yaml:"run" json:"run"`
	// Shell runs Run: sh, bash, powershell or cmd. Empty means sh on a Linux
	// guest and powershell on a Windows guest.
	Shell string `yaml:"shell,omitempty" json:"shell,omitempty"`
	// User runs the step as this guest account; empty means the agent's own
	// (root). The top-level user is for exec and does not apply here.
	User    string            `yaml:"user,omitempty" json:"user,omitempty"`
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Timeout Duration          `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// Ready is a command run inside the guest until it exits 0. `up --wait` blocks
// on it, so a caller knows the guest is usable, not just booted.
type Ready struct {
	// Command is the argv run in the guest, for example ["systemctl", "is-system-running"].
	Command []string `yaml:"command" json:"command"`
	// Interval is the pause between attempts. Default 2s.
	Interval Duration `yaml:"interval,omitempty" json:"interval,omitempty"`
	// Timeout bounds one attempt; a hung command counts as a failed attempt. Default 10s.
	Timeout Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// Retries is the number of attempts allowed to fail before giving up. Default 30.
	Retries int `yaml:"retries,omitempty" json:"retries,omitempty"`
}

// Defaults for Ready fields left unset.
const (
	DefaultReadyInterval = 2 * time.Second
	DefaultReadyTimeout  = 10 * time.Second
	DefaultReadyRetries  = 30
)

// Size is a byte count written as "<integer><MiB|GiB|TiB>", for example "4GiB".
type Size uint64

const (
	// MiB is one mebibyte.
	MiB Size = 1 << 20
	// GiB is one gibibyte.
	GiB Size = 1 << 30
	// TiB is one tebibyte.
	TiB Size = 1 << 40
)

var sizePattern = regexp.MustCompile(`^([1-9][0-9]*)(MiB|GiB|TiB)$`)

// ParseSize parses strings such as "512MiB" or "4GiB".
func ParseSize(s string) (Size, error) {
	m := sizePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid size %q: want <integer>MiB, GiB or TiB", s)
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", s, err)
	}
	unit := map[string]Size{"MiB": MiB, "GiB": GiB, "TiB": TiB}[m[2]]
	if n > (1<<63)/uint64(unit) {
		return 0, fmt.Errorf("invalid size %q: too large", s)
	}
	return Size(n) * unit, nil
}

// String renders the size using the largest exact unit.
func (s Size) String() string {
	switch {
	case s == 0:
		return "0MiB"
	case s%TiB == 0:
		return fmt.Sprintf("%dTiB", s/TiB)
	case s%GiB == 0:
		return fmt.Sprintf("%dGiB", s/GiB)
	default:
		return fmt.Sprintf("%dMiB", s/MiB)
	}
}

// MarshalJSON renders the size as its string form.
func (s Size) MarshalJSON() ([]byte, error) { return []byte(strconv.Quote(s.String())), nil }

// MarshalYAML renders the size as its string form.
func (s Size) MarshalYAML() (any, error) { return s.String(), nil }

// UnmarshalYAML parses the size from a YAML scalar.
func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	var raw string
	if err := n.Decode(&raw); err != nil {
		return err
	}
	v, err := ParseSize(raw)
	if err != nil {
		return err
	}
	*s = v
	return nil
}

// Duration is a time.Duration written as a Go duration string, for example "5m".
type Duration time.Duration

// String renders the duration in Go syntax.
func (d Duration) String() string { return time.Duration(d).String() }

// MarshalJSON renders the duration as a string.
func (d Duration) MarshalJSON() ([]byte, error) { return []byte(strconv.Quote(d.String())), nil }

// UnmarshalJSON parses the string form written by MarshalJSON.
func (d *Duration) UnmarshalJSON(data []byte) error {
	raw, err := strconv.Unquote(string(data))
	if err != nil {
		return fmt.Errorf("invalid duration %s: want a string such as \"5m\"", data)
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML renders the duration as a string.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// IsZero reports whether the duration is unset, so omitempty drops it.
func (d Duration) IsZero() bool { return d == 0 }

// UnmarshalYAML parses the duration from a YAML scalar.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var raw string
	if err := n.Decode(&raw); err != nil {
		return err
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(v)
	return nil
}
