package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
)

// fakeContainerCLI simulates Apple's container tool in memory.
type fakeContainerCLI struct {
	mu          sync.Mutex
	unavailable error
	ctrs        map[string]*fakeCtr
	images      map[string]bool
	calls       [][]string
	// execs records each exec: the arguments and the env file's contents.
	execs []fakeExec
	// onExec decides what a command run by exec does; default exit 0.
	onExec func(id string, cmd []string, io containerIO) int
	// fail makes a command fail: key is the first argument, or "first second".
	fail map[string]string
}

type fakeCtr struct {
	status string
	image  string
	args   []string
}

type fakeExec struct {
	ID   string
	Args []string
	Env  string
	TTY  bool
}

func newFakeCLI() *fakeContainerCLI {
	return &fakeContainerCLI{ctrs: map[string]*fakeCtr{}, images: map[string]bool{}, fail: map[string]string{}}
}

func (f *fakeContainerCLI) Available() error { return f.unavailable }

func (f *fakeContainerCLI) callsTo(verb string) [][]string {
	var out [][]string
	for _, c := range f.calls {
		if c[0] == verb {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeContainerCLI) Run(ctx context.Context, args []string, in containerIO) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f.calls = append(f.calls, args)
	out := func(s string) { _, _ = io.WriteString(in.Stdout, s) }
	fail := func(msg string) (int, error) {
		_, _ = io.WriteString(in.Stderr, msg)
		return 1, nil
	}
	if msg, ok := f.fail[args[0]]; ok {
		return fail(msg)
	}
	if len(args) > 1 {
		if msg, ok := f.fail[args[0]+" "+args[1]]; ok {
			return fail(msg)
		}
	}
	switch args[0] {
	case "create":
		name, img := argAfter(args, "--name"), ""
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--name", "--label", "--entrypoint", "--cpus", "--memory", "--mount", "--publish":
				i++
			case "--init":
			default:
				if img == "" {
					img = args[i]
				}
			}
		}
		f.ctrs[name] = &fakeCtr{status: "stopped", image: img, args: args}
		out(name + "\n")
	case "start":
		c, ok := f.ctrs[args[1]]
		if !ok {
			return fail("Error: notFound: container " + args[1])
		}
		c.status = "running"
	case "stop", "kill":
		id := args[len(args)-1]
		c, ok := f.ctrs[id]
		if !ok {
			return fail("Error: notFound: container " + id)
		}
		c.status = "stopped"
	case "delete":
		if _, ok := f.ctrs[args[1]]; !ok {
			return fail("Error: notFound: container " + args[1])
		}
		delete(f.ctrs, args[1])
	case "inspect":
		c, ok := f.ctrs[args[1]]
		if !ok {
			return fail("Error: notFound: container " + args[1] + " not found")
		}
		out(f.view(args[1], c))
	case "list":
		var parts []string
		for id, c := range f.ctrs {
			parts = append(parts, strings.Trim(f.view(id, c), "[]"))
		}
		out("[" + strings.Join(parts, ",") + "]")
	case "commit":
		if _, ok := f.ctrs[args[1]]; !ok {
			return fail("Error: notFound: container " + args[1])
		}
		f.images[args[2]] = true
	case "image":
		if !f.images[args[2]] {
			return fail("Error: notFound: image " + args[2])
		}
		delete(f.images, args[2])
	case "copy":
	case "exec":
		return f.exec(args, in)
	default:
		return fail("Error: unknown command " + args[0])
	}
	return 0, nil
}

func (f *fakeContainerCLI) view(id string, c *fakeCtr) string {
	return fmt.Sprintf(`[{"status":%q,"configuration":{"id":%q},"networks":[{"ipv4Address":"192.168.64.7/24"}]}]`, c.status, id)
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeContainerCLI) exec(args []string, in containerIO) (int, error) {
	e := fakeExec{Args: args}
	i := 1
	for ; i < len(args); i++ {
		switch args[i] {
		case "--interactive":
		case "--tty":
			e.TTY = true
		case "--env-file":
			b, err := os.ReadFile(args[i+1])
			if err != nil {
				return 0, err
			}
			e.Env = string(b)
			i++
		case "--user", "--workdir":
			i++
		default:
			goto done
		}
	}
done:
	e.ID = args[i]
	cmd := args[i+1:]
	c, ok := f.ctrs[e.ID]
	if !ok || c.status != "running" {
		_, _ = io.WriteString(in.Stderr, "Error: container is not running")
		return 1, nil
	}
	f.execs = append(f.execs, e)
	if f.onExec != nil {
		return f.onExec(e.ID, cmd, in), nil
	}
	return 0, nil
}

func newTestContainer(t *testing.T) (*containerBackend, *fakeContainerCLI) {
	t.Helper()
	f := newFakeCLI()
	b := newContainerBackend(f, t.TempDir())
	b.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	return b, f
}

func testContainerConfig(name string) config.Config {
	return config.Config{
		Version: 1, Name: name, Backend: config.BackendContainer,
		Image:     config.ImageRef{Name: "docker.io/library/ubuntu", Tag: "24.04"},
		Resources: config.Resources{CPUs: 2, Memory: 2 << 30},
	}
}

func mustCreate(t *testing.T, b *containerBackend, c config.Config) VM {
	t.Helper()
	vm, err := b.Create(context.Background(), CreateSpec{Config: c})
	if err != nil {
		t.Fatal(err)
	}
	return vm
}

func TestContainerCreateArgs(t *testing.T) {
	b, f := newTestContainer(t)
	src := t.TempDir()
	c := testContainerConfig("dev")
	c.Mounts = []config.Mount{{Source: src, Target: "/work", ReadOnly: true}}
	c.Ports = []config.Port{{Host: config.PortRange{Start: 8080, End: 8081}, Guest: config.PortRange{Start: 80, End: 81}}}
	vm := mustCreate(t, b, c)
	if vm.ID != "dev" || vm.Name != "dev" {
		t.Fatalf("vm = %+v", vm)
	}
	got := strings.Join(f.callsTo("create")[0], " ")
	for _, want := range []string{
		"create --name dev --label backroom.vm=dev --init --entrypoint tail",
		"--cpus 2", "--memory 2048M",
		"--mount type=bind,source=" + src + ",target=/work,readonly",
		"--publish 127.0.0.1:8080:80/tcp", "--publish 127.0.0.1:8081:81/tcp",
		"docker.io/library/ubuntu:24.04 -f /dev/null",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("create args %q lack %q", got, want)
		}
	}
	st, err := b.Status(context.Background(), "dev")
	if err != nil || st.State != StateCreated {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestContainerCreateRejects(t *testing.T) {
	ctx := context.Background()
	t.Run("bad name", func(t *testing.T) {
		b, _ := newTestContainer(t)
		if _, err := b.Create(ctx, CreateSpec{Config: testContainerConfig("Bad_Name")}); err == nil || !strings.Contains(err.Error(), "invalid vm name") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("tool missing", func(t *testing.T) {
		b, f := newTestContainer(t)
		f.unavailable = errors.New("the container tool is not on PATH")
		if _, err := b.Create(ctx, CreateSpec{Config: testContainerConfig("dev")}); err == nil || !strings.Contains(err.Error(), "not on PATH") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("network none", func(t *testing.T) {
		b, _ := newTestContainer(t)
		c := testContainerConfig("dev")
		c.Network.Mode = config.NetworkNone
		if _, err := b.Create(ctx, CreateSpec{Config: c}); !errors.Is(err, ErrNotSupported) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("display size", func(t *testing.T) {
		b, _ := newTestContainer(t)
		c := testContainerConfig("dev")
		c.Display = config.Display{Width: 800, Height: 600}
		if _, err := b.Create(ctx, CreateSpec{Config: c}); !errors.Is(err, ErrNotSupported) {
			t.Fatalf("err = %v, want ErrNotSupported", err)
		}
	})
	t.Run("windows path", func(t *testing.T) {
		b, _ := newTestContainer(t)
		c := testContainerConfig("dev")
		c.Mounts = []config.Mount{{Source: t.TempDir(), Target: `C:\w`, Mode: config.MountCopy}}
		if _, err := b.Create(ctx, CreateSpec{Config: c}); err == nil || !strings.Contains(err.Error(), "Windows path") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing share source", func(t *testing.T) {
		b, _ := newTestContainer(t)
		c := testContainerConfig("dev")
		c.Mounts = []config.Mount{{Source: filepath.Join(t.TempDir(), "nope"), Target: "/w"}}
		if _, err := b.Create(ctx, CreateSpec{Config: c}); err == nil || !strings.Contains(err.Error(), "does not exist on this host") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("comma in share path", func(t *testing.T) {
		b, _ := newTestContainer(t)
		c := testContainerConfig("dev")
		src := filepath.Join(t.TempDir(), "a,b")
		if err := os.Mkdir(src, 0o755); err != nil {
			t.Fatal(err)
		}
		c.Mounts = []config.Mount{{Source: src, Target: "/w"}}
		if _, err := b.Create(ctx, CreateSpec{Config: c}); err == nil || !strings.Contains(err.Error(), "comma") {
			t.Fatalf("err = %v", err)
		}
		c.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/w,x"}}
		if _, err := b.Create(ctx, CreateSpec{Config: c}); err == nil || !strings.Contains(err.Error(), "comma") {
			t.Fatalf("target err = %v", err)
		}
	})
	t.Run("bad shell", func(t *testing.T) {
		b, _ := newTestContainer(t)
		c := testContainerConfig("dev")
		c.Provision = []config.Provision{{Name: "x", Run: "echo", Shell: "cmd"}}
		if _, err := b.Create(ctx, CreateSpec{Config: c}); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("exists", func(t *testing.T) {
		b, _ := newTestContainer(t)
		mustCreate(t, b, testContainerConfig("dev"))
		if _, err := b.Create(ctx, CreateSpec{Config: testContainerConfig("dev")}); !errors.Is(err, ErrExists) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("foreign container", func(t *testing.T) {
		b, f := newTestContainer(t)
		f.ctrs["dev"] = &fakeCtr{status: "running"}
		if _, err := b.Create(ctx, CreateSpec{Config: testContainerConfig("dev")}); !errors.Is(err, ErrExists) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("create fails", func(t *testing.T) {
		b, f := newTestContainer(t)
		f.fail["create"] = "Error: image pull failed"
		if _, err := b.Create(ctx, CreateSpec{Config: testContainerConfig("dev")}); err == nil || !strings.Contains(err.Error(), "image pull failed") {
			t.Fatalf("err = %v", err)
		}
		if _, err := b.Status(ctx, "dev"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a failed create left a record: %v", err)
		}
	})
}

func TestContainerImageRef(t *testing.T) {
	for _, tc := range []struct {
		in   config.ImageRef
		want string
	}{
		{config.ImageRef{Name: "alpine"}, "alpine:latest"},
		{config.ImageRef{Name: "alpine", Tag: "3.20"}, "alpine:3.20"},
		{config.ImageRef{Name: "alpine", Digest: "sha256:abc"}, "alpine@sha256:abc"},
	} {
		if got := containerImageRef(tc.in); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestContainerLifecycle(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	mustCreate(t, b, testContainerConfig("dev"))
	if err := b.Start(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	st, _ := b.Status(ctx, "dev")
	if st.State != StateRunning || st.Addr != "192.168.64.7" {
		t.Fatalf("running status = %+v", st)
	}
	if err := b.Start(ctx, "dev"); err != nil || len(f.callsTo("start")) != 1 {
		t.Fatalf("a second Start must not start again: %v %v", err, f.callsTo("start"))
	}
	if err := b.Stop(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.callsTo("stop")[0], " "); got != "stop --time 1 dev" {
		t.Errorf("stop = %q", got)
	}
	st, _ = b.Status(ctx, "dev")
	if st.State != StateStopped {
		t.Fatalf("stopped status = %+v", st)
	}
	if err := b.Stop(ctx, "dev"); err != nil {
		t.Fatalf("stopping a stopped VM must be a no-op: %v", err)
	}
	_ = b.Start(ctx, "dev")
	if err := b.StopGraceful(ctx, "dev", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.callsTo("stop")[1], " "); got != "stop --time 90 dev" {
		t.Errorf("graceful stop = %q", got)
	}
	_ = b.Start(ctx, "dev")
	if err := b.Delete(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if len(f.callsTo("kill")) != 1 || len(f.ctrs) != 0 {
		t.Errorf("delete of a running VM: kills %v, containers %v", f.callsTo("kill"), f.ctrs)
	}
	if _, err := b.Status(ctx, "dev"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("status after delete: %v", err)
	}
	for name, op := range map[string]func() error{
		"start":  func() error { return b.Start(ctx, "nope") },
		"stop":   func() error { return b.Stop(ctx, "nope") },
		"delete": func() error { return b.Delete(ctx, "nope") },
		"exec":   func() error { _, err := b.Exec(ctx, "nope", ExecRequest{Command: []string{"x"}}); return err },
		"copy":   func() error { return b.Copy(ctx, "nope", CopyRequest{GuestPath: "/x"}) },
	} {
		if err := op(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of an unknown VM: %v", name, err)
		}
	}
}

func TestContainerStartErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("tool missing", func(t *testing.T) {
		b, f := newTestContainer(t)
		mustCreate(t, b, testContainerConfig("dev"))
		f.unavailable = errors.New("not on PATH")
		if err := b.Start(ctx, "dev"); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("container lost", func(t *testing.T) {
		b, f := newTestContainer(t)
		mustCreate(t, b, testContainerConfig("dev"))
		delete(f.ctrs, "dev")
		if err := b.Start(ctx, "dev"); err == nil || !strings.Contains(err.Error(), "lost") {
			t.Fatalf("err = %v", err)
		}
		st, err := b.Status(ctx, "dev")
		if err != nil || st.State != StateUnknown {
			t.Fatalf("status of a lost container = %+v, %v", st, err)
		}
		if err := b.Delete(ctx, "dev"); err != nil {
			t.Fatalf("a lost container must still be deletable: %v", err)
		}
	})
	t.Run("start fails with hint", func(t *testing.T) {
		b, f := newTestContainer(t)
		mustCreate(t, b, testContainerConfig("dev"))
		f.fail["start"] = "Error: XPC connection invalid"
		err := b.Start(ctx, "dev")
		if err == nil || !strings.Contains(err.Error(), "container system start") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestContainerSetupRunsOnce(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(src, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := testContainerConfig("dev")
	c.Mounts = []config.Mount{{Source: src, Target: "/data", Mode: config.MountCopy, Owner: "1000:1000"}}
	c.Provision = []config.Provision{
		{Name: "one", Run: "echo one"},
		{Name: "two", Run: "echo two", Shell: "bash", User: "root", Env: map[string]string{"A": "1"}},
	}
	mustCreate(t, b, c)
	if err := b.Start(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	copies := f.callsTo("copy")
	if len(copies) != 2 || copies[0][2] != "dev:/data/" {
		t.Fatalf("copies = %v", copies)
	}
	var cmds []string
	for _, e := range f.execs {
		cmds = append(cmds, strings.Join(e.Args, " "))
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range []string{"mkdir -p /data", "chown -R -- 1000:1000 /data", "/bin/sh -c echo one", "--user root dev /bin/bash -c echo two"} {
		if !strings.Contains(joined, want) {
			t.Errorf("execs lack %q:\n%s", want, joined)
		}
	}
	if f.execs[len(f.execs)-1].Env != "A=1\n" {
		t.Errorf("step env = %q", f.execs[len(f.execs)-1].Env)
	}
	before := len(f.execs)
	_ = b.Stop(ctx, "dev")
	if err := b.Start(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != before || len(f.callsTo("copy")) != 2 {
		t.Error("copy and provision must run on the first start only")
	}
}

func TestContainerSetupFailureStopsAndRepeats(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	c := testContainerConfig("dev")
	c.Provision = []config.Provision{{Name: "boom", Run: "false"}}
	mustCreate(t, b, c)
	f.onExec = func(_ string, _ []string, in containerIO) int {
		_, _ = io.WriteString(in.Stderr, "it broke")
		return 3
	}
	err := b.Start(ctx, "dev")
	if err == nil || !strings.Contains(err.Error(), `"boom" failed with exit code 3`) || !strings.Contains(err.Error(), "it broke") {
		t.Fatalf("err = %v", err)
	}
	if f.ctrs["dev"].status != "stopped" {
		t.Error("a failed setup must stop the container")
	}
	f.onExec = nil
	if err := b.Start(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if got := len(f.execs); got != 2 {
		t.Errorf("provision must repeat after a failure: %d execs", got)
	}
}

func TestContainerProvisionTimeout(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	c := testContainerConfig("dev")
	c.Provision = []config.Provision{{Name: "slow", Run: "sleep 9", Timeout: config.Duration(20 * time.Millisecond)}}
	mustCreate(t, b, c)
	// The fake honours cancellation like the real runner: it fails with ctx.Err.
	slow := &slowExecCLI{fakeContainerCLI: f}
	b.cli = slow
	err := b.Start(ctx, "dev")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
}

type slowExecCLI struct{ *fakeContainerCLI }

func (s *slowExecCLI) Run(ctx context.Context, args []string, in containerIO) (int, error) {
	if args[0] == "exec" {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return s.fakeContainerCLI.Run(ctx, args, in)
}

func TestContainerExec(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	c := testContainerConfig("dev")
	c.Env = map[string]string{"A": "default", "B": "b"}
	c.Workdir, c.User = "/srv", "app"
	mustCreate(t, b, c)
	if _, err := b.Exec(ctx, "dev", ExecRequest{Command: []string{"id"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("exec on a stopped VM: %v", err)
	}
	_ = b.Start(ctx, "dev")
	f.onExec = func(_ string, cmd []string, in containerIO) int {
		_, _ = io.WriteString(in.Stdout, "out:"+strings.Join(cmd, " "))
		_, _ = io.WriteString(in.Stderr, "err")
		return 7
	}
	res, err := b.Exec(ctx, "dev", ExecRequest{Command: []string{"echo", "hi"}, Env: map[string]string{"A": "override"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 7 || string(res.Stdout) != "out:echo hi" || string(res.Stderr) != "err" {
		t.Fatalf("result = %+v", res)
	}
	e := f.execs[len(f.execs)-1]
	if e.Env != "A=override\nB=b\n" {
		t.Errorf("env file = %q", e.Env)
	}
	line := strings.Join(e.Args, " ")
	if !strings.Contains(line, "--user app --workdir /srv dev echo hi") || strings.Contains(line, "override") {
		t.Errorf("args = %q (secrets and values must not be on the command line)", line)
	}
	if _, err := os.Stat(strings.TrimSpace(argAfter(e.Args, "--env-file"))); err == nil {
		t.Error("env file must be removed after the command")
	}
}

func TestContainerExecStdinAndTTY(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	mustCreate(t, b, testContainerConfig("dev"))
	_ = b.Start(ctx, "dev")
	var gotIn string
	var gotTTY bool
	var gotSize TermSize
	f.onExec = func(_ string, _ []string, in containerIO) int {
		if in.Stdin != nil {
			bts, _ := io.ReadAll(in.Stdin)
			gotIn = string(bts)
		}
		gotTTY, gotSize = in.TTY, in.Size
		return 0
	}
	var out bytes.Buffer
	if _, err := b.ExecStream(ctx, "dev", ExecRequest{Command: []string{"cat"}, Stdin: strings.NewReader("piped")}, &out, nil); err != nil {
		t.Fatal(err)
	}
	if gotIn != "piped" || !strings.Contains(strings.Join(f.execs[0].Args, " "), "--interactive") {
		t.Errorf("stdin = %q, args %v", gotIn, f.execs[0].Args)
	}
	if strings.Contains(strings.Join(f.execs[0].Args, " "), "--tty") {
		t.Error("no tty was asked for")
	}
	resize := make(chan TermSize)
	if _, err := b.ExecStream(ctx, "dev", ExecRequest{Command: []string{"sh"}, TTY: true, Size: TermSize{Rows: 30, Cols: 100}, Resize: resize}, &out, nil); err != nil {
		t.Fatal(err)
	}
	e := f.execs[1]
	if !gotTTY || gotSize != (TermSize{Rows: 30, Cols: 100}) || !e.TTY || e.Env != "TERM=xterm\n" {
		t.Errorf("tty = %v size %v exec %+v", gotTTY, gotSize, e)
	}
}

func TestContainerExecErrors(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	c := testContainerConfig("dev")
	mustCreate(t, b, c)
	_ = b.Start(ctx, "dev")
	if _, err := b.Exec(ctx, "dev", ExecRequest{}); err == nil {
		t.Error("an empty command must fail")
	}
	for _, env := range []map[string]string{{"A=B": "x"}, {"": "x"}, {"A": "x\ny"}} {
		if _, err := b.Exec(ctx, "dev", ExecRequest{Command: []string{"x"}, Env: env}); err == nil {
			t.Errorf("env %v must be refused", env)
		}
	}
	f.unavailable = errors.New("gone")
	if _, err := b.Exec(ctx, "dev", ExecRequest{Command: []string{"x"}}); err == nil {
		t.Error("exec with the tool gone must fail")
	}
}

func TestContainerCopy(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	mustCreate(t, b, testContainerConfig("dev"))
	if err := b.Copy(ctx, "dev", CopyRequest{HostPath: "a", GuestPath: "/x", ToGuest: true}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("copy to a stopped VM: %v", err)
	}
	_ = b.Start(ctx, "dev")
	// The guest destination is an existing directory: the file goes into it.
	f.onExec = func(string, []string, containerIO) int { return 0 }
	if err := b.Copy(ctx, "dev", CopyRequest{HostPath: "/h/a.txt", GuestPath: "/tmp", ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	// Not a directory: the file becomes the destination.
	f.onExec = func(string, []string, containerIO) int { return 1 }
	if err := b.Copy(ctx, "dev", CopyRequest{HostPath: "/h/a.txt", GuestPath: "/tmp/new", ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Copy(ctx, "dev", CopyRequest{HostPath: "/h/out", GuestPath: "/var/log"}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range f.callsTo("copy") {
		got = append(got, strings.Join(c, " "))
	}
	want := []string{"copy /h/a.txt dev:/tmp/", "copy /h/a.txt dev:/tmp/new", "copy dev:/var/log /h/out"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("copies = %q, want %q", got, want)
	}
	if err := b.Copy(ctx, "dev", CopyRequest{HostPath: "a", GuestPath: "rel", ToGuest: true}); err == nil {
		t.Error("a relative guest path must fail")
	}
	f.fail["copy"] = "Error: no such file"
	if err := b.Copy(ctx, "dev", CopyRequest{HostPath: "a", GuestPath: "/x"}); err == nil {
		t.Error("a failed copy must fail")
	}
}

func TestContainerSnapshotRestoreClone(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	c := testContainerConfig("dev")
	c.Provision = []config.Provision{{Name: "p", Run: "true"}}
	mustCreate(t, b, c)
	// Snapshot before the first start: nothing provisioned yet.
	if _, err := b.Snapshot(ctx, "dev", "clean"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx, "dev", "clean"); !errors.Is(err, ErrSnapshotExists) {
		t.Fatalf("duplicate snapshot: %v", err)
	}
	if _, err := b.Snapshot(ctx, "dev", "bad/name"); err == nil {
		t.Fatal("invalid name must fail")
	}
	_ = b.Start(ctx, "dev")
	if _, err := b.Snapshot(ctx, "dev", "late"); !errors.Is(err, ErrRunning) {
		t.Fatalf("snapshot of a running VM: %v", err)
	}
	if err := b.Restore(ctx, "dev", "clean"); !errors.Is(err, ErrRunning) {
		t.Fatalf("restore of a running VM: %v", err)
	}
	if _, err := b.Clone(ctx, "dev", "twin"); !errors.Is(err, ErrRunning) {
		t.Fatalf("clone of a running VM: %v", err)
	}
	_ = b.Stop(ctx, "dev")
	snap, err := b.Snapshot(ctx, "dev", "after")
	if err != nil || snap.Name != "after" || snap.Created.IsZero() {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	list, _ := b.Snapshots(ctx, "dev")
	if len(list) != 2 || list[0].Name != "clean" || list[1].Name != "after" {
		t.Fatalf("snapshots = %+v", list)
	}
	if !f.images["backroom.local/dev:snap-clean"] {
		t.Errorf("images = %v", f.images)
	}

	// Restoring the clean snapshot rebuilds the container from its image and
	// forgets that provision ran.
	if err := b.Restore(ctx, "dev", "clean"); err != nil {
		t.Fatal(err)
	}
	if f.ctrs["dev"].image != "backroom.local/dev:snap-clean" {
		t.Errorf("restored from %q", f.ctrs["dev"].image)
	}
	if !strings.Contains(strings.Join(f.ctrs["dev"].args, " "), "--cpus 2") {
		t.Errorf("restore lost the definition's flags: %v", f.ctrs["dev"].args)
	}
	st, _ := b.Status(ctx, "dev")
	if st.State != StateCreated {
		t.Errorf("state after restoring a never-started snapshot = %v", st.State)
	}
	if err := b.Restore(ctx, "dev", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("restore of an unknown snapshot: %v", err)
	}
	execsBefore := len(f.execs)
	_ = b.Start(ctx, "dev")
	if len(f.execs) == execsBefore {
		t.Error("provision must run again after restoring a snapshot taken before it")
	}
	_ = b.Stop(ctx, "dev")

	twin, err := b.Clone(ctx, "dev", "twin")
	if err != nil || twin.Name != "twin" {
		t.Fatalf("clone = %+v, %v", twin, err)
	}
	if f.ctrs["twin"].image != "backroom.local/twin:base" {
		t.Errorf("clone built from %q", f.ctrs["twin"].image)
	}
	if list, _ := b.Snapshots(ctx, "twin"); len(list) != 0 {
		t.Errorf("a clone must not inherit snapshots: %+v", list)
	}
	if _, err := b.Clone(ctx, "dev", "twin"); !errors.Is(err, ErrExists) {
		t.Fatalf("clone onto an existing VM: %v", err)
	}
	if _, err := b.Clone(ctx, "dev", "Bad Name"); err == nil {
		t.Fatal("invalid clone name must fail")
	}
	f.ctrs["taken"] = &fakeCtr{}
	if _, err := b.Clone(ctx, "dev", "taken"); !errors.Is(err, ErrExists) {
		t.Fatalf("clone onto a foreign container: %v", err)
	}
	// The clone is already provisioned, so starting it does not repeat that.
	execsBefore = len(f.execs)
	_ = b.Start(ctx, "twin")
	if len(f.execs) != execsBefore {
		t.Error("a clone of a provisioned VM must not provision again")
	}

	if err := b.DeleteSnapshot(ctx, "dev", "clean"); err != nil {
		t.Fatal(err)
	}
	if f.images["backroom.local/dev:snap-clean"] {
		t.Error("snapshot image must be removed")
	}
	if err := b.DeleteSnapshot(ctx, "dev", "clean"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	_ = b.Stop(ctx, "twin")
	if err := b.Delete(ctx, "twin"); err != nil {
		t.Fatal(err)
	}
	if f.images["backroom.local/twin:base"] {
		t.Error("deleting a clone must remove its base image")
	}
	if err := b.Delete(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if f.images["backroom.local/dev:snap-after"] {
		t.Error("deleting a VM must remove its snapshot images")
	}
}

func TestContainerSnapshotFailures(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	mustCreate(t, b, testContainerConfig("dev"))
	f.fail["commit"] = "Error: disk full"
	if _, err := b.Snapshot(ctx, "dev", "s"); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	if list, _ := b.Snapshots(ctx, "dev"); len(list) != 0 {
		t.Errorf("a failed snapshot was recorded: %+v", list)
	}
	if _, err := b.Clone(ctx, "dev", "twin"); err == nil {
		t.Fatal("clone with a failing commit must fail")
	}
	delete(f.fail, "commit")
	f.fail["create"] = "Error: no space"
	if _, err := b.Clone(ctx, "dev", "twin"); err == nil {
		t.Fatal("clone with a failing create must fail")
	}
	if len(f.images) != 0 {
		t.Errorf("a failed clone left images: %v", f.images)
	}
	delete(f.fail, "create")
	if _, err := b.Snapshot(ctx, "dev", "s"); err != nil {
		t.Fatal(err)
	}
	f.fail["create"] = "Error: no space"
	if err := b.Restore(ctx, "dev", "s"); err == nil {
		t.Fatal("restore with a failing create must fail")
	}
	delete(f.fail, "create")
	f.fail["image delete"] = "Error: image in use"
	if err := b.DeleteSnapshot(ctx, "dev", "s"); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("err = %v", err)
	}
	f.ctrs["dev"] = &fakeCtr{status: "stopped"}
	f.fail["delete"] = "Error: busy"
	if err := b.Restore(ctx, "dev", "s"); err == nil {
		t.Fatal("restore with a failing delete must fail")
	}
}

func TestContainerList(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	got, err := b.List(ctx)
	if err != nil || len(got) != 0 || len(f.calls) != 0 {
		t.Fatalf("empty list = %v, %v, calls %v (the tool must not be needed)", got, err, f.calls)
	}
	mustCreate(t, b, testContainerConfig("b-vm"))
	mustCreate(t, b, testContainerConfig("a-vm"))
	f.ctrs["foreign"] = &fakeCtr{status: "running"}
	_ = b.Start(ctx, "b-vm")
	got, err = b.List(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if got[0].VM.Name != "a-vm" || got[0].State != StateCreated || got[1].VM.Name != "b-vm" || got[1].State != StateRunning {
		t.Errorf("list = %+v", got)
	}
	f.fail["list"] = "Error: boom"
	if _, err := b.List(ctx); err == nil {
		t.Fatal("a failing list must fail")
	}
}

func TestContainerUnsupported(t *testing.T) {
	b, _ := newTestContainer(t)
	ctx := context.Background()
	if _, err := b.Screenshot(ctx, "x"); !errors.Is(err, ErrNotSupported) || errors.Is(err, ErrNotImplemented) {
		t.Errorf("screenshot: %v", err)
	}
	if err := b.Input(ctx, "x", InputEvent{Kind: "type", Keys: "a"}); !errors.Is(err, ErrNotSupported) || errors.Is(err, ErrNotImplemented) {
		t.Errorf("input: %v", err)
	}
	if !b.OwnsImages(config.Config{}) || b.Name() != "container" {
		t.Error("the driver owns its images and is called container")
	}
}

func TestContainerStatusWithoutToolIsNotFound(t *testing.T) {
	b, f := newTestContainer(t)
	f.unavailable = errors.New("not on PATH")
	if _, err := b.Status(context.Background(), "dev"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("status of an unknown VM with no tool = %v; the router needs ErrNotFound", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("the tool was called: %v", f.calls)
	}
}

func TestParseContainerViews(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		n        int
		err      bool
	}{
		{"empty", "", 0, false},
		{"array", `[{"status":"running","configuration":{"id":"a"}}]`, 1, false},
		{"object", `{"status":"stopped","configuration":{"id":"a"}}`, 1, false},
		{"bad array", `[{`, 0, true},
		{"bad object", `{`, 0, true},
	} {
		got, err := parseContainerViews(tc.in)
		if (err != nil) != tc.err || len(got) != tc.n {
			t.Errorf("%s: %v, %v", tc.name, got, err)
		}
	}
	v := containerView{}
	_ = json.Unmarshal([]byte(`{"status":"Running","networks":[{"address":"10.0.0.2/24"}]}`), &v)
	if v.state() != StateRunning || v.addr() != "10.0.0.2" {
		t.Errorf("view = %+v", v)
	}
	if (containerView{Status: "weird"}).state() != StateUnknown || (containerView{}).addr() != "" {
		t.Error("unknown status and no network")
	}
}

func TestContainerErrorHelpers(t *testing.T) {
	e := &containerError{Args: []string{"start", "x"}, Code: 1, Stderr: "Error: boom\n"}
	if e.Error() != "container start: Error: boom" {
		t.Errorf("error = %q", e.Error())
	}
	if (&containerError{Args: []string{"start"}, Code: 4}).Error() != "container start: exit status 4" {
		t.Error("empty stderr must show the exit status")
	}
	if err := withContainerHint(&containerError{Args: []string{"x"}, Stderr: "Error: container is not running"}); strings.Contains(err.Error(), "system start") {
		t.Error("a stopped container is not a stopped system")
	}
	if !isContainerNotFound(e) && isContainerNotFound(fmt.Errorf("plain")) {
		t.Error("only tool errors can be not-found")
	}
	if !isContainerNotFound(&containerError{Stderr: "Error: notFound: x"}) || isContainerNotFound(e) {
		t.Error("not-found detection")
	}
	if containerTail(strings.Repeat("x", 3000), 10) != "..."+strings.Repeat("x", 10) {
		t.Error("tail")
	}
	if validContainerName("") || validContainerName("A") || validContainerName("-a") || !validContainerName("a-b_c.d1") {
		t.Error("validContainerName")
	}
}

func TestContainerStoreCorrupt(t *testing.T) {
	b, _ := newTestContainer(t)
	dir := b.store.dir("dev")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, containerSpecFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Status(context.Background(), "dev"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("a corrupt record must be an error, got %v", err)
	}
	if _, err := b.store.load("../x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unsafe id must not reach the disk: %v", err)
	}
	if err := os.WriteFile(filepath.Join(b.store.root, "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ids, err := b.store.ids(); err != nil || len(ids) != 1 {
		t.Errorf("ids = %v, %v", ids, err)
	}
}

func TestRouterPicksContainer(t *testing.T) {
	ctx := context.Background()
	cb, f := newTestContainer(t)
	other := NewStub("vz")
	r, err := NewRouter("vz", map[string]Factory{
		"vz":        func() (Backend, error) { return other, nil },
		"container": func() (Backend, error) { return cb, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := r.Create(ctx, CreateSpec{Config: testContainerConfig("dev")})
	if err != nil || vm.Name != "dev" {
		t.Fatalf("create = %+v, %v", vm, err)
	}
	if !r.OwnsImages(testContainerConfig("dev")) {
		t.Error("the router must report the container driver's image ownership")
	}
	if err := r.Start(ctx, "dev"); err != nil {
		t.Fatalf("the router must find the VM's owner: %v", err)
	}
	if f.ctrs["dev"].status != "running" {
		t.Error("not started")
	}
}

func TestContainerCloneDropsPortForwardsRestoreKeepsThem(t *testing.T) {
	ctx := context.Background()
	b, f := newTestContainer(t)
	c := testContainerConfig("dev")
	c.Ports = []config.Port{{Host: config.PortRange{Start: 8080, End: 8080}, Guest: config.PortRange{Start: 80, End: 80}}}
	mustCreate(t, b, c)
	if _, err := b.Snapshot(ctx, "dev", "clean"); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "dev", "clean"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "dev", "twin"); err != nil {
		t.Fatal(err)
	}
	creates := f.callsTo("create")
	if len(creates) != 3 {
		t.Fatalf("create calls = %d, want 3", len(creates))
	}
	for i, wantPublish := range []bool{true, true, false} {
		got := strings.Contains(strings.Join(creates[i], " "), "--publish 127.0.0.1:8080:80/tcp")
		if got != wantPublish {
			t.Errorf("create #%d publish = %v, want %v: %v", i, got, wantPublish, creates[i])
		}
	}
	if !strings.Contains(strings.Join(creates[2], " "), "--cpus 2") {
		t.Errorf("clone must keep the other create flags: %v", creates[2])
	}
}

func TestContainerPauseResumeNotSupported(t *testing.T) {
	b, _ := newTestContainer(t)
	if err := b.Pause(context.Background(), "dev"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Pause = %v, want ErrNotSupported", err)
	}
	if err := b.Resume(context.Background(), "dev"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Resume = %v, want ErrNotSupported", err)
	}
}
