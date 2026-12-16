package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/agent"
)

// Intent: backroom cp copies files both ways on a running Hyper-V guest
// through the agent, with the bytes unchanged.
func TestHyperVCopyRoundTripsBytesBothWays(t *testing.T) {
	ctx := context.Background()
	b, _ := startedHyperV(t, "web")
	// 200 KB spans many put chunks; the odd tail catches a short last chunk.
	want := bytes.Repeat([]byte("0123456789abcdef"), 12800)
	want = append(want, "tail"...)
	host := filepath.Join(t.TempDir(), "in.bin")
	if err := os.WriteFile(host, want, 0o600); err != nil {
		t.Fatal(err)
	}
	guest := filepath.Join(t.TempDir(), "guest.bin")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: host, GuestPath: guest, ToGuest: true}); err != nil {
		t.Fatalf("copy to guest: %v", err)
	}
	back := filepath.Join(t.TempDir(), "out.bin")
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: back, GuestPath: guest}); err != nil {
		t.Fatalf("copy from guest: %v", err)
	}
	got, err := os.ReadFile(back)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("round trip changed the bytes: got %d, want %d", len(got), len(want))
	}
}

// Intent: copy needs a running guest, as exec does.
func TestHyperVCopyNeedsARunningGuest(t *testing.T) {
	ctx := context.Background()
	b, fake := newTestHyperV(t, agentDial)
	req := CopyRequest{HostPath: "a", GuestPath: "b", ToGuest: true}
	if err := b.Copy(ctx, "nope", req); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown vm err = %v", err)
	}
	hvCreate(t, b, hvSpec(t, "web"))
	if err := b.Copy(ctx, "web", req); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("created vm err = %v", err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Pause(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := b.Copy(ctx, "web", req); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("paused vm err = %v", err)
	}
	_ = fake
}

// Intent (decisions 0046, 0047 and 0049): COM1 loses host to guest lines over
// about 4 KB on Windows, and a Linux guest on windows-dev never answered a
// 256 KB put line, so no Hyper-V guest gets a long put line.
func TestHyperVCopyKeepsLinesUnderTheCOMLimit(t *testing.T) {
	t.Setenv(EnvBootTimeout, "10s")
	data := []byte(strings.Repeat("0123456789abcdef", 4096))
	host := filepath.Join(t.TempDir(), "blob.bin")
	if err := os.WriteFile(host, data, 0o600); err != nil {
		t.Fatal(err)
	}
	longest := func(manifest string) (puts, line int) {
		g := &hvGuest{}
		b, _ := newTestHyperV(t, g.dial)
		spec := hvSpec(t, "vm")
		spec.ImagePath = vhdxImage(t, manifest)
		hvCreate(t, b, spec)
		if err := b.Start(context.Background(), "vm"); err != nil {
			t.Fatal(err)
		}
		if err := b.Copy(context.Background(), "vm", CopyRequest{HostPath: host, GuestPath: "/blob.bin", ToGuest: true}); err != nil {
			t.Fatal(err)
		}
		reqs := g.requests(agent.OpPut)
		for _, r := range reqs {
			enc, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			line = max(line, len(enc)+2)
		}
		return len(reqs), line
	}
	for name, manifest := range map[string]string{
		"windows": `{"schema":1,"arch":"amd64","os":"windows","disk":"base.vhdx","disk_format":"vhdx"}`,
		"linux":   vhdxManifest,
	} {
		if n, line := longest(manifest); n < 20 || line >= 4096 {
			t.Errorf("%s guest: %d put requests, longest line %d; want 20 or more under 4096", name, n, line)
		}
	}
}
