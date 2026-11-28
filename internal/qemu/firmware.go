package qemu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Environment overrides for the UEFI firmware of arm64 guests, for QEMU
// installs that keep it somewhere unusual.
const (
	EnvUEFICode = "BACKROOM_UEFI_CODE"
	EnvUEFIVars = "BACKROOM_UEFI_VARS"
)

// Firmware file names shipped with QEMU's edk2 build.
const (
	uefiCodeName = "edk2-aarch64-code.fd"
	uefiVarsName = "edk2-arm-vars.fd"
)

// FindUEFI locates the arm64 UEFI code image and the empty variable store
// template. The env overrides win; otherwise the share directory next to the
// resolved qemu binary is searched (Homebrew and distro layouts), then the
// common system locations.
func FindUEFI(qemuBin string) (code, vars string, err error) {
	var dirs []string
	if resolved, rerr := filepath.EvalSymlinks(qemuBin); rerr == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(resolved), "..", "share", "qemu"))
	}
	dirs = append(dirs, "/opt/homebrew/share/qemu", "/usr/local/share/qemu", "/usr/share/qemu", "/usr/share/AAVMF")
	code = firstExisting(os.Getenv(EnvUEFICode), dirs, uefiCodeName)
	vars = firstExisting(os.Getenv(EnvUEFIVars), dirs, uefiVarsName)
	if code == "" || vars == "" {
		return "", "", errors.New("arm64 UEFI firmware not found (" + uefiCodeName + ", " + uefiVarsName +
			"); install QEMU with its edk2 firmware or set " + EnvUEFICode + " and " + EnvUEFIVars)
	}
	return code, vars, nil
}

func firstExisting(override string, dirs []string, name string) string {
	if override != "" {
		if fileExists(override) {
			return override
		}
		return ""
	}
	for _, d := range dirs {
		if p := filepath.Join(d, name); fileExists(p) {
			return filepath.Clean(p)
		}
	}
	return ""
}

func fileExists(p string) bool {
	fi, err := os.Stat(p) //nolint:gosec // candidate firmware path from env or fixed install dirs
	return err == nil && fi.Mode().IsRegular()
}

// CopyFile copies src to dst with owner-only permissions. It is used to give
// every VM its own writable UEFI variable store.
func CopyFile(src, dst string) error {
	data, err := os.ReadFile(src) //nolint:gosec // firmware path located by FindUEFI or from the image bundle
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	return os.WriteFile(dst, data, 0o600) //nolint:gosec // dst is inside the vm directory
}
