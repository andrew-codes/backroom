package backend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/hyperv"
)

func (f *fakeHyperV) SendKeys(_ context.Context, _ string, acts []hyperv.KeyAction) error {
	f.mu.Lock()
	f.keys = append(f.keys, acts...)
	f.mu.Unlock()
	return f.do("keys", "")
}

func (f *fakeHyperV) SendPointer(_ context.Context, _ string, x, y, button int) error {
	f.mu.Lock()
	f.pointer = [3]int{x, y, button}
	f.mu.Unlock()
	return f.do("pointer", "")
}

func TestHyperVInput(t *testing.T) {
	b, fake := newTestHyperV(t, agentDial)
	ctx := context.Background()
	if _, err := b.Create(ctx, hvSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "a"}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("Input on a stopped vm = %v", err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}

	if err := b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "ctrl+alt+delete"}); err != nil {
		t.Fatal(err)
	}
	want := []hyperv.KeyAction{{VK: 0xA2, Down: true}, {VK: 0xA4, Down: true}, {VK: 0x2E, Down: true}, {VK: 0x2E}, {VK: 0xA4}, {VK: 0xA2}}
	if len(fake.keys) != len(want) {
		t.Fatalf("keys = %+v", fake.keys)
	}
	for i := range want {
		if fake.keys[i] != want[i] {
			t.Errorf("key %d = %+v, want %+v", i, fake.keys[i], want[i])
		}
	}
	fake.keys = nil
	if err := b.Input(ctx, "web", InputEvent{Kind: "type", Keys: "A"}); err != nil || len(fake.keys) != 4 {
		t.Fatalf("type: %v %+v", err, fake.keys)
	}
	fake.pointer = [3]int{-1, -1, -1}
	fake.keys = nil
	if err := b.Input(ctx, "web", InputEvent{Kind: "type", Keys: ""}); err != nil || fake.pointer != [3]int{-1, -1, -1} || len(fake.keys) != 0 {
		t.Fatalf("empty type must be a no-op: %v %v %v", err, fake.pointer, fake.keys)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "click", X: 3, Y: 4, Button: "right"}); err != nil || fake.pointer != [3]int{3, 4, 2} {
		t.Fatalf("click: %v %v", err, fake.pointer)
	}
	if err := b.Input(ctx, "web", InputEvent{Kind: "move", X: 7, Y: 8}); err != nil || fake.pointer != [3]int{7, 8, 0} {
		t.Fatalf("move: %v %v", err, fake.pointer)
	}

	for name, ev := range map[string]InputEvent{
		"bad key":     {Kind: "key", Keys: "hyper+a"},
		"bad text":    {Kind: "type", Keys: "caf\u00e9"},
		"bad button":  {Kind: "click", Button: "back"},
		"unknown":     {Kind: "wiggle"},
		"no such key": {Kind: "key", Keys: "ctrl+"},
	} {
		if err := b.Input(ctx, "web", ev); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	fake.setFail("keys", errors.New("no keyboard"))
	if err := b.Input(ctx, "web", InputEvent{Kind: "key", Keys: "a"}); err == nil || !strings.Contains(err.Error(), "no keyboard") {
		t.Errorf("keys failure = %v", err)
	}
	fake.setFail("pointer", errors.New("no mouse"))
	if err := b.Input(ctx, "web", InputEvent{Kind: "move"}); err == nil || !strings.Contains(err.Error(), "no mouse") {
		t.Errorf("pointer failure = %v", err)
	}
	if err := b.Input(ctx, "nope", InputEvent{Kind: "key", Keys: "a"}); err == nil {
		t.Error("unknown vm should fail")
	}
}
