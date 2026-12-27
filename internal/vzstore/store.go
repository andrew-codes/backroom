// Package vzstore is the on-disk layout of the macOS (vz) driver: where
// images, VMs and cached restore images live, and the two-guest limit. It is
// pure Go (no cgo, no darwin-only calls) so it is unit-tested on every OS.
//
// Layout under Home:
//
//	ipsw/<sha256>.ipsw             cached restore images, named by digest
//	images/<name>/<tag>/           base images (see Image)
//	vms/<id>/                      one directory per VM (see VM)
package vzstore

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"

	"github.com/andrew-codes/backroom/internal/paths"
)

// Guest operating systems a VM spec can name. An empty GuestOS means macOS.
const (
	GuestMacOS = "macos"
	GuestLinux = "linux"
)

// MaxMacGuests is Apple's limit on concurrently running macOS guests per host.
// Linux guests are not subject to it.
const MaxMacGuests = 2

// ErrGuestLimit is returned when starting another guest would exceed MaxMacGuests.
var ErrGuestLimit = fmt.Errorf("macOS guest limit reached: Apple allows at most %d macOS VMs running at once on one host; stop one with `backroom down <name>`", MaxMacGuests)

// ErrNotFound is returned for an unknown VM.
var ErrNotFound = errors.New("vm not found")

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// ValidName reports whether s is safe to use as a path element.
func ValidName(s string) bool { return safeName.MatchString(s) }

// Store is a state directory.
type Store struct{ Root string }

// Open returns the store under the shared backroom state directory (paths.Home).
func Open() (*Store, error) {
	h, err := paths.Home()
	if err != nil {
		return nil, err
	}
	return &Store{Root: filepath.Join(h, "vz")}, nil
}

// IPSWDir holds cached restore images.
func (s *Store) IPSWDir() string { return filepath.Join(s.Root, "ipsw") }

// ImageDir is the directory of base image name:tag.
func (s *Store) ImageDir(name, tag string) string {
	return filepath.Join(s.Root, "images", name, tag)
}

// VMDir is the directory of VM id.
func (s *Store) VMDir(id string) string { return filepath.Join(s.Root, "vms", id) }

// Files that make up a macOS guest, in both images and VMs.
const (
	DiskFile      = "disk.img"
	AuxFile       = "aux.img"
	HWModelFile   = "hwmodel"
	MachineIDFile = "machine-id"
	SpecFile      = "vm.json"
	ImageFile     = "image.json"
	SockFile      = "control.sock"
	AgentSockFile = "agent.sock"
	PIDFile       = "host.pid"
	LogFile       = "host.log"

	// Linux guests: the boot files cloned from the image bundle, the UEFI
	// variable store the host creates for an EFI boot, and the serial console log.
	KernelFile  = "kernel"
	InitrdFile  = "initrd"
	EFIVarsFile = "efi-vars"
	ConsoleFile = "console.log"

	// SavedDir holds a VM's saved state (pause to disk): the memory file the
	// host process wrote and the manifest that says what it depends on.
	SavedDir = "saved"
	// SavedStateFile is the memory and device state inside SavedDir.
	SavedStateFile = "state"
)

// SavedPath is the saved-state directory of the VM in dir.
func SavedPath(dir string) string { return filepath.Join(dir, SavedDir) }

// MountTag is the virtio-fs tag every Linux guest shares host directories
// under: `mount -t virtiofs backroom <dir>` in the guest. Each mount appears
// as a subdirectory named after the host directory.
const MountTag = "backroom"

// Mount shares a host directory into the guest.
type Mount struct {
	Source   string `json:"source"`
	ReadOnly bool   `json:"readonly,omitempty"`
}

// Copy is a copy-mode mount: the host directory Source is copied into the
// guest directory Target once, on the first boot. The host process never sees
// it; the driver copies through the guest agent.
type Copy struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// Forward is one host port that the host process forwards to a guest port over
// the NAT network. Protocol is "tcp" or "udp"; empty means tcp.
type Forward struct {
	Host     int    `json:"host"`
	Guest    int    `json:"guest"`
	Protocol string `json:"protocol,omitempty"`
}

// Spec is the machine definition the host process boots from (vm.json).
type Spec struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	CPUs   uint    `json:"cpus"`
	Memory uint64  `json:"memory_bytes"`
	Mounts []Mount `json:"mounts,omitempty"`
	// Network is the definition's network mode; empty means nat.
	Network string `json:"network,omitempty"`
	// Exec holds the definition's exec defaults: secret references, not values.
	Exec config.ExecDefaults `json:"exec,omitzero"`
	// Display is the guest framebuffer.
	Width  int `json:"width"`
	Height int `json:"height"`
	PPI    int `json:"ppi"`
	// Image is the base image the VM was cloned from, as "name:tag".
	Image string `json:"image,omitempty"`
	// GuestOS is GuestMacOS (also when empty) or GuestLinux.
	GuestOS string `json:"guest_os,omitempty"`
	// Kernel, Initrd and Cmdline select a direct Linux boot (VZLinuxBootLoader);
	// Kernel and Initrd are file names in the VM directory. With no Kernel a
	// Linux guest boots its disk through UEFI.
	Kernel  string `json:"kernel,omitempty"`
	Initrd  string `json:"initrd,omitempty"`
	Cmdline string `json:"cmdline,omitempty"`
	// MAC is the guest's network address, fixed at create so the host process
	// can find the guest's NAT address in the DHCP leases.
	MAC string `json:"mac,omitempty"`
	// Ports are forwarded by the host process from 127.0.0.1 to the guest.
	Ports []Forward `json:"ports,omitempty"`
	// Copies and Provision are done by the driver on the first boot. Copied and
	// Provisioned record that, so a reboot does not repeat them.
	Copies      []Copy             `json:"copies,omitempty"`
	Provision   []config.Provision `json:"provision,omitempty"`
	Copied      bool               `json:"copied,omitempty"`
	Provisioned bool               `json:"provisioned,omitempty"`
}

// Linux reports whether the VM is a Linux guest.
func (s Spec) Linux() bool { return s.GuestOS == GuestLinux }

// NewMAC returns a random unicast, locally administered MAC address. It has no
// error to return: rand.Read ends the program when the system has no randomness.
func NewMAC() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	b[0] = b[0]&^1 | 2
	return net.HardwareAddr(b).String()
}

// Image describes a base image (image.json).
type Image struct {
	Name       string `json:"name"`
	Tag        string `json:"tag"`
	IPSWSHA256 string `json:"ipsw_sha256,omitempty"`
	IPSWURL    string `json:"ipsw_url,omitempty"`
	Build      string `json:"build,omitempty"`
	// OSVersion is the macOS version installed, such as "27.2.0"; images
	// pulled by older versions of backroom have none.
	OSVersion   string `json:"os_version,omitempty"`
	DiskBytes   uint64 `json:"disk_bytes"`
	MinCPUs     uint64 `json:"min_cpus,omitempty"`
	MinMemory   uint64 `json:"min_memory,omitempty"`
	AgentReady  bool   `json:"agent_ready"`
	Description string `json:"description,omitempty"`
	// Booted records that the base image was started once.
	Booted bool `json:"booted,omitempty"`
}

// WriteJSON atomically writes v to path.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadJSON reads path into v.
func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path) //nolint:gosec // paths are built from the store root
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// LoadSpec reads the spec of VM id.
func (s *Store) LoadSpec(id string) (Spec, error) {
	var sp Spec
	err := ReadJSON(filepath.Join(s.VMDir(id), SpecFile), &sp)
	if errors.Is(err, os.ErrNotExist) {
		return sp, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return sp, err
}

// ListIDs returns the ids of all VMs, sorted.
func (s *Store) ListIDs() ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(s.Root, "vms"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// Resolve returns the image directory for a reference and verifies it holds
// a complete image. tag may be empty for "latest".
func (s *Store) Resolve(name, tag string) (string, error) {
	if tag == "" {
		tag = "latest"
	}
	if !ValidName(name) || !ValidName(tag) {
		return "", fmt.Errorf("invalid image reference %q:%q", name, tag)
	}
	dir := s.ImageDir(name, tag)
	for _, f := range []string{DiskFile, AuxFile, HWModelFile, MachineIDFile} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return "", fmt.Errorf("image %s:%s is not in the store (%s missing); see docs/backends/macos.md: %w", name, tag, strings.TrimPrefix(f, "/"), err)
		}
	}
	return dir, nil
}

// PIDAlive reports whether the host process recorded for VM id is running.
// alive is injected so tests need no real processes.
func (s *Store) PIDAlive(id string, alive func(pid int) bool) bool {
	b, err := os.ReadFile(filepath.Join(s.VMDir(id), PIDFile)) //nolint:gosec // store path
	if err != nil {
		return false
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err != nil || pid <= 0 {
		return false
	}
	return alive(pid)
}

// Running returns the ids of VMs whose host process is alive.
func (s *Store) Running(alive func(pid int) bool) ([]string, error) {
	ids, err := s.ListIDs()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids {
		if s.PIDAlive(id, alive) {
			out = append(out, id)
		}
	}
	return out, nil
}

// CheckGuestLimit returns ErrGuestLimit if starting macOS VM id would exceed
// MaxMacGuests. A VM that is already running does not count against itself,
// and running Linux guests do not count at all.
func (s *Store) CheckGuestLimit(id string, alive func(pid int) bool) error {
	running, err := s.Running(alive)
	if err != nil {
		return err
	}
	n := 0
	var macs []string
	for _, r := range running {
		if sp, err := s.LoadSpec(r); err == nil && sp.Linux() {
			continue
		}
		macs = append(macs, r)
		if r != id {
			n++
		}
	}
	if n >= MaxMacGuests {
		return fmt.Errorf("%w (running: %s)", ErrGuestLimit, strings.Join(macs, ", "))
	}
	return nil
}
