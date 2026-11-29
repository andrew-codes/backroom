package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// This test runs the wsl2 driver against a Linux container instead of WSL, so
// the guest side of every operation (the tar pipelines of cp, the script wrapper
// of a terminal, the first-boot steps, export and import) runs against a real
// Linux userland on any host that has Docker. dockerWSL stands in for wsl.exe.
// It is off unless BACKROOM_E2E_WSL2_DOCKER is set, because it pulls an image.
//
//	BACKROOM_E2E_WSL2_DOCKER=1 go test -count=1 -run WSL2Docker -v ./internal/backend

const envWSL2Docker = "BACKROOM_E2E_WSL2_DOCKER"

// dockerWSL implements wsl.Runner on top of the docker CLI: a distro is a
// container named after it, "running" means the container runs.
type dockerWSL struct{ t *testing.T }

func (d dockerWSL) docker(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) (int, error) {
	cmd := osexec.CommandContext(ctx, "docker", args...) //nolint:gosec // test helper with fixed binary
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	var ee *osexec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

func (d dockerWSL) Output(ctx context.Context, args []string) ([]byte, error) {
	var out bytes.Buffer
	fail := func(err error) ([]byte, error) { return out.Bytes(), err }
	run := func(a ...string) error {
		code, err := d.docker(ctx, nil, &out, &out, a...)
		if err == nil && code != 0 {
			err = &wsl.ExitError{Code: code}
		}
		return err
	}
	switch args[0] {
	case "--import":
		name, rootfs := args[1], args[3]
		if err := run("import", rootfs, name+":img"); err != nil {
			return fail(err)
		}
		return fail(run("create", "--privileged", "--name", name, name+":img", "tail", "-f", "/dev/null"))
	case "--export":
		return fail(run("export", "-o", args[2], args[1]))
	case "--unregister":
		if err := run("rm", "-f", args[1]); err != nil {
			return fail(err)
		}
		return fail(run("rmi", "-f", args[1]+":img"))
	case "--terminate":
		return fail(run("kill", args[1]))
	case "--list":
		a := []string{"ps", "--format", "{{.Names}}", "--filter", "name=backroom-"}
		if slicesContains(args, "--running") {
			return fail(run(a...))
		}
		return fail(run(append(a, "--all")...))
	}
	return nil, fmt.Errorf("dockerWSL: unsupported wsl.exe arguments %q", args)
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (d dockerWSL) Stream(ctx context.Context, args []string, env map[string]string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	// --distribution X [--user U] --cd D --exec cmd...
	a := []string{"exec", "-i"}
	var distro string
	i := 0
loop:
	for i < len(args) {
		switch args[i] {
		case "--distribution":
			distro = args[i+1]
			i += 2
		case "--user":
			a = append(a, "-u", args[i+1])
			i += 2
		case "--cd":
			if args[i+1] != "~" {
				a = append(a, "-w", args[i+1])
			}
			i += 2
		case "--exec":
			i++
			break loop
		default:
			return 0, fmt.Errorf("dockerWSL: unsupported exec argument %q", args[i])
		}
	}
	// WSLENV lists the variables handed to the guest.
	for _, n := range strings.Split(env["WSLENV"], ":") {
		if v, ok := env[n]; ok && n != "WSLENV" {
			a = append(a, "-e", n+"="+v)
		}
	}
	a = append(a, distro)
	a = append(a, args[i:]...)
	return d.docker(ctx, stdin, stdout, stderr, a...)
}

func (d dockerWSL) Spawn(ctx context.Context, args []string) (int, error) {
	// The keeper: starting the container is what keeps the "distro" running.
	code, err := d.docker(ctx, nil, io.Discard, io.Discard, "start", args[1])
	if err != nil {
		return 0, fmt.Errorf("docker start: %w", err)
	}
	if code != 0 {
		return 0, fmt.Errorf("docker start: exit code %d", code)
	}
	return 1, nil
}

func dockerBundle(t *testing.T) string {
	t.Helper()
	arch := runtime.GOARCH
	dir := t.TempDir()
	out, err := osexec.Command("docker", "create", "--platform", "linux/"+arch, "debian:stable-slim", "/bin/true").Output() //nolint:gosec // test helper
	if err != nil {
		t.Skipf("cannot create a container to take a file system from: %v", err)
	}
	cid := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = osexec.Command("docker", "rm", "-f", cid).Run() })                                                   //nolint:gosec // test helper
	if b, err := osexec.Command("docker", "export", "-o", filepath.Join(dir, "rootfs.tar"), cid).CombinedOutput(); err != nil { //nolint:gosec // test helper
		t.Fatalf("docker export: %v: %s", err, b)
	}
	manifest := fmt.Sprintf(`{"schema":1,"arch":%q,"disk":"rootfs.tar","disk_format":"rootfs"}`, arch)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWSL2Docker(t *testing.T) {
	if os.Getenv(envWSL2Docker) == "" {
		t.Skipf("%s is not set", envWSL2Docker)
	}
	if _, err := osexec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	if err := osexec.Command("docker", "info").Run(); err != nil { //nolint:gosec // test helper
		t.Skipf("docker is not running: %v", err)
	}
	t.Setenv(EnvBootTimeout, "60s")
	ports := &fakePorts{}
	b := newWSL2(t.TempDir(), wsl.Client{Runner: dockerWSL{t}}, ports)
	b.statePoll = 100 * time.Millisecond
	ctx := context.Background()
	img := dockerBundle(t)

	src := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Name:      "dk1",
		Resources: config.Resources{CPUs: 1, Memory: 512 * config.MiB, Disk: 2 * config.GiB},
		Env:       map[string]string{"FROM_CONFIG": "yes"},
		Mounts:    []config.Mount{{Source: src, Target: "/opt/proj", Mode: config.MountCopy, Owner: "nobody"}},
		Provision: []config.Provision{{Name: "marker", Run: "echo provisioned >> /root/marker", Env: map[string]string{"X": "1"}}},
	}
	t.Cleanup(func() {
		for _, n := range []string{"dk1", "dk2"} {
			_ = b.Delete(context.WithoutCancel(ctx), n)
		}
		_, _ = dockerWSL{t}.Output(ctx, []string{"--unregister", wsl.DistroName("dk1")})
		_, _ = dockerWSL{t}.Output(ctx, []string{"--unregister", wsl.DistroName("dk2")})
	})
	if _, err := b.Create(ctx, CreateSpec{Config: cfg, ImagePath: img}); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	run := func(req ExecRequest) (ExecResult, error) { return b.Exec(ctx, "dk1", req) }

	// exec: output, exit code, env, user, dir, stdin.
	res, err := run(ExecRequest{Command: []string{"sh", "-c", `echo "$FROM_CONFIG $SECRET_X"; echo oops >&2; exit 3`}, Env: map[string]string{"SECRET_X": "s3 cr'et"}})
	if err != nil || res.ExitCode != 3 || string(res.Stdout) != "yes s3 cr'et\n" {
		t.Fatalf("exec = %+v, %v", res, err)
	}
	if !strings.Contains(string(res.Stderr), "oops") {
		t.Errorf("stderr = %q", res.Stderr)
	}
	if res, err = run(ExecRequest{Command: []string{"id", "-un"}, User: "nobody", Dir: "/tmp"}); err != nil || strings.TrimSpace(string(res.Stdout)) != "nobody" {
		t.Errorf("user exec = %+v, %v", res, err)
	}
	if res, err = run(ExecRequest{Command: []string{"id", "-nu", "65534"}, User: "65534"}); err != nil || strings.TrimSpace(string(res.Stdout)) != "nobody" {
		t.Errorf("numeric user exec = %+v, %v", res, err)
	}
	if res, err = run(ExecRequest{Command: []string{"pwd"}, Dir: "/var"}); err != nil || strings.TrimSpace(string(res.Stdout)) != "/var" {
		t.Errorf("dir exec = %+v, %v", res, err)
	}
	if res, err = run(ExecRequest{Command: []string{"tr", "a-z", "A-Z"}, Stdin: strings.NewReader("hello stdin")}); err != nil || string(res.Stdout) != "HELLO STDIN" {
		t.Errorf("stdin exec = %+v, %v", res, err)
	}

	// first boot: the copy mount (owned by nobody) and the provision step ran once.
	if res, err = run(ExecRequest{Command: []string{"sh", "-c", "cat /opt/proj/sub/a.txt; stat -c %U /opt/proj/sub/a.txt; cat /root/marker"}}); err != nil ||
		string(res.Stdout) != "alphanobody\nprovisioned\n" {
		t.Errorf("first boot = %+v, %v", res, err)
	}

	// cp both ways, into an existing directory and as a new name.
	if err := b.Copy(ctx, "dk1", CopyRequest{HostPath: src, GuestPath: "/srv", ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Copy(ctx, "dk1", CopyRequest{HostPath: src, GuestPath: "/srv/renamed", ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	if res, err = run(ExecRequest{Command: []string{"cat", "/srv/proj/sub/a.txt", "/srv/renamed/sub/a.txt"}}); err != nil || string(res.Stdout) != "alphaalpha" {
		t.Errorf("copied to guest: %+v, %v", res, err)
	}
	back := t.TempDir()
	if err := b.Copy(ctx, "dk1", CopyRequest{GuestPath: "/srv/renamed", HostPath: back}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(back, "renamed", "sub", "a.txt")); err != nil || string(got) != "alpha" { //nolint:gosec // test path
		t.Errorf("copied from guest: %q, %v", got, err)
	}
	if err := b.Copy(ctx, "dk1", CopyRequest{GuestPath: "/srv/missing", HostPath: back}); err == nil {
		t.Error("cp of a missing guest path succeeded")
	}

	// A terminal: the command sees a tty of the requested size, resize reaches it.
	var tty bytes.Buffer
	resize := make(chan TermSize, 1)
	go func() {
		time.Sleep(time.Second)
		resize <- TermSize{Rows: 40, Cols: 120}
	}()
	code, err := b.ExecStream(ctx, "dk1", ExecRequest{
		Command: []string{"sh", "-c", `[ -t 0 ] && echo "tty $(stty size)"; sleep 3; echo "after $(stty size)"; exit 4`},
		TTY:     true, Size: TermSize{Rows: 30, Cols: 100}, Resize: resize,
	}, &tty, nil)
	if err != nil || code != 4 || !strings.Contains(tty.String(), "tty 30 100") || !strings.Contains(tty.String(), "after 40 120") {
		t.Errorf("tty exec = %d, %q, %v", code, tty.String(), err)
	}

	// stop, snapshot, change, restore, branch.
	if err := b.Stop(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status(ctx, "dk1"); st.State != StateStopped {
		t.Errorf("status after stop = %+v", st)
	}
	if _, err := b.Snapshot(ctx, "dk1", "base"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if res, err = run(ExecRequest{Command: []string{"sh", "-c", "echo changed > /root/changed; cat /root/marker"}}); err != nil || string(res.Stdout) != "provisioned\n" {
		t.Errorf("second boot ran first-boot work again: %+v, %v", res, err)
	}
	if err := b.Stop(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(ctx, "dk1", "base"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if res, err = run(ExecRequest{Command: []string{"sh", "-c", "test ! -e /root/changed && cat /srv/renamed/sub/a.txt"}}); err != nil || string(res.Stdout) != "alpha" {
		t.Errorf("after restore: %+v, %v", res, err)
	}
	if err := b.Stop(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "dk1", "dk2"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "dk2"); err != nil {
		t.Fatal(err)
	}
	if res, err := b.Exec(ctx, "dk2", ExecRequest{Command: []string{"sh", "-c", "echo branch > /root/branch; cat /srv/proj/sub/a.txt"}}); err != nil || string(res.Stdout) != "alpha" {
		t.Errorf("branch exec: %+v, %v", res, err)
	}
	list, err := b.List(ctx)
	if err != nil || len(list) != 2 || list[1].State != StateRunning || list[0].State != StateStopped {
		t.Errorf("List = %+v, %v", list, err)
	}
	if err := b.StopGraceful(ctx, "dk2", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if res, err = run(ExecRequest{Command: []string{"test", "!", "-e", "/root/branch"}}); err != nil || res.ExitCode != 0 {
		t.Errorf("branch leaked into its source: %+v, %v", res, err)
	}
	if err := b.Delete(ctx, "dk2"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "dk1"); err != nil {
		t.Fatal(err)
	}
	if l, _ := b.List(ctx); len(l) != 0 {
		t.Errorf("List after delete = %+v", l)
	}
}
