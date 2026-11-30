// Package savedstate is the bookkeeping of "pause to disk": the manifest that
// says a VM can be started again from saved memory, and the check that the VM
// is still the one the state was saved from.
//
// The memory a hypervisor writes is only valid against the exact disk and
// hardware it was taken from. Starting a guest from state that no longer
// matches corrupts it silently, so every saved state carries a manifest of the
// files and settings it depends on, and a driver verifies it before it
// restores anything. The package is pure Go and holds no hypervisor calls, so
// it is unit-tested on every OS.
//
// A directory holds at most one saved state. The manifest is written last and
// atomically; a state file without a manifest is an interrupted save and is
// never used.
package savedstate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Version is the manifest format. A manifest of another version is refused.
const Version = 1

// ManifestFile is the manifest's file name inside a saved-state directory.
const ManifestFile = "saved.json"

// File is the identity of a file the saved state depends on. Size and
// modification time (in nanoseconds) change whenever a guest, a restore, a
// snapshot or an image rebuild writes to it. Missing marks a file that did not
// exist when the state was saved.
type File struct {
	Size    int64 `json:"size"`
	ModTime int64 `json:"mod_time_ns"`
	Missing bool  `json:"missing,omitempty"`
}

// Manifest describes one saved state.
type Manifest struct {
	Version int       `json:"version"`
	Driver  string    `json:"driver"`
	Created time.Time `json:"created"`
	// Config is a digest of the machine settings the state was saved with:
	// CPUs, memory, devices, display. A changed value is a different machine.
	Config string `json:"config"`
	// Files are the disk and firmware files the state depends on, by name
	// relative to the VM directory.
	Files map[string]File `json:"files"`
	// State is the name of the state file inside the saved-state directory,
	// when the driver keeps one. Hyper-V keeps its state inside the VM.
	State string `json:"state,omitempty"`
	// Extra is driver-specific detail, such as how the state was written.
	Extra map[string]string `json:"extra,omitempty"`
}

// Digest returns a stable digest of v, for Manifest.Config.
func Digest(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// resolve returns the path of a fingerprinted name: relative names are under
// root, absolute ones (an image file outside the VM directory) are used as is.
func resolve(root, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(root, name)
}

// Fingerprint records the identity of each named file under root. A missing
// file is recorded as such rather than failing, since a guest may or may not
// have, for example, a UEFI variable store. An absolute name is used as is.
func Fingerprint(root string, names []string) (map[string]File, error) {
	out := make(map[string]File, len(names))
	for _, n := range names {
		fi, err := os.Stat(resolve(root, n))
		switch {
		case errors.Is(err, os.ErrNotExist):
			out[n] = File{Missing: true}
		case err != nil:
			return nil, err
		default:
			out[n] = File{Size: fi.Size(), ModTime: fi.ModTime().UnixNano()}
		}
	}
	return out, nil
}

// Names returns the names a manifest fingerprints, sorted.
func (m Manifest) Names() []string {
	names := make([]string, 0, len(m.Files))
	for n := range m.Files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Write stores m in dir atomically, creating dir.
func Write(dir string, m Manifest) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	m.Version = Version
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, ManifestFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Read returns the manifest in dir. ok is false when there is none; an
// unreadable or unknown-version manifest is an error, not "no state", so a
// damaged state is reported instead of silently ignored.
func Read(dir string) (m Manifest, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile)) //nolint:gosec // driver-owned directory
	if errors.Is(err, os.ErrNotExist) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, false, fmt.Errorf("saved state manifest in %s is unreadable: %w", dir, err)
	}
	if m.Version != Version {
		return m, false, fmt.Errorf("saved state in %s has format version %d, this backroom reads %d", dir, m.Version, Version)
	}
	return m, true, nil
}

// Has reports whether dir holds a manifest, without reading it.
func Has(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ManifestFile))
	return err == nil
}

// Discard removes the saved state in dir, manifest first, so a crash half way
// leaves no manifest that points at a missing state.
func Discard(dir string) error {
	if err := os.Remove(filepath.Join(dir, ManifestFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(dir)
}

// Verify checks m against the current driver, settings digest and files under
// root. It returns one reason per mismatch, or nil when the state still
// matches. The reasons say what changed so the caller can show them.
func (m Manifest) Verify(driver, config, root string) ([]string, error) {
	var why []string
	if m.Driver != driver {
		why = append(why, fmt.Sprintf("it was saved by the %s driver, not %s", m.Driver, driver))
	}
	if m.Config != config {
		why = append(why, "the machine settings (CPUs, memory, devices or display) changed since it was saved")
	}
	now, err := Fingerprint(root, m.Names())
	if err != nil {
		return nil, err
	}
	for _, n := range m.Names() {
		switch was, is := m.Files[n], now[n]; {
		case was.Missing && is.Missing:
		case was.Missing:
			why = append(why, fmt.Sprintf("%s did not exist when it was saved and does now", n))
		case is.Missing:
			why = append(why, fmt.Sprintf("%s existed when it was saved and is gone", n))
		case was != is:
			why = append(why, fmt.Sprintf("%s changed since it was saved (restored, snapshotted or written)", n))
		}
	}
	return why, nil
}

// Join formats reasons for an error message.
func Join(reasons []string) string { return strings.Join(reasons, "; ") }
