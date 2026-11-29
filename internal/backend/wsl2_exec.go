package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/wsl"
)

// wsl2Guest runs commands in one distro as root, the way the guest agent does
// for the other drivers. It is what provision steps and copy mounts use.
type wsl2Guest struct {
	b  *wsl2Backend
	id string
}

var _ guestClient = (*wsl2Guest)(nil)

func (b *wsl2Backend) guest(id string) *wsl2Guest { return &wsl2Guest{b: b, id: id} }

// Exec runs command in the distro and collects its output. An empty user is root.
func (g *wsl2Guest) Exec(ctx context.Context, command []string, env map[string]string, dir, user string) (agent.Response, error) {
	if user == "" {
		user = "root"
	}
	user, err := g.b.resolveUser(ctx, g.id, user)
	if err != nil {
		return agent.Response{}, err
	}
	var out, errb bytes.Buffer
	code, err := g.b.ctl.Exec(ctx, wsl.ExecSpec{Distro: wsl.DistroName(g.id), User: user, Dir: dir, Command: command, Env: env}, nil, &out, &errb)
	if err != nil {
		return agent.Response{}, err
	}
	return agent.Response{ExitCode: code, Stdout: out.Bytes(), Stderr: errb.Bytes()}, nil
}

// PutAs copies the host tree to dir/name in the distro, creating dir.
func (g *wsl2Guest) PutAs(ctx context.Context, hostPath, dir, name string) error {
	return g.put(ctx, hostPath, dir, name)
}

// resolveUser turns a numeric user id into the name wsl.exe wants.
func (b *wsl2Backend) resolveUser(ctx context.Context, id, user string) (string, error) {
	if _, err := strconv.ParseUint(user, 10, 32); err != nil {
		return user, nil
	}
	var out bytes.Buffer
	code, err := b.ctl.Exec(ctx, wsl.ExecSpec{Distro: wsl.DistroName(id), User: "root", Dir: "/", Command: []string{"id", "-nu", user}}, nil, &out, nil)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(out.String())
	if code != 0 || name == "" {
		return "", fmt.Errorf("the guest has no user with id %s", user)
	}
	return name, nil
}

// requireRunning loads the VM and checks that its distro runs.
func (b *wsl2Backend) requireRunning(ctx context.Context, id string) (*wsl2Record, error) {
	rec, _, err := b.load(id)
	if err != nil {
		return nil, err
	}
	up, err := b.ctl.Running(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(up, wsl.DistroName(id)) {
		return nil, fmt.Errorf("vm %q is not running", id)
	}
	return rec, nil
}

// Exec runs a command in the distro and waits for it.
func (b *wsl2Backend) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	var out, errb bytes.Buffer
	code, err := b.ExecStream(ctx, id, req, &out, &errb)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: code, Stdout: out.Bytes(), Stderr: errb.Bytes()}, nil
}

// ExecStream runs a command in the distro through `wsl.exe --exec`, so there
// is no shell between backroom and the command, and streams its output.
// Environment variables travel in the process environment (WSLENV), not on a
// command line, so secrets stay out of process listings.
func (b *wsl2Backend) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	rec, err := b.requireRunning(ctx, id)
	if err != nil {
		return 0, err
	}
	if req, err = applyExecDefaults(rec.Exec, req); err != nil {
		return 0, err
	}
	if len(req.Command) == 0 {
		return 0, errors.New("exec: no command")
	}
	user := req.User
	if user != "" {
		if user, err = b.resolveUser(ctx, id, user); err != nil {
			return 0, err
		}
	}
	spec := wsl.ExecSpec{Distro: wsl.DistroName(id), User: user, Dir: req.Dir, Command: req.Command, Env: req.Env}
	if !req.TTY {
		return b.ctl.Exec(ctx, spec, req.Stdin, stdout, stderr)
	}
	return b.execTTY(ctx, id, spec, req, stdout)
}

// execTTY runs the command on a pseudo-terminal that util-linux's script makes
// in the guest: wsl.exe has none to give when backroom's own standard streams
// are pipes. The terminal merges stderr into stdout. The size is set before
// the command starts, and a resize is applied to the terminal from outside,
// which makes the kernel signal the command with SIGWINCH.
func (b *wsl2Backend) execTTY(ctx context.Context, id string, spec wsl.ExecSpec, req ExecRequest, stdout io.Writer) (int, error) {
	var tok [8]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return 0, err
	}
	ttyFile := "/tmp/.backroom-tty-" + hex.EncodeToString(tok[:])
	script := ""
	if req.Size.Rows > 0 && req.Size.Cols > 0 {
		script = fmt.Sprintf("stty rows %d cols %d 2>/dev/null; ", req.Size.Rows, req.Size.Cols)
	}
	script += "tty > " + ttyFile + " 2>/dev/null; exec " + shellJoin(spec.Command)
	spec.Command = []string{"script", "-qefc", script, "/dev/null"}

	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case sz, ok := <-req.Resize:
				if !ok {
					return
				}
				if sz.Rows == 0 || sz.Cols == 0 {
					continue
				}
				const resize = `stty -F "$(cat "$1")" rows "$2" cols "$3"`
				_, _ = b.guest(id).Exec(ctx, []string{"/bin/sh", "-c", resize, "sh", ttyFile, strconv.Itoa(int(sz.Rows)), strconv.Itoa(int(sz.Cols))}, nil, "", "")
			}
		}
	}()
	code, err := b.ctl.Exec(ctx, spec, req.Stdin, stdout, nil)
	close(done)
	<-stopped
	_, _ = b.guest(id).Exec(context.WithoutCancel(ctx), []string{"rm", "-f", ttyFile}, nil, "", "")
	return code, err
}

// shellJoin quotes argv into one string a POSIX shell reads back as the same words.
func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// Copy copies a file or directory between the host and a running distro with
// the rules of cp: the tree travels as a tar stream through wsl.exe's pipes,
// packed on one side by backroom and unpacked on the other by the guest's tar.
func (b *wsl2Backend) Copy(ctx context.Context, id string, req CopyRequest) error {
	if _, err := b.requireRunning(ctx, id); err != nil {
		return err
	}
	g := b.guest(id)
	if req.ToGuest {
		return g.put(ctx, req.HostPath, req.GuestPath, "")
	}
	return g.get(ctx, req.GuestPath, req.HostPath)
}

// put unpacks the host tree under parent, the way cp names it: as name when
// given (into dir guestPath), else into guestPath when that is a directory,
// else as guestPath.
func (g *wsl2Guest) put(ctx context.Context, hostPath, guestPath, name string) error {
	if _, err := os.Lstat(hostPath); err != nil {
		return err
	}
	parent, top := guestPath, name
	if name == "" {
		isDir, err := g.isDir(ctx, guestPath)
		if err != nil {
			return err
		}
		if isDir {
			top = filepath.Base(hostPath)
		} else {
			parent, top = path.Dir(guestPath), path.Base(guestPath)
		}
	}
	pr, pw := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := agent.PackTar(pw, hostPath, top)
		_ = pw.CloseWithError(err)
		packed <- err
	}()
	var errb bytes.Buffer
	const script = `mkdir -p "$1" && tar -xf - -C "$1"`
	code, err := g.b.ctl.Exec(ctx, wsl.ExecSpec{Distro: wsl.DistroName(g.id), User: "root", Dir: "/", Command: []string{"/bin/sh", "-c", script, "sh", parent}}, pr, nil, &errb)
	_ = pr.Close()
	if perr := <-packed; perr != nil && !errors.Is(perr, io.ErrClosedPipe) {
		return perr
	}
	switch {
	case err != nil:
		return err
	case code != 0:
		return fmt.Errorf("guest put: tar exited with code %d: %s", code, strings.TrimSpace(errb.String()))
	}
	return nil
}

func (g *wsl2Guest) isDir(ctx context.Context, p string) (bool, error) {
	code, err := g.b.ctl.Exec(ctx, wsl.ExecSpec{Distro: wsl.DistroName(g.id), User: "root", Dir: "/", Command: []string{"test", "-d", p}}, nil, nil, nil)
	return code == 0, err
}

// get packs the guest's tree with its tar and unpacks it on the host.
func (g *wsl2Guest) get(ctx context.Context, guestPath, hostPath string) error {
	clean := path.Clean(guestPath)
	if clean == "/" || clean == "." {
		return fmt.Errorf("guest get: %q is not a file or directory below the root", guestPath)
	}
	dir, base := path.Dir(clean), path.Base(clean)
	pr, pw := io.Pipe()
	ran := make(chan error, 1)
	go func() {
		var errb bytes.Buffer
		code, err := g.b.ctl.Exec(ctx, wsl.ExecSpec{Distro: wsl.DistroName(g.id), User: "root", Dir: "/", Command: []string{"tar", "-cf", "-", "-C", dir, "./" + base}}, nil, pw, &errb)
		if err == nil && code != 0 {
			err = fmt.Errorf("guest get: tar exited with code %d: %s", code, strings.TrimSpace(errb.String()))
		}
		_ = pw.CloseWithError(err)
		ran <- err
	}()
	xerr := agent.ExtractTar(pr, hostPath)
	if xerr == nil {
		// The reader stops at the end-of-archive marker; tar pads after it.
		// Read that out so the guest's writes do not fail on a closed pipe.
		_, _ = io.Copy(io.Discard, pr)
	}
	_ = pr.CloseWithError(xerr)
	if rerr := <-ran; rerr != nil {
		return rerr
	}
	return xerr
}
