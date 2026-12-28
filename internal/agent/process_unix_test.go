//go:build !windows

package agent

import (
	"context"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// envProcessSocket is set for a test that startProcess runs in a process of its
// own. It names the socket where that process serves.
const envProcessSocket = "BACKROOM_TEST_PROCESS_SOCKET"

// TestAgentProcess is no test: startProcess runs it as an agent.
func TestAgentProcess(t *testing.T) {
	serveProcess(t, processSocket(t))
}

// processSocket returns the socket to serve on. It skips a test that
// startProcess did not start.
func processSocket(t *testing.T) string {
	t.Helper()
	sock := os.Getenv(envProcessSocket)
	if sock == "" {
		t.Skip("runs only as a process of another test")
	}
	// Exiting on the signal writes what the process covered; dying of it does not.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	go func() {
		<-stop
		os.Exit(0)
	}()
	return sock
}

// serveProcess serves as the agent on sock until the process ends.
func serveProcess(t *testing.T, sock string) {
	t.Helper()
	_ = os.Remove(sock) // left by an agent that was killed
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Fatal(ServeAccepted(context.Background(), netAcceptor{l}))
}

type netAcceptor struct{ net.Listener }

func (a netAcceptor) Accept() (io.ReadWriteCloser, error) { return a.Listener.Accept() }

// startProcess runs the test named run in a process of its own, which serves as
// the agent, and returns a client of that agent and the process ID. The process
// leads a group, so a signal that a command sends to the agent's group does not
// reach this test and what runs it.
func startProcess(t *testing.T, run string) (c Client, pid int) {
	t.Helper()
	dir, err := os.MkdirTemp("", "brproc") // short, for a Unix socket's path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+run+"$")
	cmd.Env = append(os.Environ(), envProcessSocket+"="+sock,
		"GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0") // a race build else sleeps 1 s as it exits
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		// go test adds what lies here to the coverage of this run.
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+f.Value.String())
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // an init's agent is in its group
		_ = log.Close()
		if wrote, _ := os.ReadFile(log.Name()); t.Failed() {
			t.Logf("%s wrote:\n%s", run, wrote)
		}
	})
	c = Client{Socket: sock}
	if err := c.WaitReady(context.Background(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	return c, cmd.Process.Pid
}
