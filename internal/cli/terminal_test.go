package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
)

// reqFake records the request ExecStream receives and reads its stdin.
type reqFake struct {
	*streamFake
	req   backend.ExecRequest
	stdin string
}

func newReqFake(t *testing.T) *reqFake {
	t.Helper()
	r := &reqFake{}
	r.streamFake = &streamFake{fakeBackend: newFake()}
	return r
}

func (r *reqFake) ExecStream(_ context.Context, _ string, req backend.ExecRequest, stdout, _ io.Writer) (int, error) {
	r.req = req
	if req.Stdin != nil && !req.TTY { // a terminal never ends
		b, _ := io.ReadAll(req.Stdin)
		r.stdin = string(b)
	}
	_, _ = stdout.Write([]byte("ok\n"))
	return 0, nil
}

func (r *reqFake) deps(t *testing.T, out, errb io.Writer, in io.Reader) Deps {
	d := r.streamFake.deps(t, out, errb)
	d.Backend = func() (backend.Backend, error) { return r, nil }
	d.In = in
	return d
}

// TestExecForwardsStdinFromAPipeOrFile runs exec with an OS pipe and a file as
// stdin. On Windows os.SameFile reported every pipe as the null device, so
// `echo hi | backroom exec vm -- cat` forwarded nothing.
func TestExecForwardsStdinFromAPipeOrFile(t *testing.T) {
	f := newReqFake(t)
	var out, errb bytes.Buffer
	if code := run([]string{"exec", "demo", "--", "cat"}, f.deps(t, &out, &errb, pipeIn(t, "piped\n"))); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if f.stdin != "piped\n" || f.req.TTY {
		t.Errorf("stdin=%q tty=%v", f.stdin, f.req.TTY)
	}

	file := filepathIn(t, "notes.txt", "from a file\n")
	f = newReqFake(t)
	if code := run([]string{"exec", "demo", "--", "cat"}, f.deps(t, &out, &errb, file)); code != 0 || f.stdin != "from a file\n" {
		t.Fatalf("code %d stdin=%q", code, f.stdin)
	}
}

func TestExecForwardsNothingWithoutStdinOrFromTheNullDevice(t *testing.T) {
	var out, errb bytes.Buffer
	f := newReqFake(t)
	if code := run([]string{"exec", "demo", "--", "true"}, f.deps(t, &out, &errb, nil)); code != 0 || f.req.Stdin != nil {
		t.Errorf("no stdin: code=%d stdin=%v", code, f.req.Stdin)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	f = newReqFake(t)
	if code := run([]string{"exec", "demo", "--", "true"}, f.deps(t, &out, &errb, null)); code != 0 || f.req.Stdin != nil {
		t.Errorf("/dev/null: code=%d stdin=%v", code, f.req.Stdin)
	}
	if !isDevNull(null) {
		t.Error("isDevNull")
	}
	if isDevNull(filepathIn(t, "x", "x")) {
		t.Error("a file is not the null device")
	}
}

func TestExecTTYOverAPipeUsesADefaultSize(t *testing.T) {
	f := newReqFake(t)
	var out, errb bytes.Buffer
	if code := run([]string{"exec", "-t", "demo", "--", "sh"}, f.deps(t, &out, &errb, strings.NewReader("ls\n"))); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !f.req.TTY || f.req.Stdin == nil || f.req.Size != (backend.TermSize{}) || f.req.Resize != nil {
		t.Errorf("req=%+v", f.req)
	}
	if f.req.Command[0] != "sh" {
		t.Errorf("command = %v", f.req.Command)
	}
}

func TestTTYRefusesJSONOutput(t *testing.T) {
	f := newReqFake(t)
	var out, errb bytes.Buffer
	code := run([]string{"-o", "json", "exec", "-t", "demo", "--", "sh"}, f.deps(t, &out, &errb, nil))
	if code == 0 || !strings.Contains(out.String()+errb.String(), "--tty cannot be combined with --output json") {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

// pipeIn returns the read end of an OS pipe that carries content and then
// ends, as a shell pipeline hands a command its stdin.
func pipeIn(t *testing.T, content string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	go func() {
		_, _ = w.Write([]byte(content))
		_ = w.Close()
	}()
	return r
}

func filepathIn(t *testing.T, name, content string) *os.File {
	t.Helper()
	p := t.TempDir() + string(os.PathSeparator) + name
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p) //nolint:gosec // a test file
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}
