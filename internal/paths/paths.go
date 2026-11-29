// Package paths locates backroom's per-user state on disk.
package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// EnvHome overrides the state directory. Tests and CI use it to stay isolated.
const EnvHome = "BACKROOM_HOME"

// Home returns the state directory: $BACKROOM_HOME, else the user data
// directory (XDG_DATA_HOME or ~/.local/share on Linux) plus "backroom".
func Home() (string, error) {
	if h := os.Getenv(EnvHome); h != "" {
		return filepath.Abs(h)
	}
	if runtime.GOOS == "linux" {
		if x := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(x) {
			return filepath.Join(x, "backroom"), nil
		}
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(h, ".local", "share", "backroom"), nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", errors.New("cannot locate a state directory; set " + EnvHome)
	}
	return filepath.Join(d, "backroom"), nil
}

// Images is the image store root under home.
func Images(home string) string { return filepath.Join(home, "images") }

// Layers is the directory of frozen disk layers shared by snapshots and
// branches (qemu and Hyper-V drivers) under home.
func Layers(home string) string { return filepath.Join(home, "layers") }

// VMs is the directory holding one subdirectory per VM under home.
func VMs(home string) string { return filepath.Join(home, "vms") }

// Driver is the directory that holds the VMs of a desktop hypervisor driver
// (virtualbox or vmware): one directory per VM. It is separate from VMs, which
// the qemu driver reads as its own.
func Driver(home, driver string) string { return filepath.Join(home, driver) }

// UTM is the directory of the utm driver's per-VM records. It is separate from
// VMs so the qemu driver never mistakes a UTM guest for one of its own.
func UTM(home string) string { return filepath.Join(home, "utm") }
