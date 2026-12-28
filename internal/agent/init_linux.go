package agent

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// InitSystem prepares a bare initramfs when the agent runs as PID 1: it
// mounts the pseudo filesystems, attaches the console and sets a PATH.
func InitSystem() error {
	if os.Getenv("PATH") == "" {
		_ = os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	mounts := []struct{ src, dst, fstype string }{
		{"devtmpfs", "/dev", "devtmpfs"},
		{"proc", "/proc", "proc"},
		{"sysfs", "/sys", "sysfs"},
		{"tmpfs", "/tmp", "tmpfs"},
	}
	for _, m := range mounts {
		_ = os.MkdirAll(m.dst, 0o755) //nolint:gosec // standard mount point modes
		if err := syscall.Mount(m.src, m.dst, m.fstype, 0, ""); err != nil && err != syscall.EBUSY {
			return fmt.Errorf("mount %s: %w", m.dst, err)
		}
	}
	// The kernel's own stdio may point nowhere in an initramfs without a
	// /dev/console node; reattach so boot messages reach the display.
	if c, err := os.OpenFile("/dev/console", os.O_RDWR, 0); err == nil {
		for fd := 0; fd < 3; fd++ {
			_ = syscall.Dup3(int(c.Fd()), fd, 0) //nolint:gosec // small fd numbers
		}
	}
	return nil
}

// RunInit is what PID 1 does once InitSystem has prepared the guest: it runs
// the agent as its child, with argv, and waits for every process that ends. It
// never returns, since the kernel panics when PID 1 exits.
//
// The kernel hands PID 1 each process whose parent has exited, and such a
// process keeps its number after it ends until PID 1 waits for it. The agent
// does not do that itself, because a wait for any child also takes the exit
// status of a command the agent runs, and that exec would then fail. Here the
// commands are the agent's children and the orphans are PID 1's, so neither
// can take the other's (decision 0084).
func RunInit(argv []string) {
	for {
		why := runAgent(argv)
		_, _ = fmt.Fprintf(os.Stderr, "backroom-agent: the agent ended (%s), starting it again\n", why)
		time.Sleep(time.Second)
	}
}

// runAgent starts the agent and waits for every child until the agent ends. It
// says how the agent ended.
//
// It starts the running binary through /proc, whatever has become of its path.
// It uses ForkExec because os.StartProcess keeps a handle that expects a wait
// of its own.
func runAgent(argv []string) (why string) {
	pid, err := syscall.ForkExec("/proc/self/exe", argv, &syscall.ProcAttr{ //nolint:gosec // it runs itself
		Env:   os.Environ(),
		Files: []uintptr{0, 1, 2},
	})
	if err != nil {
		return "it did not start: " + err.Error()
	}
	var ws syscall.WaitStatus
	for ended := 0; ended != pid; {
		if ended, err = syscall.Wait4(-1, &ws, 0, nil); err != nil && err != syscall.EINTR {
			return "wait: " + err.Error()
		}
	}
	if ws.Signaled() {
		return ws.Signal().String()
	}
	return fmt.Sprintf("exit status %d", ws.ExitStatus())
}
