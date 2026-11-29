package wsl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

// fakeRunner scripts wsl.exe: Output answers from replies by the first
// argument, Stream and Spawn record their arguments.
type fakeRunner struct {
	replies map[string]reply
	calls   [][]string
	env     map[string]string
	stdin   string
	code    int
	spawned []string
	err     error
}

type reply struct {
	out []byte
	err error
}

func (f *fakeRunner) Output(_ context.Context, args []string) ([]byte, error) {
	f.calls = append(f.calls, args)
	r := f.replies[args[0]]
	return r.out, r.err
}

func (f *fakeRunner) Stream(_ context.Context, args []string, env map[string]string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	f.calls = append(f.calls, args)
	f.env = env
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		f.stdin = string(b)
	}
	if stdout != nil {
		_, _ = stdout.Write([]byte("172.28.0.5 fe80::1\n"))
	}
	return f.code, f.err
}

func (f *fakeRunner) Spawn(_ context.Context, args []string) (int, error) {
	f.spawned = args
	return 42, f.err
}

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

func TestDecode(t *testing.T) {
	cases := map[string][]byte{
		"plain":   []byte("backroom-a\n"),
		"utf16":   utf16le("backroom-a\r\n"),
		"bom":     append([]byte{0xff, 0xfe}, utf16le("backroom-a\r\n")...),
		"nuls":    []byte("backroom-a\n\x00"),
		"unicode": utf16le("backroom-a\n"),
	}
	for name, in := range cases {
		if got := strings.TrimSpace(Decode(in)); got != "backroom-a" {
			t.Errorf("%s: Decode = %q", name, got)
		}
	}
	if got := Decode(nil); got != "" {
		t.Errorf("Decode(nil) = %q", got)
	}
}

func TestNaming(t *testing.T) {
	if DistroName("web") != "backroom-web" {
		t.Error("DistroName")
	}
	if n, ok := VMName("backroom-web-1"); !ok || n != "web-1" {
		t.Errorf("VMName = %q %v", n, ok)
	}
	for _, bad := range []string{"Ubuntu", "backroom-", "backroom-A", "backroom--", "x-backroom-a"} {
		if _, ok := VMName(bad); ok {
			t.Errorf("VMName(%q) accepted", bad)
		}
	}
}

func TestParseNames(t *testing.T) {
	got := ParseNames("Ubuntu\r\nbackroom-b (Default)\r\n  backroom-a  \r\nThere are no running distributions.\r\nbackroom-\r\n")
	if want := []string{"backroom-a", "backroom-b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ParseNames = %v, want %v", got, want)
	}
	if got := ParseNames(""); got == nil || len(got) != 0 {
		t.Errorf("ParseNames(\"\") = %#v, want empty non-nil", got)
	}
}

func TestExecArgs(t *testing.T) {
	got := ExecArgs(ExecSpec{Distro: "backroom-a", User: "bob", Dir: "/srv", Command: []string{"ls", "-l", "a b"}})
	want := []string{"--distribution", "backroom-a", "--user", "bob", "--cd", "/srv", "--exec", "ls", "-l", "a b"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ExecArgs = %q", got)
	}
	got = ExecArgs(ExecSpec{Distro: "backroom-a", Command: []string{"id"}})
	want = []string{"--distribution", "backroom-a", "--cd", "~", "--exec", "id"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ExecArgs default = %q", got)
	}
}

func TestExecPassesEnvThroughWSLENV(t *testing.T) {
	f := &fakeRunner{}
	c := Client{Runner: f, Getenv: func(k string) string {
		if k == "WSLENV" {
			return "KEEP/p"
		}
		return ""
	}}
	var out bytes.Buffer
	code, err := c.Exec(context.Background(), ExecSpec{Distro: "d", Command: []string{"env"}, Env: map[string]string{"B": "2", "A": "1"}}, strings.NewReader("in"), &out, nil)
	if err != nil || code != 0 {
		t.Fatalf("Exec = %d, %v", code, err)
	}
	if f.env["A"] != "1" || f.env["B"] != "2" || f.env["WSLENV"] != "A:B:KEEP/p" {
		t.Errorf("env = %v", f.env)
	}
	if f.stdin != "in" {
		t.Errorf("stdin = %q", f.stdin)
	}
	for _, a := range f.calls[0] {
		if a == "1" || a == "2" {
			t.Errorf("a value reached the command line: %q", f.calls[0])
		}
	}
	// No env, no WSLENV.
	if _, err := c.Exec(context.Background(), ExecSpec{Distro: "d", Command: []string{"id"}}, nil, nil, nil); err != nil || f.env != nil {
		t.Errorf("env = %v, %v", f.env, err)
	}
	if _, err := c.Exec(context.Background(), ExecSpec{Distro: "d"}, nil, nil, nil); err == nil {
		t.Error("Exec with no command succeeded")
	}
	// Without Getenv only the listed names are set.
	if got := (Client{}).execEnv(map[string]string{"X": "1"}); got["WSLENV"] != "X" {
		t.Errorf("WSLENV = %q", got["WSLENV"])
	}
}

func TestLifecycleArgs(t *testing.T) {
	f := &fakeRunner{replies: map[string]reply{}}
	c := Client{Runner: f}
	ctx := context.Background()
	for _, err := range []error{
		c.Import(ctx, "backroom-a", `C:\d`, `C:\r.tar`), c.Export(ctx, "backroom-a", `C:\e.tar`),
		c.Unregister(ctx, "backroom-a"), c.Terminate(ctx, "backroom-a"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := [][]string{
		{"--import", "backroom-a", `C:\d`, `C:\r.tar`, "--version", "2"},
		{"--export", "backroom-a", `C:\e.tar`},
		{"--unregister", "backroom-a"},
		{"--terminate", "backroom-a"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls = %q", f.calls)
	}
}

func TestFailureCarriesDecodedOutput(t *testing.T) {
	f := &fakeRunner{replies: map[string]reply{"--import": {out: utf16le("Wsl/Service/RegisterDistro/ERROR\r\n"), err: &ExitError{Code: 1}}}}
	err := Client{Runner: f}.Import(context.Background(), "backroom-a", "d", "r")
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 1 {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "import backroom-a") || !strings.Contains(err.Error(), "RegisterDistro/ERROR") {
		t.Errorf("err = %v", err)
	}
	if (&ExitError{Code: 3}).Error() != "wsl.exe exited with code 3" {
		t.Error("ExitError without output")
	}
	other := errors.New("boom")
	f.replies["--terminate"] = reply{err: other}
	if err := (Client{Runner: f}).Terminate(context.Background(), "x"); !errors.Is(err, other) {
		t.Errorf("err = %v", err)
	}
}

func TestListing(t *testing.T) {
	f := &fakeRunner{replies: map[string]reply{"--list": {out: utf16le("Ubuntu\r\nbackroom-b\r\nbackroom-a\r\n")}}}
	c := Client{Runner: f}
	names, err := c.Names(context.Background())
	if err != nil || !reflect.DeepEqual(names, []string{"backroom-a", "backroom-b"}) {
		t.Fatalf("Names = %v, %v", names, err)
	}
	if !reflect.DeepEqual(f.calls[0], []string{"--list", "--quiet"}) {
		t.Errorf("args = %q", f.calls[0])
	}
	// wsl.exe exits non-zero with a sentence when nothing runs.
	f.replies["--list"] = reply{out: utf16le("There are no running distributions.\r\n"), err: &ExitError{Code: 1}}
	names, err = c.Running(context.Background())
	if err != nil || len(names) != 0 {
		t.Errorf("Running = %v, %v", names, err)
	}
	if !reflect.DeepEqual(f.calls[1], []string{"--list", "--running", "--quiet"}) {
		t.Errorf("args = %q", f.calls[1])
	}
	// The other known empty-list codes.
	for _, code := range []int{-1, 4294967295} {
		f.replies["--list"] = reply{out: utf16le("Windows Subsystem for Linux has no installed distributions.\r\n"), err: &ExitError{Code: code}}
		if names, err := c.Names(context.Background()); err != nil || len(names) != 0 {
			t.Errorf("Names with exit %d = %v, %v", code, names, err)
		}
	}
	// The empty-list code without the sentence is a failure.
	for _, code := range []int{1, 4294967295} {
		f.replies["--list"] = reply{out: utf16le("Wsl/Service/E_FAIL\r\n"), err: &ExitError{Code: code}}
		if _, err := c.Names(context.Background()); err == nil {
			t.Errorf("Names read exit %d without the sentence as empty", code)
		}
		f.replies["--list"] = reply{err: &ExitError{Code: code}}
		if _, err := c.Running(context.Background()); err == nil {
			t.Errorf("Running read exit %d without output as empty", code)
		}
	}
	// Each listing accepts only its own sentence.
	f.replies["--list"] = reply{out: utf16le("There are no running distributions.\r\n"), err: &ExitError{Code: 1}}
	if _, err := c.Names(context.Background()); err == nil {
		t.Error("Names accepted the running sentence")
	}
	// A listing that fails but printed distros is not trusted.
	f.replies["--list"] = reply{out: []byte("backroom-a\n"), err: &ExitError{Code: 1}}
	if _, err := c.Names(context.Background()); err == nil {
		t.Error("Names trusted a failing listing")
	}
	// Any other failing exit is an error, not an empty list.
	f.replies["--list"] = reply{out: utf16le("Wsl/Service/E_FAIL\r\n"), err: &ExitError{Code: 5}}
	if _, err := c.Names(context.Background()); err == nil {
		t.Error("Names turned a failing wsl.exe into an empty list")
	}
	if _, err := c.Running(context.Background()); err == nil {
		t.Error("Running turned a failing wsl.exe into an empty list")
	}
	// wsl.exe that cannot run is an error.
	f.replies["--list"] = reply{err: errors.New("no wsl.exe")}
	if _, err := c.Names(context.Background()); err == nil {
		t.Error("Names hid a wsl.exe that cannot run")
	}
}

func TestKeepAndGuestAddr(t *testing.T) {
	f := &fakeRunner{}
	c := Client{Runner: f}
	if err := c.Keep(context.Background(), "backroom-a"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.spawned, " "); got != "--distribution backroom-a --user root --cd / --exec tail -f /dev/null" {
		t.Errorf("Keep args = %q", got)
	}
	f.err = errors.New("no console")
	if err := c.Keep(context.Background(), "backroom-a"); err == nil || !strings.Contains(err.Error(), "keep backroom-a running") {
		t.Errorf("Keep err = %v", err)
	}
	f.err = nil
	addr, err := c.GuestAddr(context.Background(), "backroom-a")
	if err != nil || addr != "172.28.0.5" {
		t.Errorf("GuestAddr = %q, %v", addr, err)
	}
	f.code = 1
	if _, err := c.GuestAddr(context.Background(), "backroom-a"); err == nil {
		t.Error("GuestAddr ignored a failing hostname")
	}
	f.code, f.err = 0, errors.New("x")
	if _, err := c.GuestAddr(context.Background(), "backroom-a"); err == nil {
		t.Error("GuestAddr ignored a run error")
	}
}

func TestIPv4(t *testing.T) {
	for in, want := range map[string]bool{"10.0.0.1": true, "172.28.0.5": true, "256.1.1.1": false, "01.2.3.4": false, "fe80::1": false, "1.2.3": false} {
		if _, ok := ipv4(in); ok != want {
			t.Errorf("ipv4(%q) = %v", in, ok)
		}
	}
}
