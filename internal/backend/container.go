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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// The container driver runs a Linux guest as a container of Apple's
// `container` tool: one lightweight VM per container, on Apple silicon with
// macOS 26. It is pure Go and compiles everywhere so its logic is unit-tested
// everywhere; only drivers_container_darwin.go registers it. See
// agent-docs/decisions/0021-apple-container-driver.md.

// containerIdleCommand keeps the container's init process alive, because a
// base image's own command (a shell) would exit at once and stop the VM.
var containerIdleCommand = []string{"tail", "-f", "/dev/null"}

const (
	containerLabel = "backroom.vm"
	// containerStopGrace is how long Stop waits for the guest after SIGTERM.
	containerStopGrace = time.Second
	containerRegistry  = "backroom.local"
)

type containerBackend struct {
	cli   containerCLI
	store containerStore
	now   func() time.Time
}

var (
	_ Backend         = (*containerBackend)(nil)
	_ GracefulStopper = (*containerBackend)(nil)
	_ ImageOwner      = (*containerBackend)(nil)
)

func newContainerBackend(cli containerCLI, home string) *containerBackend {
	return &containerBackend{cli: cli, store: containerStore{root: filepath.Join(home, "container")}, now: time.Now}
}

// Name implements Backend.
func (b *containerBackend) Name() string { return config.BackendContainer }

// OwnsImages is always true: images are OCI references the tool pulls itself,
// never bundles of the shared image store.
func (b *containerBackend) OwnsImages(config.Config) bool { return true }

func (b *containerBackend) run(ctx context.Context, args ...string) (string, error) {
	return containerRun(ctx, b.cli, args...)
}

// imageRef is the OCI reference the definition names.
func containerImageRef(r config.ImageRef) string {
	if r.Tag == "" && r.Digest != "" {
		return r.Name + "@" + r.Digest
	}
	return r.Name + ":" + orDefault(r.Tag)
}

// checkContainerDefinition rejects what a container cannot do, at create, so
// the mistake shows before anything runs.
func checkContainerDefinition(c config.Config) error {
	if c.Network.EffectiveMode() == config.NetworkNone {
		return fmt.Errorf("network.mode none is %w by the container backend: the tool always attaches a network; use nat, or the vz or qemu backend", ErrNotSupported)
	}
	if err := checkDisplay("the container backend", c.Display, "a container has no display", 1); err != nil {
		return err
	}
	if err := checkMounts(image.OSLinux, c.Mounts, ""); err != nil {
		return err
	}
	for i, m := range c.Mounts {
		if m.Mode != config.MountCopy {
			if src := expandedSource(m); strings.Contains(src, ",") || strings.Contains(m.Target, ",") {
				return fmt.Errorf("mounts[%d]: the container tool takes a mount as a comma separated list, so source %q and target %q cannot contain a comma", i, src, m.Target)
			}
			if st, err := os.Stat(expandedSource(m)); err != nil || !st.IsDir() {
				return fmt.Errorf("mounts[%d]: source %q is not a directory on this host", i, m.Source)
			}
		}
	}
	return checkProvision(image.OSLinux, c.Provision)
}

func expandedSource(m config.Mount) string {
	p, err := m.ResolveSource()
	if err != nil {
		return m.Source
	}
	return p
}

// containerFlags are the `container create` flags that come from the
// definition. They are stored so a restore or a clone builds the same VM.
func containerFlags(c config.Config) (flags, publish []string, copies []vmMount, err error) {
	mounts, err := resolveMounts(c.Mounts)
	if err != nil {
		return nil, nil, nil, err
	}
	if c.Resources.CPUs > 0 {
		flags = append(flags, "--cpus", strconv.Itoa(c.Resources.CPUs))
	}
	if c.Resources.Memory > 0 {
		flags = append(flags, "--memory", strconv.FormatUint(max(uint64(c.Resources.Memory)>>20, 1), 10)+"M")
	}
	for _, m := range mounts {
		if m.isCopy() {
			copies = append(copies, m)
			continue
		}
		spec := "type=bind,source=" + m.Source + ",target=" + m.Target
		if m.ReadOnly {
			spec += ",readonly"
		}
		flags = append(flags, "--mount", spec)
	}
	for _, f := range c.Forwards() {
		proto := f.Protocol
		if proto == "" {
			proto = "tcp"
		}
		publish = append(publish, "--publish", fmt.Sprintf("127.0.0.1:%d:%d/%s", f.Host, f.Guest, proto))
	}
	return flags, publish, copies, nil
}

func (b *containerBackend) createArgs(id, img string, flags, publish []string) []string {
	args := []string{"create", "--name", id, "--label", containerLabel + "=" + id, "--init", "--entrypoint", containerIdleCommand[0]}
	args = append(args, flags...)
	args = append(args, publish...)
	args = append(args, img)
	return append(args, containerIdleCommand[1:]...)
}

// Create defines the container from the image and records the rest of the
// definition. The container is stopped until Start.
func (b *containerBackend) Create(ctx context.Context, spec CreateSpec) (VM, error) {
	c := spec.Config
	id := c.Name
	if !validContainerName(id) {
		return VM{}, fmt.Errorf("invalid vm name %q for the container backend: use lower case letters, digits, '.', '_' and '-'", id)
	}
	if err := b.cli.Available(); err != nil {
		return VM{}, err
	}
	if err := checkContainerDefinition(c); err != nil {
		return VM{}, err
	}
	if _, err := b.store.load(id); err == nil {
		return VM{}, fmt.Errorf("%w: %q; remove it with `backroom down %s`", ErrExists, id, id)
	}
	if _, found, err := b.inspect(ctx, id); err != nil {
		return VM{}, err
	} else if found {
		return VM{}, fmt.Errorf("%w: the container tool already has a container named %q that backroom does not manage", ErrExists, id)
	}
	flags, publish, copies, err := containerFlags(c)
	if err != nil {
		return VM{}, err
	}
	img := containerImageRef(c.Image)
	if _, err := b.run(ctx, b.createArgs(id, img, flags, publish)...); err != nil {
		return VM{}, fmt.Errorf("create %q from %s: %w", id, img, err)
	}
	sp := containerSpec{
		ID: id, Created: b.now().UTC(), Image: img, Current: img, Flags: flags, Publish: publish,
		Exec: c.ExecDefaults(), Provision: c.Provision, Copies: copies,
	}
	if err := b.store.save(sp); err != nil {
		_, _ = b.run(context.WithoutCancel(ctx), "delete", id)
		return VM{}, err
	}
	return VM{ID: id, Name: id}, nil
}

// Start starts the container, then copies the copy mounts into it and runs
// the provision steps, each once. A failure stops the container; the part that
// failed is repeated on the next Start.
func (b *containerBackend) Start(ctx context.Context, id string) error {
	sp, err := b.store.load(id)
	if err != nil {
		return err
	}
	if err := b.cli.Available(); err != nil {
		return err
	}
	snap, found, err := b.inspect(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the container tool lost %q; run `backroom down %s` and bring it up again", id, id)
	}
	if snap.state() != StateRunning {
		if _, err := b.run(ctx, "start", id); err != nil {
			return fmt.Errorf("start %q: %w", id, err)
		}
	}
	if !sp.Started {
		sp.Started = true
		if err := b.store.save(sp); err != nil {
			return err
		}
	}
	if err := b.setup(ctx, &sp); err != nil {
		_, _ = b.run(context.WithoutCancel(ctx), "stop", "--time", "1", id)
		return Booted(err)
	}
	return nil
}

// setup does the first-start work.
func (b *containerBackend) setup(ctx context.Context, sp *containerSpec) error {
	if !sp.Copied && len(sp.Copies) > 0 {
		for _, m := range sp.Copies {
			if err := b.copyMount(ctx, sp.ID, m); err != nil {
				return fmt.Errorf("copy %s to %s: %w", m.Source, m.Target, err)
			}
		}
	}
	if !sp.Copied {
		sp.Copied = true
		if err := b.store.save(*sp); err != nil {
			return err
		}
	}
	if !sp.Provisioned && len(sp.Provision) > 0 {
		for _, step := range sp.Provision {
			if err := b.provisionStep(ctx, sp.ID, step); err != nil {
				return err
			}
		}
	}
	if !sp.Provisioned {
		sp.Provisioned = true
		return b.store.save(*sp)
	}
	return nil
}

func (b *containerBackend) provisionStep(ctx context.Context, id string, step config.Provision) error {
	parent := ctx
	if step.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(step.Timeout))
		defer cancel()
	}
	cmd, err := provisionCommand(image.OSLinux, step.Shell, step.Run)
	if err != nil {
		return fmt.Errorf("provision step %q: %w", step.Name, err)
	}
	var out bytes.Buffer
	code, err := b.execIn(ctx, id, ExecRequest{Command: cmd, Env: step.Env, User: step.User}, &out, &out)
	if err != nil {
		if step.Timeout > 0 && parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("provision step %q timed out after %s", step.Name, step.Timeout)
		}
		return fmt.Errorf("provision step %q: %w", step.Name, err)
	}
	if code != 0 {
		return fmt.Errorf("provision step %q failed with exit code %d\n%s", step.Name, code, containerTail(out.String(), 2000))
	}
	return nil
}

func containerTail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// copyMount makes the guest target hold the host directory: the target is
// created, then each entry of the source goes into it, so an existing target
// is merged into.
func (b *containerBackend) copyMount(ctx context.Context, id string, m vmMount) error {
	if err := b.guestRun(ctx, id, "mkdir", "-p", m.Target); err != nil {
		return fmt.Errorf("create %s: %w", m.Target, err)
	}
	entries, err := os.ReadDir(m.Source)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, err := b.run(ctx, "copy", filepath.Join(m.Source, e.Name()), id+":"+strings.TrimSuffix(m.Target, "/")+"/"); err != nil {
			return err
		}
	}
	if m.Owner != "" {
		if err := b.guestRun(ctx, id, "chown", "-R", "--", m.Owner, m.Target); err != nil {
			return fmt.Errorf("make %s the owner of %s: %w", m.Owner, m.Target, err)
		}
	}
	return nil
}

// guestRun runs a command in the container and turns a failure into an error
// with the tail of its output.
func (b *containerBackend) guestRun(ctx context.Context, id string, cmd ...string) error {
	var out bytes.Buffer
	code, err := b.execIn(ctx, id, ExecRequest{Command: cmd}, &out, &out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s failed with exit code %d\n%s", cmd[0], code, containerTail(out.String(), 2000))
	}
	return nil
}

// Stop shuts the container down: SIGTERM to the guest's init, then SIGKILL
// after a second.
func (b *containerBackend) Stop(ctx context.Context, id string) error {
	return b.stop(ctx, id, containerStopGrace)
}

// StopGraceful implements GracefulStopper: the tool sends SIGTERM and waits
// grace before it kills the guest.
func (b *containerBackend) StopGraceful(ctx context.Context, id string, grace time.Duration) error {
	return b.stop(ctx, id, grace)
}

func (b *containerBackend) stop(ctx context.Context, id string, grace time.Duration) error {
	if _, err := b.store.load(id); err != nil {
		return err
	}
	snap, found, err := b.inspect(ctx, id)
	if err != nil {
		return err
	}
	if !found || snap.state() != StateRunning {
		return nil
	}
	secs := max(int64((grace+time.Second-1)/time.Second), 1)
	if _, err := b.run(ctx, "stop", "--time", strconv.FormatInt(secs, 10), id); err != nil {
		return fmt.Errorf("stop %q: %w", id, err)
	}
	return nil
}

// Delete removes the container, the images this VM created and its record.
func (b *containerBackend) Delete(ctx context.Context, id string) error {
	sp, err := b.store.load(id)
	if err != nil {
		return err
	}
	snap, found, err := b.inspect(ctx, id)
	if err != nil {
		return err
	}
	if found {
		if snap.state() == StateRunning {
			if _, err := b.run(ctx, "kill", id); err != nil {
				return fmt.Errorf("stop %q: %w", id, err)
			}
		}
		if _, err := b.run(ctx, "delete", id); err != nil {
			return fmt.Errorf("delete %q: %w", id, err)
		}
	}
	for _, ref := range sp.Owned {
		// An image another VM still builds on stays; this is only clean-up.
		_, _ = b.run(ctx, "image", "delete", ref)
	}
	return b.store.remove(id)
}

// containerView is the part of `container inspect` and `container list` the
// driver reads.
type containerView struct {
	Status        string `json:"status"`
	Configuration struct {
		ID string `json:"id"`
	} `json:"configuration"`
	Networks []struct {
		IPv4Address string `json:"ipv4Address"`
		Address     string `json:"address"`
	} `json:"networks"`
}

func (v containerView) state() State {
	switch strings.ToLower(v.Status) {
	case "running":
		return StateRunning
	case "stopped", "stopping", "exited":
		return StateStopped
	}
	return StateUnknown
}

func (v containerView) addr() string {
	for _, n := range v.Networks {
		a := n.IPv4Address
		if a == "" {
			a = n.Address
		}
		if a != "" {
			return strings.SplitN(a, "/", 2)[0]
		}
	}
	return ""
}

// parseContainerViews reads the JSON the tool prints: an array, or one object.
func parseContainerViews(out string) ([]containerView, error) {
	out = strings.TrimSpace(out)
	if out == "" {
		return nil, nil
	}
	var many []containerView
	if strings.HasPrefix(out, "[") {
		if err := json.Unmarshal([]byte(out), &many); err != nil {
			return nil, fmt.Errorf("read container output: %w", err)
		}
		return many, nil
	}
	var one containerView
	if err := json.Unmarshal([]byte(out), &one); err != nil {
		return nil, fmt.Errorf("read container output: %w", err)
	}
	return []containerView{one}, nil
}

// inspect asks the tool about one container. found is false when it has none.
func (b *containerBackend) inspect(ctx context.Context, id string) (containerView, bool, error) {
	out, err := b.run(ctx, "inspect", id)
	if err != nil {
		if isContainerNotFound(err) {
			return containerView{}, false, nil
		}
		return containerView{}, false, err
	}
	views, err := parseContainerViews(out)
	if err != nil {
		return containerView{}, false, err
	}
	for _, v := range views {
		if v.Configuration.ID == id || (v.Configuration.ID == "" && len(views) == 1) {
			return v, true, nil
		}
	}
	return containerView{}, false, nil
}

// status builds the Status of a stored VM from the tool's view.
func containerStatus(sp containerSpec, v containerView, found bool) Status {
	st := Status{VM: VM{ID: sp.ID, Name: sp.ID}, State: StateUnknown}
	if !found {
		return st
	}
	st.State = v.state()
	if st.State == StateStopped && !sp.Started {
		st.State = StateCreated
	}
	if st.State == StateRunning {
		st.Addr = v.addr()
	}
	return st
}

// Status implements Backend. A VM backroom has no record of is ErrNotFound
// without asking the tool, so a host without it is not an error for the router.
func (b *containerBackend) Status(ctx context.Context, id string) (Status, error) {
	sp, err := b.store.load(id)
	if err != nil {
		return Status{}, err
	}
	v, found, err := b.inspect(ctx, id)
	if err != nil {
		return Status{}, err
	}
	return containerStatus(sp, v, found), nil
}

// List implements Backend.
func (b *containerBackend) List(ctx context.Context) ([]Status, error) {
	ids, err := b.store.ids()
	if err != nil {
		return nil, err
	}
	out := []Status{}
	if len(ids) == 0 {
		return out, nil
	}
	raw, err := b.run(ctx, "list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	views, err := parseContainerViews(raw)
	if err != nil {
		return nil, err
	}
	byID := map[string]containerView{}
	for _, v := range views {
		byID[v.Configuration.ID] = v
	}
	for _, id := range ids {
		sp, err := b.store.load(id)
		if err != nil {
			return nil, err
		}
		v, found := byID[id]
		out = append(out, containerStatus(sp, v, found))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].VM.Name < out[j].VM.Name })
	return out, nil
}

// Screenshot implements Backend: a container has no display.
func (b *containerBackend) Screenshot(context.Context, string) ([]byte, error) {
	return nil, fmt.Errorf("screenshot: %w: a container has no display; use exec to inspect the guest", ErrNotSupported)
}

// Input implements Backend: a container has no keyboard or pointer.
func (b *containerBackend) Input(context.Context, string, InputEvent) error {
	return fmt.Errorf("input: %w: a container has no display, keyboard or pointer; use exec", ErrNotSupported)
}

// Pause implements Backend: the container tool has no way to freeze a container.
func (b *containerBackend) Pause(context.Context, string) error {
	return fmt.Errorf("pause: %w: the container tool cannot freeze a container; use stop, or the vz or qemu backend", ErrNotSupported)
}

// Resume implements Backend: see Pause.
func (b *containerBackend) Resume(context.Context, string) error {
	return fmt.Errorf("resume: %w: the container tool cannot freeze a container, so there is nothing to resume", ErrNotSupported)
}

// Exec implements Backend.
func (b *containerBackend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	var stdout, stderr bytes.Buffer
	code, err := b.ExecStream(ctx, id, req, &stdout, &stderr)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: code, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
}

// ExecStream implements Backend.
func (b *containerBackend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	sp, err := b.store.load(id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(sp.Exec, req); err != nil {
		return 0, err
	}
	return b.execIn(ctx, id, req, stdout, stderr)
}

// execIn runs req in the container without exec defaults.
func (b *containerBackend) execIn(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	if len(req.Command) == 0 {
		return 0, errors.New("exec: no command given")
	}
	if err := b.cli.Available(); err != nil {
		return 0, err
	}
	snap, found, err := b.inspect(ctx, id)
	if err != nil {
		return 0, err
	}
	if !found || snap.state() != StateRunning {
		return 0, fmt.Errorf("vm %q is not running; start it with `backroom up`", id)
	}
	env := req.Env
	if req.TTY {
		if _, ok := env["TERM"]; !ok {
			env = withEntry(env, "TERM", "xterm")
		}
	}
	args := []string{"exec"}
	if req.Stdin != nil || req.TTY {
		args = append(args, "--interactive")
	}
	if req.TTY {
		args = append(args, "--tty")
	}
	if len(env) > 0 {
		// Values travel in a file, not on the command line, so a secret is
		// not visible in the host's process list.
		path, err := writeEnvFile(env)
		if err != nil {
			return 0, err
		}
		defer func() { _ = os.Remove(path) }()
		args = append(args, "--env-file", path)
	}
	if req.User != "" {
		args = append(args, "--user", req.User)
	}
	if req.Dir != "" {
		args = append(args, "--workdir", req.Dir)
	}
	args = append(args, id)
	args = append(args, req.Command...)
	return b.cli.Run(ctx, args, containerIO{
		Stdin: req.Stdin, Stdout: stdout, Stderr: stderr,
		TTY: req.TTY, Size: req.Size, Resize: req.Resize,
	})
}

func withEntry(m map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(m)+1)
	for key, val := range m {
		out[key] = val
	}
	out[k] = v
	return out
}

// writeEnvFile writes KEY=VALUE lines to a private temporary file. The tool's
// env file has no escaping, so a name or value that would break a line is
// refused rather than mangled.
func writeEnvFile(env map[string]string) (string, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	for _, k := range keys {
		v := env[k]
		if k == "" || strings.ContainsAny(k, "=\n\r") {
			return "", fmt.Errorf("environment variable name %q is not valid for the container backend", k)
		}
		if strings.ContainsAny(v, "\n\r") {
			return "", fmt.Errorf("environment variable %s has a line break in its value, which the container tool's env file cannot hold", k)
		}
		buf.WriteString(k + "=" + v + "\n")
	}
	f, err := os.CreateTemp("", "backroom-env-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if err := os.Chmod(f.Name(), 0o600); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// Copy implements Backend with the tool's own copy command. Like cp -r, a
// host-to-guest copy goes into the destination when that is an existing
// directory of the guest, else becomes it.
func (b *containerBackend) Copy(ctx context.Context, id string, req CopyRequest) error {
	if _, err := b.store.load(id); err != nil {
		return err
	}
	if err := b.cli.Available(); err != nil {
		return err
	}
	snap, found, err := b.inspect(ctx, id)
	if err != nil {
		return err
	}
	if !found || snap.state() != StateRunning {
		return fmt.Errorf("vm %q is not running; start it with `backroom up`", id)
	}
	if !strings.HasPrefix(req.GuestPath, "/") {
		return fmt.Errorf("guest path %q must be absolute", req.GuestPath)
	}
	if !req.ToGuest {
		_, err := b.run(ctx, "copy", id+":"+req.GuestPath, req.HostPath)
		return err
	}
	dst := req.GuestPath
	var out bytes.Buffer
	if code, err := b.execIn(ctx, id, ExecRequest{Command: []string{"/bin/sh", "-c", `test -d "$1"`, "sh", dst}}, &out, &out); err != nil {
		return err
	} else if code == 0 {
		dst = strings.TrimSuffix(dst, "/") + "/"
	}
	_, err = b.run(ctx, "copy", req.HostPath, id+":"+dst)
	return err
}

// requireStopped refuses with ErrRunning while the container runs.
func (b *containerBackend) requireStopped(ctx context.Context, id string) error {
	v, found, err := b.inspect(ctx, id)
	if err != nil {
		return err
	}
	if found && v.state() == StateRunning {
		return fmt.Errorf("%w: %q must be stopped first", ErrRunning, id)
	}
	return nil
}
