package backend

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// Default returns the Apple Virtualization (vz) driver.
func Default() (Backend, error) {
	st, err := vzstore.Open()
	if err != nil {
		return nil, err
	}
	v := newVZ(st, darwinSys{})
	v.hasBundle = bundleStoreHas
	return v, nil
}

// bundleStoreHas reports whether ref is in the shared image bundle store.
func bundleStoreHas(ref config.ImageRef) bool {
	home, err := paths.Home()
	if err != nil {
		return false
	}
	_, err = image.Store{Root: paths.Images(home)}.Resolve(ref)
	return err == nil
}

// darwinSys is the real vzSys.
type darwinSys struct{}

func (darwinSys) PIDAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	host, err := darwinSys{}.HostBinary()
	if err != nil {
		return false
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output() //nolint:gosec // fixed args
	if err != nil {
		return false
	}
	return filepath.Base(strings.TrimSpace(string(out))) == filepath.Base(host)
}

// HostBinary locates backroom-vzhost: $BACKROOM_VZHOST, next to this
// executable, then PATH.
func (darwinSys) HostBinary() (string, error) {
	if p := os.Getenv("BACKROOM_VZHOST"); p != "" {
		return p, nil
	}
	if self, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(self), "backroom-vzhost"); fileExists(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath("backroom-vzhost"); err == nil {
		return p, nil
	}
	return "", errors.New("backroom-vzhost not found: build it with `make build` and keep it next to backroom, or set BACKROOM_VZHOST")
}

// Clone copies src to dst as an APFS copy-on-write clone, so a multi-GiB disk
// costs no space until the guest writes to it. Without clone support it falls
// back to a full copy.
func (darwinSys) Clone(src, dst string) error {
	err := unix.Clonefile(src, dst, 0)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EXDEV) {
		return err
	}
	return copyFile(src, dst)
}

func (darwinSys) Spawn(host, dir, restore string, log *os.File) (<-chan error, error) {
	args := []string{"run", "--dir", dir}
	if restore != "" {
		args = append(args, "--restore", restore)
	}
	cmd := exec.Command(host, args...) //nolint:gosec // trusted helper
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}

func (darwinSys) Run(ctx context.Context, host string, args []string, onLine func(string)) ([]byte, error) {
	cmd := exec.CommandContext(ctx, host, args...) //nolint:gosec // trusted helper
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var tail []string
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		if onLine != nil {
			onLine(sc.Text())
		}
		if tail = append(tail, sc.Text()); len(tail) > 5 {
			tail = tail[1:]
		}
	}
	_, _ = io.Copy(io.Discard, stderr)
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.Join(tail, "; "))
	}
	return stdout.Bytes(), nil
}
