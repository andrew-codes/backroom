package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// streamFake is a backend whose ExecStream is a script.
type streamFake struct {
	*fakeBackend
	script func(ctx context.Context, stdout, stderr io.Writer) (int, error)
}

func (f *streamFake) ExecStream(ctx context.Context, _ string, _ backend.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return f.script(ctx, stdout, stderr)
}

// lockedBuf is a buffer the test can read while the CLI writes to it.
type lockedBuf struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	wrote  chan struct{}
	signal sync.Once
}

func newLockedBuf() *lockedBuf { return &lockedBuf{wrote: make(chan struct{})} }

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) > 0 {
		b.signal.Do(func() { close(b.wrote) })
	}
	return b.buf.Write(p)
}

func (b *lockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (f *streamFake) deps(t *testing.T, out, errb io.Writer) Deps {
	t.Helper()
	store := image.Store{Root: t.TempDir()}
	return Deps{
		Backend: func() (backend.Backend, error) { return f, nil },
		Images:  func() (image.Store, error) { return store, nil },
		Out:     out,
		Err:     errb,
	}
}

func TestExecShowsOutputWhileTheCommandIsStillRunning(t *testing.T) {
	out, errb := newLockedBuf(), newLockedBuf()
	release := make(chan struct{})
	f := &streamFake{fakeBackend: newFake(), script: func(_ context.Context, stdout, stderr io.Writer) (int, error) {
		_, _ = stdout.Write([]byte("first\n"))
		_, _ = stderr.Write([]byte("warn\n"))
		<-release
		_, _ = stdout.Write([]byte("second\n"))
		return 4, nil
	}}
	codeCh := make(chan int, 1)
	go func() { codeCh <- run([]string{"exec", "demo", "--", "x"}, f.deps(t, out, errb)) }()

	select {
	case <-out.wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("no output while the command was running")
	}
	<-errb.wrote
	if out.String() != "first\n" || errb.String() != "warn\n" {
		t.Errorf("live: stdout=%q stderr=%q", out.String(), errb.String())
	}
	close(release)
	if code := <-codeCh; code != 4 {
		t.Errorf("code = %d", code)
	}
	if out.String() != "first\nsecond\n" || errb.String() != "warn\n" {
		t.Errorf("final: stdout=%q stderr=%q", out.String(), errb.String())
	}
}

func TestExecReportsDriverErrors(t *testing.T) {
	f := &streamFake{fakeBackend: newFake(), script: func(context.Context, io.Writer, io.Writer) (int, error) {
		return 0, backend.ErrNotFound
	}}
	var out, errb bytes.Buffer
	if code := run([]string{"-o", "json", "exec", "demo", "--", "x"}, f.deps(t, &out, &errb)); code != ExitError || out.Len() != 0 {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "not_found") {
		t.Errorf("err = %q", errb.String())
	}
}

func TestExecJSONCollectsBothStreams(t *testing.T) {
	f := &streamFake{fakeBackend: newFake(), script: func(_ context.Context, stdout, stderr io.Writer) (int, error) {
		_, _ = stdout.Write([]byte("o"))
		_, _ = stderr.Write([]byte("e"))
		return 2, nil
	}}
	var out, errb bytes.Buffer
	code := run([]string{"-o", "json", "exec", "demo", "--", "x"}, f.deps(t, &out, &errb))
	var doc struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || code != 2 || doc.ExitCode != 2 || doc.Stdout != "o" || doc.Stderr != "e" || errb.Len() != 0 {
		t.Fatalf("code=%d doc=%+v out=%q err=%q (%v)", code, doc, out.String(), errb.String(), err)
	}
}

func TestExecGuestAbandonsADriverThatIgnoresTheInterrupt(t *testing.T) {
	old := interruptGrace
	interruptGrace = 50 * time.Millisecond
	t.Cleanup(func() { interruptGrace = old })

	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	f := &streamFake{fakeBackend: newFake(), script: func(context.Context, io.Writer, io.Writer) (int, error) {
		<-block // ignores ctx
		return 0, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errb bytes.Buffer
	code, err := execGuest(ctx, f.deps(t, &out, &errb), &options{output: formatText}, f, "demo", backend.ExecRequest{}, nil)
	if code != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("code=%d err=%v", code, err)
	}
}
