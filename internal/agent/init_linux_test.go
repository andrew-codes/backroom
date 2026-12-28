package agent

import (
	"bytes"
	"context"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Environment of the processes TestInitProcess runs as.
const (
	envInitSocket = "BACKROOM_TEST_INIT_SOCKET" // where the agent serves
	envInitAgent  = "BACKROOM_TEST_INIT_AGENT"  // set for the agent, not for its init
)

// TestInitProcess is no test: startInit runs it as an init in a process of its
// own, and RunInit then runs it again as the agent.
func TestInitProcess(t *testing.T) {
	sock := os.Getenv(envInitSocket)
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
	if os.Getenv(envInitAgent) == "" {
		// The kernel gives a subreaper the orphans below it, as it gives PID 1
		// those of a guest.
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		t.Setenv(envInitAgent, "1")
		RunInit(os.Args)
	}
	_ = os.Remove(sock) // left by an agent that was killed
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Fatal(ServeAccepted(context.Background(), netAcceptor{l}))
}

type netAcceptor struct{ net.Listener }

func (a netAcceptor) Accept() (io.ReadWriteCloser, error) { return a.Listener.Accept() }

// startInit starts an init that runs the agent, and returns a client of the
// agent and the init's process ID.
func startInit(t *testing.T) (c Client, pid int) {
	t.Helper()
	dir, err := os.MkdirTemp("", "brinit") // short, for a Unix socket's path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInitProcess$")
	cmd.Env = append(os.Environ(), envInitSocket+"="+sock)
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
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // the agent is in its group
		_ = log.Close()
		if wrote, _ := os.ReadFile(log.Name()); t.Failed() {
			t.Logf("the init and the agent wrote:\n%s", wrote)
		}
	})
	c = Client{Socket: sock}
	if err := c.WaitReady(context.Background(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	return c, cmd.Process.Pid
}

// childrenOf returns the name and state of each child of process pid, by
// process ID. A child that has ended and that pid has not waited for is in
// state Z.
func childrenOf(t *testing.T, pid int) map[int]string {
	t.Helper()
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		t.Fatal(err)
	}
	children := map[int]string{}
	for _, path := range stats {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // it ended meanwhile
		}
		// pid (name) state ppid ..., where the name can hold spaces and brackets.
		end := bytes.LastIndexByte(data, ')')
		f := strings.Fields(string(data[end+1:]))
		if f[1] == strconv.Itoa(pid) {
			child, _ := strconv.Atoi(filepath.Base(filepath.Dir(path)))
			children[child] = string(data[bytes.IndexByte(data, '('):end+1]) + " " + f[0]
		}
	}
	return children
}

// onlyChild waits until pid has one child, and returns its process ID.
func onlyChild(t *testing.T, pid int) int {
	t.Helper()
	var children map[int]string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if children = childrenOf(t, pid); len(children) == 1 {
			for child := range children {
				return child
			}
		}
	}
	t.Fatalf("the init has %d children and not only the agent: %v", len(children), children)
	return 0
}

// leaveOrphans is a shell script that leaves five orphans and ends as $END
// says. $WHEN is when the orphans end. It reads /proc with what is built into
// the shell, because a shell that runs a program waits for any child of its own.
// It ignores the hangup that ends the processes of a terminal with the command.
const leaveOrphans = `
trap "" HUP
ended() { while read -r s 2>/dev/null </proc/$1/stat; do case $s in *") Z "*) return;; esac; done; }
for i in 1 2 3 4 5; do
	case $WHEN in
	"before its parent") : & ended $!;;
	"while the command runs") p=$( (exec >/dev/null; sleep 0.0$i) & echo $! ); ended $p;;
	"after the command") (while [ -e "$ALIVE" ]; do sleep 0.05; done) </dev/null >/dev/null 2>&1 &;;
	esac
done
eval "$END"`

// A process whose parent has exited leaves the process table once it ends, and
// every exec returns its own command's exit code meanwhile: the init waits for
// the orphans, the agent for the commands (decision 0084). That covers each kind
// of exec, each order in which orphan, parent and command can end, and the
// commands of an agent that ended, which another agent replaces.
func TestInitClearsOrphansAndExecsKeepTheirExitCodes(t *testing.T) {
	t.Parallel()
	c, initPID := startInit(t)
	agent := onlyChild(t, initPID)
	alive := filepath.Join(t.TempDir(), "alive")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	kinds := map[string]func(cmd []string, env map[string]string) (int, error){
		"buffered": func(cmd []string, env map[string]string) (int, error) {
			r, err := c.Exec(ctx, cmd, env, "", "")
			return r.ExitCode, err
		},
		"streaming": func(cmd []string, env map[string]string) (int, error) {
			return c.ExecStream(ctx, cmd, env, "", "", io.Discard, io.Discard)
		},
		"terminal": func(cmd []string, env map[string]string) (int, error) {
			return c.ExecStreamIO(ctx, cmd, env, "", "", StreamIO{TTY: true})
		},
	}
	whens := []string{"before its parent", "while the command runs", "after the command"}
	ends := map[string]int{"exit 0": 0, "exit 3": 3, "kill -9 $$": 255}
	execs := func() {
		t.Helper()
		var all sync.WaitGroup
		for kind, run := range kinds {
			for _, when := range whens {
				for end, want := range ends {
					all.Go(func() {
						code, err := run([]string{"sh", "-c", leaveOrphans}, map[string]string{"WHEN": when, "END": end, "ALIVE": alive})
						if err != nil || code != want {
							t.Errorf("%s exec, %q, orphans end %s: exit code %d and error %v, want %d", kind, end, when, code, err, want)
						}
					})
				}
			}
		}
		all.Wait()
	}

	// check runs the execs and sees every orphan leave the process table. The
	// init already has left orphans that still run.
	check := func(left int) {
		t.Helper()
		if err := os.WriteFile(alive, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		execs()
		// The orphans that end after their command are the init's by now. One
		// that ended a moment ago can still be there, so only the living count.
		running := 0
		for child, state := range childrenOf(t, initPID) {
			if child != agent && !strings.HasSuffix(state, " Z") {
				running++
			}
		}
		if want := 5*len(kinds)*len(ends) + left; running != want {
			t.Errorf("the init has %d orphans that still run, want %d", running, want)
		}
		if err := os.Remove(alive); err != nil {
			t.Fatal(err)
		}
		if child := onlyChild(t, initPID); child != agent {
			t.Errorf("the init's only child is process %d, want the agent, %d", child, agent)
		}
	}
	check(0)

	// The commands an agent was running become orphans too, whether it was
	// killed or, on SIGTERM here, exits by itself as after a panic.
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		if err := os.WriteFile(alive, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		const commands = 3
		for range commands {
			go func() {
				_, _ = c.ExecStream(ctx, []string{"sh", "-c", `while [ -e "$ALIVE" ]; do sleep 0.05; done`}, map[string]string{"ALIVE": alive}, "", "", io.Discard, io.Discard)
			}()
		}
		waitFor(t, func() bool { return len(childrenOf(t, agent)) == commands }, "the agent to start the commands")
		if err := syscall.Kill(agent, sig); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return childrenOf(t, initPID)[agent] == "" }, "the init to wait for the agent")
		if err := c.WaitReady(ctx, 30*time.Second); err != nil {
			t.Fatalf("no agent after one ended by %s: %v", sig, err)
		}
		r, err := c.Exec(ctx, []string{"sh", "-c", "echo $PPID"}, nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if agent, err = strconv.Atoi(strings.TrimSpace(string(r.Stdout))); err != nil {
			t.Fatal(err)
		}
		check(commands)
	}
}
