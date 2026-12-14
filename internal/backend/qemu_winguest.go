//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/qemu"
)

// File names inside a VM directory used by guests that boot from UEFI and by
// Windows guests.
// Environment variables that choose the devices of a Windows amd64 guest.
const (
	EnvWindowsDisk = "BACKROOM_QEMU_WINDOWS_DISK"
	EnvWindowsNIC  = "BACKROOM_QEMU_WINDOWS_NIC"
)

const (
	uefiVarsFile = "vars.fd"
	tpmSocket    = "tpm.sock"
	swtpmPID     = "swtpm.pid"
	tpmStateDir  = "tpm"
)

// seedUEFIVars gives the VM its own writable UEFI variable store, taken from
// the image bundle when it ships one, else from QEMU's empty template.
func (b *qemuBackend) seedUEFIVars(dir, imagePath string, m *image.Manifest) error {
	dst := filepath.Join(dir, uefiVarsFile)
	if m.UEFIVars != "" {
		return qemu.CopyFile(filepath.Join(imagePath, m.UEFIVars), dst)
	}
	name := qemu.BinaryFor(m.Arch)
	bin, err := exec.LookPath(name)
	if err != nil {
		return fmt.Errorf("%s not found on PATH; install QEMU (brew install qemu)", name)
	}
	_, tmpl, err := findFirmware(m.Arch, bin)
	if err != nil {
		return err
	}
	return qemu.CopyFile(tmpl, dst)
}

// findFirmware locates the UEFI code image and the empty variable store
// template for a guest architecture: edk2 for arm64, OVMF for amd64.
func findFirmware(arch, bin string) (code, vars string, err error) {
	if arch == qemu.ArchARM64 {
		return qemu.FindUEFI(bin)
	}
	return qemu.FindOVMF(bin)
}

// prepareFirmware fills in the firmware fields of m, for a guest that boots from
// UEFI, and (with launchTPM) starts swtpm for a Windows guest. Callers pass only
// a guest that needs UEFI (needsUEFI).
func (b *qemuBackend) prepareFirmware(ctx context.Context, dir, bin string, manifest *image.Manifest, m *qemu.Machine, launchTPM bool) error {
	code, _, err := findFirmware(manifest.Arch, bin)
	if err != nil {
		return err
	}
	m.UEFICode = code
	m.UEFIVars = filepath.Join(dir, uefiVarsFile)
	if !fileExistsAt(m.UEFIVars) {
		return fmt.Errorf("vm UEFI variable store %s is missing; delete and recreate the vm", m.UEFIVars)
	}
	if manifest.GuestOS() != image.OSWindows {
		return nil
	}
	if manifest.Arch != qemu.ArchARM64 {
		if err := windowsAMD64Devices(m); err != nil {
			return err
		}
	}
	useTPM, err := windowsTPM(manifest, m.Accel)
	if err != nil || !useTPM {
		return err
	}
	if launchTPM {
		if err := b.startSwtpm(ctx, dir); err != nil {
			return err
		}
	}
	m.TPMSocket = filepath.Join(dir, tpmSocket)
	return nil
}

// windowsAMD64Devices sets the disk bus and NIC model of a Windows amd64 guest
// from BACKROOM_QEMU_WINDOWS_DISK and BACKROOM_QEMU_WINDOWS_NIC. The defaults,
// SATA and e1000e, need no driver in the image; virtio needs virtio-win.
func windowsAMD64Devices(m *qemu.Machine) error {
	disk, nic := os.Getenv(EnvWindowsDisk), os.Getenv(EnvWindowsNIC)
	switch disk {
	case "", qemu.DiskSATA, qemu.DiskVirtio:
		m.WindowsDisk = disk
	default:
		return fmt.Errorf("%s=%q: use %s or %s", EnvWindowsDisk, disk, qemu.DiskSATA, qemu.DiskVirtio)
	}
	switch nic {
	case "", qemu.NICE1000E, qemu.NICVirtio:
		m.WindowsNIC = nic
	default:
		return fmt.Errorf("%s=%q: use %s or %s", EnvWindowsNIC, nic, qemu.NICE1000E, qemu.NICVirtio)
	}
	return nil
}

// windowsTPM says whether a Windows guest gets a software TPM. The
// manifest's tpm field decides; unset means yes unless the accelerator is hvf,
// where QEMU cannot realize tpm-tis-device on Apple silicon (HV_BAD_ARGUMENT
// from the 4K MMIO region on 16K host pages).
func windowsTPM(manifest *image.Manifest, accel string) (bool, error) {
	if manifest.TPM == nil {
		return accel != qemu.AccelHVF, nil
	}
	if *manifest.TPM && accel == qemu.AccelHVF {
		return false, errors.New("the image asks for a TPM (tpm: true) but QEMU cannot attach one under hvf on Apple silicon; remove tpm from the image manifest")
	}
	return *manifest.TPM, nil
}

// startSwtpm launches the software TPM 2.0 for the VM. It daemonizes and
// exits when QEMU disconnects (--terminate).
func (b *qemuBackend) startSwtpm(ctx context.Context, dir string) error {
	bin, err := exec.LookPath("swtpm")
	if err != nil {
		return errors.New("swtpm not found on PATH; Windows 11 needs a TPM (brew install swtpm)")
	}
	state := filepath.Join(dir, tpmStateDir)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, bin, "socket", "--tpm2", "--terminate", "--daemon", //nolint:gosec // fixed binary, paths inside the vm dir
		"--tpmstate", "dir="+state,
		"--ctrl", "type=unixio,path="+filepath.Join(dir, tpmSocket),
		"--pid", "file="+filepath.Join(dir, swtpmPID),
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("start swtpm: %w: %s", err, string(out))
	}
	return nil
}

// stopSwtpm ends the software TPM if one is running for the VM.
func (b *qemuBackend) stopSwtpm(dir string) {
	pidFile := filepath.Join(dir, swtpmPID)
	data, err := os.ReadFile(pidFile) //nolint:gosec // inside the vm dir
	if err != nil {
		return
	}
	defer func() {
		_ = os.Remove(pidFile)
		_ = os.Remove(filepath.Join(dir, tpmSocket))
	}()
	var pid int
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil || pid <= 1 {
		return
	}
	if pidAlive(pid, dir) {
		killPID(pid)
		waitGone(pid, dir, 5*time.Second)
	}
}

func fileExistsAt(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}
