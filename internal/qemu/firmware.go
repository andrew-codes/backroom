package qemu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Environment overrides for the UEFI firmware of arm64 guests, for QEMU
// installs that keep it somewhere unusual.
const (
	EnvUEFICode = "BACKROOM_UEFI_CODE"
	EnvUEFIVars = "BACKROOM_UEFI_VARS"
)

// uefiCodeName is the arm64 code image shipped with QEMU's edk2 build.
const uefiCodeName = "edk2-aarch64-code.fd"

// uefiVarsNames are the names of the arm64 variable store template shipped with
// it. QEMU 11.2 renamed edk2-arm-vars.fd and left its content as it was, so the
// two are interchangeable.
var uefiVarsNames = []string{"edk2-aarch64-vars.fd", "edk2-arm-vars.fd"}

// Environment overrides for the OVMF firmware of Windows amd64 guests.
const (
	EnvOVMFCode = "BACKROOM_OVMF_CODE"
	EnvOVMFVars = "BACKROOM_OVMF_VARS"
)

// ovmfPair is an OVMF code image and the variable store template built with it.
type ovmfPair struct{ code, vars string }

// ovmfPairs are the file names OVMF ships under: QEMU's own edk2 build, the
// Debian and Ubuntu 4M packages (the code and variable sizes must match, so
// the 4M and the older 2M builds are never mixed), and Fedora's layout.
var ovmfPairs = []ovmfPair{
	{"edk2-x86_64-code.fd", "edk2-i386-vars.fd"},
	{"OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd"},
	{"OVMF_CODE.fd", "OVMF_VARS.fd"},
	{"OVMF_CODE.4m.fd", "OVMF_VARS.4m.fd"},
}

// FindOVMF locates the x86-64 UEFI code image and the empty variable store
// template for a Windows amd64 guest. Both env overrides win when set; else
// the share directory next to the resolved qemu binary is searched, then the
// system OVMF directories. The code and the variables always come from one pair.
func FindOVMF(qemuBin string) (code, vars string, err error) {
	if c, v := os.Getenv(EnvOVMFCode), os.Getenv(EnvOVMFVars); c != "" || v != "" {
		if fileExists(c) && fileExists(v) {
			return c, v, nil
		}
		return "", "", errors.New(EnvOVMFCode + " and " + EnvOVMFVars + " must both name existing files")
	}
	var dirs []string
	if resolved, rerr := filepath.EvalSymlinks(qemuBin); rerr == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(resolved), "..", "share", "qemu"))
	}
	dirs = append(dirs, "/opt/homebrew/share/qemu", "/usr/local/share/qemu", "/usr/share/qemu",
		"/usr/share/OVMF", "/usr/share/edk2/ovmf", "/usr/share/edk2-ovmf/x64")
	for _, d := range dirs {
		for _, p := range ovmfPairs {
			c, v := filepath.Join(d, p.code), filepath.Join(d, p.vars)
			if fileExists(c) && fileExists(v) {
				return filepath.Clean(c), filepath.Clean(v), nil
			}
		}
	}
	return "", "", errors.New("x86-64 UEFI firmware (OVMF) not found; install OVMF (the ovmf package) or set " + EnvOVMFCode + " and " + EnvOVMFVars)
}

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
	vars = firstExisting(os.Getenv(EnvUEFIVars), dirs, uefiVarsNames...)
	if code == "" || vars == "" {
		return "", "", errors.New("arm64 UEFI firmware not found (" + uefiCodeName + ", " + strings.Join(uefiVarsNames, " or ") +
			"); install QEMU with its edk2 firmware or set " + EnvUEFICode + " and " + EnvUEFIVars)
	}
	return code, vars, nil
}

// firstExisting returns the override, or the first directory's file that has one
// of names. Directories go before names, so an install with an older name is not
// passed over for a newer one further down the list.
func firstExisting(override string, dirs []string, names ...string) string {
	if override != "" {
		if fileExists(override) {
			return override
		}
		return ""
	}
	for _, d := range dirs {
		for _, name := range names {
			if p := filepath.Join(d, name); fileExists(p) {
				return filepath.Clean(p)
			}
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
