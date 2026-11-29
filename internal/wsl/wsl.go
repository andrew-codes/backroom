// Package wsl drives wsl.exe, the command line of Windows Subsystem for Linux.
// It is the control plane of the wsl2 backend: import, export, unregister and
// terminate distros, list which run, and run commands in one. Everything goes
// through the Runner interface, so the argument lists and the parsing of
// wsl.exe's output are unit-tested on any OS with a fake.
package wsl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"
)

// Prefix is put in front of every distro name, so backroom distros are easy to
// tell from the user's own and List never touches the latter.
const Prefix = "backroom-"

// DistroName is the WSL distro name of the backroom VM called name.
func DistroName(name string) string { return Prefix + name }

var distroPattern = regexp.MustCompile(`^backroom-[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// VMName is the backroom VM name of a distro, and false for distros that are
// not backroom's.
func VMName(distro string) (string, bool) {
	if !distroPattern.MatchString(distro) {
		return "", false
	}
	return strings.TrimPrefix(distro, Prefix), true
}

// Runner starts wsl.exe processes. ExecRunner is the real one.
type Runner interface {
	// Output runs wsl.exe with args to completion and returns its standard
	// output and standard error, combined. A non-zero exit is an *ExitError.
	Output(ctx context.Context, args []string) ([]byte, error)
	// Stream runs wsl.exe with args and env added to its environment, copying
	// stdin to it and its output to stdout and stderr (a nil writer discards).
	// It returns the process exit code. An error means it could not be run or
	// ctx ended; a non-zero exit is not an error.
	Stream(ctx context.Context, args []string, env map[string]string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// Spawn starts wsl.exe with args detached from this process and returns
	// its pid. The process outlives the caller.
	Spawn(ctx context.Context, args []string) (int, error)
}

// ExitError is a wsl.exe run that exited non-zero.
type ExitError struct {
	Code   int
	Output string
}

func (e *ExitError) Error() string {
	if e.Output == "" {
		return fmt.Sprintf("wsl.exe exited with code %d", e.Code)
	}
	return fmt.Sprintf("wsl.exe exited with code %d: %s", e.Code, e.Output)
}

// Client is the wsl.exe operations the driver needs.
type Client struct {
	Runner Runner
	// Getenv reads the host environment; nil means no variables are set. It
	// supplies the WSLENV the caller already has, which exec extends.
	Getenv func(string) string
}

// Decode turns wsl.exe output into text. wsl.exe writes UTF-16LE to a pipe
// unless WSL_UTF8=1 is honoured (newer builds), so both are accepted. Text
// whose odd bytes are mostly NUL is UTF-16.
func Decode(b []byte) string {
	if len(b) >= 2 && b[0] == 0xff && b[1] == 0xfe {
		b = b[2:]
	}
	zeros, odd := 0, 0
	for i := 1; i < len(b) && i < 128; i += 2 {
		odd++
		if b[i] == 0 {
			zeros++
		}
	}
	utf16le := odd > 0 && zeros*2 > odd
	if !utf16le {
		return strings.ReplaceAll(string(b), "\x00", "")
	}
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
	}
	return string(utf16.Decode(u))
}

// run runs wsl.exe and decodes a failure's output into the error.
func (c Client) run(ctx context.Context, args ...string) (string, error) {
	out, err := c.Runner.Output(ctx, args)
	text := strings.TrimSpace(Decode(out))
	var ee *ExitError
	if errors.As(err, &ee) {
		ee.Output = text
		return text, ee
	}
	return text, err
}

// Import creates the distro name from the root file system archive rootfs,
// stored under dir, as a WSL 2 distro.
func (c Client) Import(ctx context.Context, name, dir, rootfs string) error {
	_, err := c.run(ctx, "--import", name, dir, rootfs, "--version", "2")
	return wrap("import "+name, err)
}

// Export writes the distro to a tar archive at file. The distro must not run.
func (c Client) Export(ctx context.Context, name, file string) error {
	_, err := c.run(ctx, "--export", name, file)
	return wrap("export "+name, err)
}

// Unregister deletes the distro and its disk.
func (c Client) Unregister(ctx context.Context, name string) error {
	_, err := c.run(ctx, "--unregister", name)
	return wrap("unregister "+name, err)
}

// Terminate stops the distro. A distro that is not running is not an error.
func (c Client) Terminate(ctx context.Context, name string) error {
	_, err := c.run(ctx, "--terminate", name)
	return wrap("terminate "+name, err)
}

func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("wsl %s: %w", op, err)
}

// Names lists the backroom distros that are registered, sorted.
func (c Client) Names(ctx context.Context) ([]string, error) {
	return c.list(ctx, "no installed distributions", "--list", "--quiet")
}

// Running lists the backroom distros that are running, sorted.
func (c Client) Running(ctx context.Context) ([]string, error) {
	return c.list(ctx, "no running distributions", "--list", "--running", "--quiet")
}

// A listing with nothing to show exits non-zero with a sentence. The exact
// code is unverified against a real wsl.exe: 1 and 0xFFFFFFFF (-1 as a signed
// 32-bit value, which Go may report either way) are the known candidates. The
// code alone is not trusted, since 1 is also a generic failure: the output
// must carry the English sentence too, so a non-English wsl.exe fails closed.
const (
	emptyListExit               = 1
	emptyListExitUnsigned int64 = 0xFFFFFFFF
)

func isEmptyListExit(code int) bool {
	return code == emptyListExit || code == -1 || int64(code) == emptyListExitUnsigned
}

// list runs a listing. An empty-list exit that printed emptyText and no
// backroom distro is an empty list; every other failure is an error, so callers never mistake a
// broken wsl.exe for "no distros".
func (c Client) list(ctx context.Context, emptyText string, args ...string) ([]string, error) {
	text, err := c.run(ctx, args...)
	names := ParseNames(text)
	if err == nil {
		return names, nil
	}
	var ee *ExitError
	if errors.As(err, &ee) && isEmptyListExit(ee.Code) && len(names) == 0 &&
		strings.Contains(strings.ToLower(text), emptyText) {
		return names, nil
	}
	return nil, wrap("list", err)
}

// ParseNames picks the backroom distro names out of `wsl --list --quiet`
// output, ignoring everything else (the user's own distros, messages).
func ParseNames(text string) []string {
	names := []string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), "(Default)"))
		if distroPattern.MatchString(line) {
			names = append(names, line)
		}
	}
	sort.Strings(names)
	return names
}

// ExecSpec is one command to run in a distro.
type ExecSpec struct {
	Distro  string
	User    string
	Dir     string
	Command []string
	Env     map[string]string
}

// ExecArgs is the wsl.exe argument list for s. The command is passed with
// --exec, so wsl.exe runs it directly with no shell between: arguments
// arrive in the guest as they are. A directory of "" is the user's home (wsl.exe
// would otherwise take over the Windows working directory).
func ExecArgs(s ExecSpec) []string {
	args := []string{"--distribution", s.Distro}
	if s.User != "" {
		args = append(args, "--user", s.User)
	}
	dir := s.Dir
	if dir == "" {
		dir = "~"
	}
	args = append(args, "--cd", dir, "--exec")
	return append(args, s.Command...)
}

// execEnv is the environment extra for s: the variables themselves and a
// WSLENV that lists them, so wsl.exe hands them to the guest process. They
// never appear on a command line.
func (c Client) execEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env)+1)
	names := make([]string, 0, len(env))
	for k, v := range env {
		out[k] = v
		names = append(names, k)
	}
	sort.Strings(names)
	if c.Getenv != nil {
		if old := c.Getenv("WSLENV"); old != "" {
			names = append(names, old)
		}
	}
	out["WSLENV"] = strings.Join(names, ":")
	return out
}

// Exec runs s in the distro with the given standard streams and returns the
// command's exit code.
func (c Client) Exec(ctx context.Context, s ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(s.Command) == 0 {
		return 0, errors.New("exec: no command")
	}
	return c.Runner.Stream(ctx, ExecArgs(s), c.execEnv(s.Env), stdin, stdout, stderr)
}

// Keep starts a detached process in the distro that does nothing, which keeps
// the distro running: WSL stops a distro as soon as its last process ends,
// and the process of a `wsl.exe --exec` call lives only as long as that call.
// The process stops when the distro is terminated.
func (c Client) Keep(ctx context.Context, name string) error {
	_, err := c.Runner.Spawn(ctx, ExecArgs(ExecSpec{Distro: name, User: "root", Dir: "/", Command: []string{"tail", "-f", "/dev/null"}}))
	return wrap("keep "+name+" running", err)
}

// GuestAddr is the distro's first IPv4 address, "" when it has none.
func (c Client) GuestAddr(ctx context.Context, name string) (string, error) {
	var out strings.Builder
	code, err := c.Exec(ctx, ExecSpec{Distro: name, User: "root", Dir: "/", Command: []string{"hostname", "-I"}}, nil, &out, nil)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("hostname -I exited with code %d", code)
	}
	for _, f := range strings.Fields(out.String()) {
		if ip, ok := ipv4(f); ok {
			return ip, nil
		}
	}
	return "", nil
}

var ipv4Pattern = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$`)

func ipv4(s string) (string, bool) {
	m := ipv4Pattern.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	for _, o := range m[1:] {
		if len(o) > 1 && o[0] == '0' || len(o) == 3 && o > "255" {
			return "", false
		}
	}
	return s, true
}
