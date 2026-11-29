package cli

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/image"
)

// inputFake records the events the input verb sends.
type inputFake struct {
	*fakeBackend
	got []backend.InputEvent
	err error
}

func (f *inputFake) Input(_ context.Context, _ string, ev backend.InputEvent) error {
	f.got = append(f.got, ev)
	return f.err
}

func TestInputVerb(t *testing.T) {
	tests := []struct {
		args []string
		want backend.InputEvent
		out  string
	}{
		{[]string{"input", "key", "demo", "ctrl+alt+delete"}, backend.InputEvent{Kind: "key", Keys: "ctrl+alt+delete"}, "sent key ctrl+alt+delete to demo\n"},
		{[]string{"input", "type", "demo", "ls -l\n"}, backend.InputEvent{Kind: "type", Keys: "ls -l\n"}, "sent 6 characters to demo\n"},
		{[]string{"input", "click", "demo", "10", "20"}, backend.InputEvent{Kind: "click", X: 10, Y: 20, Button: "left"}, "sent click at 10,20 to demo\n"},
		{[]string{"input", "click", "demo", "1", "2", "--button", "right"}, backend.InputEvent{Kind: "click", X: 1, Y: 2, Button: "right"}, "sent click at 1,2 to demo\n"},
		{[]string{"input", "move", "demo", "0", "5"}, backend.InputEvent{Kind: "move", Y: 5}, "sent move to 0,5 to demo\n"},
	}
	for _, tc := range tests {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			f := &inputFake{fakeBackend: newFake()}
			d := f.deps(t, image.Store{Root: t.TempDir()})
			d.Backend = func() (backend.Backend, error) { return f, nil }
			code, out, errText := execWith(t, d, tc.args...)
			if code != ExitOK || out != tc.out || errText != "" {
				t.Fatalf("code=%d out=%q err=%q", code, out, errText)
			}
			if !reflect.DeepEqual(f.got, []backend.InputEvent{tc.want}) {
				t.Fatalf("event = %+v, want %+v", f.got, tc.want)
			}
		})
	}
}

func TestInputVerbJSON(t *testing.T) {
	f := &inputFake{fakeBackend: newFake()}
	d := f.deps(t, image.Store{Root: t.TempDir()})
	d.Backend = func() (backend.Backend, error) { return f, nil }
	code, out, _ := execWith(t, d, "-o", "json", "input", "key", "demo", "enter")
	if code != ExitOK || !strings.Contains(out, `"vm": "demo"`) || !strings.Contains(out, `"kind": "key"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestInputVerbRejectsBadInput(t *testing.T) {
	tests := map[string][]string{
		"unknown key":      {"input", "key", "demo", "hyper+a"},
		"non-US text":      {"input", "type", "demo", "café"},
		"negative x":       {"input", "click", "demo", "-1", "2"},
		"non-numeric y":    {"input", "move", "demo", "1", "two"},
		"unknown button":   {"input", "click", "demo", "1", "2", "--button", "back"},
		"missing argument": {"input", "key", "demo"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			f := &inputFake{fakeBackend: newFake()}
			d := f.deps(t, image.Store{Root: t.TempDir()})
			d.Backend = func() (backend.Backend, error) { return f, nil }
			if code, _, _ := execWith(t, d, args...); code != ExitError {
				t.Fatalf("code = %d, want %d", code, ExitError)
			}
			if len(f.got) != 0 {
				t.Fatalf("backend was called: %+v", f.got)
			}
		})
	}
}

func TestInputVerbBackendError(t *testing.T) {
	f := &inputFake{fakeBackend: newFake(), err: errors.New("boom")}
	d := f.deps(t, image.Store{Root: t.TempDir()})
	d.Backend = func() (backend.Backend, error) { return f, nil }
	code, _, errText := execWith(t, d, "input", "key", "demo", "enter")
	if code != ExitError || !strings.Contains(errText, "boom") {
		t.Fatalf("code=%d err=%q", code, errText)
	}
}
