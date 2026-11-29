//go:build linux || darwin

package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/firecracker"
	"github.com/andrew-codes/backroom/internal/portfwd"
)

// startDetached starts bin in its own session with its output appended to logPath, so
// it outlives this command. exited is closed when the process ends; the
// goroutine that waits for it also reaps it, so a long-lived caller (a test)
// does not leave zombies.
func startDetached(bin string, args, env []string, logPath string) (pid int, exited <-chan struct{}, err error) {
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // inside the vm dir
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = logFile.Close() }()
	cmd := exec.Command(bin, args...) //nolint:gosec // binary chosen by the driver, args built by the driver
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	if err := cmd.Start(); err != nil {
		return 0, nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return cmd.Process.Pid, done, nil
}

// appendLog adds a line to a VM log, for notes of the driver itself.
func appendLog(path, line string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // inside the vm dir
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintln(f, line)
}

// execForwarder serves port forwards from a helper process: the backroom
// binary itself, re-run as its hidden portfwd command, so the listeners stay
// up after `backroom up` returns.
type execForwarder struct {
	// exe and env override the helper command; tests point them at a stand-in.
	exe string
	env []string
}

// forwardReadyTimeout is how long Start waits for the helper to bind.
const forwardReadyTimeout = 5 * time.Second

var _ fcForwarder = execForwarder{}

// Start implements fcForwarder.
func (f execForwarder) Start(ctx context.Context, dir, guestIP string, forwards []config.Forward) (int, error) {
	exe := f.exe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return 0, err
		}
	}
	ready := filepath.Join(dir, "portfwd.ready")
	fws := make([]portfwd.Forward, len(forwards))
	for i, fw := range forwards {
		fws[i] = portfwd.Forward{Host: fw.Host, Guest: fw.Guest, Protocol: fw.Protocol}
	}
	logPath := filepath.Join(dir, "portfwd.log")
	_ = os.Remove(logPath)
	pid, exited, err := startDetached(exe, portfwd.HelperArgs(guestIP, ready, fws), f.env, logPath)
	if err != nil {
		return 0, err
	}
	deadline := time.After(forwardReadyTimeout)
	for {
		if _, err := os.Stat(ready); err == nil {
			return pid, nil
		}
		select {
		case <-exited:
			return 0, errors.New("the forwarding helper exited: " + tail(logPath))
		case <-ctx.Done():
			killPID(pid)
			return 0, ctx.Err()
		case <-deadline:
			killPID(pid)
			return 0, fmt.Errorf("the forwarding helper did not bind within %s: %s", forwardReadyTimeout, tail(logPath))
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Net subnets are handed out through marker files <root>/net/<index>, created
// with O_EXCL so two backroom processes never take the same one.

// netMarkerGrace keeps a marker whose VM record is not saved yet from being
// taken as stale.
const netMarkerGrace = time.Minute

func (b *firecrackerBackend) netDir() string { return filepath.Join(b.root(), "net") }

// allocNet reserves the lowest free subnet index for the VM name.
func (b *firecrackerBackend) allocNet(name string) (int, error) {
	if err := os.MkdirAll(b.netDir(), 0o700); err != nil {
		return 0, err
	}
	for i := 0; i <= firecracker.MaxNetIndex; i++ {
		p := filepath.Join(b.netDir(), strconv.Itoa(i))
		for attempt := 0; attempt < 2; attempt++ {
			f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // inside the state dir
			if err == nil {
				_, werr := f.WriteString(name)
				cerr := f.Close()
				if err := errors.Join(werr, cerr); err != nil {
					_ = os.Remove(p)
					return 0, err
				}
				return i, nil
			}
			if !errors.Is(err, os.ErrExist) {
				return 0, err
			}
			if !b.staleMarker(p, i) {
				break
			}
			_ = os.Remove(p)
		}
	}
	return 0, errors.New("no free guest subnet: 16384 firecracker VMs exist")
}

// staleMarker reports whether the marker at p belongs to no VM any more.
func (b *firecrackerBackend) staleMarker(p string, index int) bool {
	fi, err := os.Stat(p)
	if err != nil || time.Since(fi.ModTime()) < netMarkerGrace {
		return false
	}
	owner, err := os.ReadFile(p) //nolint:gosec // inside the state dir
	if err != nil {
		return false
	}
	rec, _, err := b.load(string(owner))
	return errors.Is(err, ErrNotFound) || (err == nil && (rec.NetIndex == nil || *rec.NetIndex != index))
}

// releaseNet frees the subnet index if the marker is still the VM's own.
func (b *firecrackerBackend) releaseNet(index int, name string) {
	if index < 0 {
		return
	}
	p := filepath.Join(b.netDir(), strconv.Itoa(index))
	if owner, err := os.ReadFile(p); err == nil && string(owner) == name { //nolint:gosec // inside the state dir
		_ = os.Remove(p)
	}
}
