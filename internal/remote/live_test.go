package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Live tests run the Hosts against a real hypervisor. They skip unless
// BACKROOM_E2E_REMOTE names the kind (proxmox or libvirt) and the usual
// BACKROOM_<KIND>_* settings point at a host you may create guests on. They
// need `qemu-img`, and boot a 512-byte boot sector that echoes the guest's first
// serial port, so no guest OS, image or agent is involved: what they prove is the
// control plane and the serial relay that carries the agent protocol.
//
//	BACKROOM_E2E_REMOTE=libvirt BACKROOM_LIBVIRT_URI=qemu:///session \
//	  BACKROOM_LIBVIRT_NETWORK=user BACKROOM_LIBVIRT_DOMAIN_TYPE=qemu \
//	  go test -run TestLive -v ./internal/remote/

// echoSector is a boot sector that polls COM1 and writes every byte it reads
// back to COM1 (16-bit real mode, no BIOS calls).
func echoSector() []byte {
	code := []byte{
		0xfa,             // cli
		0xba, 0xfd, 0x03, // loop: mov dx, 0x3fd
		0xec,       // in al, dx
		0xa8, 0x01, // test al, 1
		0x74, 0xf8, // jz loop
		0xba, 0xf8, 0x03, // mov dx, 0x3f8
		0xec,       // in al, dx
		0x88, 0xc3, // mov bl, al
		0xba, 0xfd, 0x03, // wait: mov dx, 0x3fd
		0xec,       // in al, dx
		0xa8, 0x20, // test al, 0x20
		0x74, 0xf8, // jz wait
		0xba, 0xf8, 0x03, // mov dx, 0x3f8
		0x88, 0xd8, // mov al, bl
		0xee,       // out dx, al
		0xeb, 0xe2, // jmp loop
	}
	// SeaBIOS refuses a disk shorter than a track, so pad to 1 MiB.
	sector := make([]byte, 1<<20)
	copy(sector, code)
	sector[510], sector[511] = 0x55, 0xaa
	return sector
}

func liveHost(t *testing.T) Host {
	t.Helper()
	kind := os.Getenv("BACKROOM_E2E_REMOTE")
	if kind == "" {
		t.Skip("set BACKROOM_E2E_REMOTE=proxmox|libvirt to run against a real hypervisor")
	}
	src := SystemSource()
	p, err := LoadProfile(src, kind)
	if err != nil {
		t.Fatal(err)
	}
	h, err := Open(p, src)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestLiveHost(t *testing.T) {
	h := liveHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := h.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}

	dir := t.TempDir()
	disk := filepath.Join(dir, "echo.qcow2")
	raw := filepath.Join(dir, "echo.raw")
	if err := os.WriteFile(raw, echoSector(), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("qemu-img", "convert", "-f", "raw", "-O", "qcow2", raw, disk).CombinedOutput(); err != nil { //nolint:gosec // fixed tool
		t.Fatalf("qemu-img: %v\n%s", err, out)
	}
	data, err := os.ReadFile(disk) //nolint:gosec // test-owned file
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	name := fmt.Sprintf("bk-live-%d", time.Now().Unix()%100000)
	labels := NewLabels("live-test", time.Now(), time.Hour)
	spec := CreateSpec{Name: name, CPUs: 1, MemoryMiB: 256, DiskBytes: 1 << 30, Disk: disk, DiskFormat: "qcow2", DiskSHA256: hex.EncodeToString(sum[:]), Network: false, Labels: labels}
	clone := name + "-c"
	// Whatever happens, remove the guests by id and say so when one stays: a
	// delete by name refuses a name two guests share, and a swallowed error
	// leaves the cluster with guests nobody knows about.
	t.Cleanup(func() { cleanupLive(context.WithoutCancel(ctx), t, h, name, clone) })
	if err := h.Create(ctx, spec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.Create(ctx, spec); !errors.Is(err, ErrExists) {
		t.Errorf("second Create = %v, want ErrExists", err)
	}
	g, err := h.Get(ctx, name)
	if err != nil || g.State != StateStopped || g.Labels.Owner != "live-test" || g.Labels.Expires.IsZero() {
		t.Fatalf("Get = %+v, %v", g, err)
	}
	if all, err := h.List(ctx); err != nil || !hasGuest(all, name) {
		t.Errorf("List = %+v, %v", all, err)
	}

	if err := h.Snapshot(ctx, name, "s1"); err != nil {
		t.Errorf("Snapshot: %v", err)
	}
	if err := h.Snapshot(ctx, name, "s1"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate Snapshot = %v", err)
	}
	if snaps, err := h.Snapshots(ctx, name); err != nil || len(snaps) != 1 || snaps[0].Created.IsZero() {
		t.Errorf("Snapshots = %+v, %v", snaps, err)
	}
	if err := h.Restore(ctx, name, "s1"); err != nil {
		t.Errorf("Restore: %v", err)
	}
	if err := h.Restore(ctx, name, "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("Restore of a missing snapshot = %v", err)
	}
	if err := h.DeleteSnapshot(ctx, name, "s1"); err != nil {
		t.Errorf("DeleteSnapshot: %v", err)
	}
	if err := h.Clone(ctx, name, clone, labels); err != nil {
		t.Errorf("Clone: %v", err)
	} else if c, err := h.Get(ctx, clone); err != nil || c.Name != clone || c.ID == g.ID {
		t.Errorf("the clone is %+v, %v; want a guest named %q other than %s", c, err, clone, g.ID)
	}

	if err := h.Start(ctx, name); err != nil {
		t.Fatalf("Start: %v", err)
	}
	echoOverSerial(ctx, t, h, name)
	if shot, err := h.Screenshot(ctx, name); err != nil {
		t.Errorf("Screenshot: %v", err)
	} else if !bytes.HasPrefix(shot, []byte("\x89PNG")) {
		t.Errorf("Screenshot is not a PNG: %d bytes", len(shot))
	}
	if h.Kind() == KindProxmox {
		// The boot sector never reads the keyboard, so this proves only that the
		// events were accepted over the VNC websocket, which is the point.
		for _, ev := range []InputEvent{{Kind: "key", Keys: "shift"}, {Kind: "type", Keys: "ok"}, {Kind: "move", X: 10, Y: 10}, {Kind: "click", X: 10, Y: 10}} {
			if err := h.Input(ctx, name, ev); err != nil {
				t.Errorf("Input %+v: %v", ev, err)
			}
		}
	}
	if err := h.Shutdown(ctx, name, 5*time.Second); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	if g, err := h.Get(ctx, name); err != nil || g.State != StateStopped {
		t.Errorf("after Shutdown: %+v, %v", g, err)
	}
}

// cleanupLive deletes every guest named in names, by id, so two guests that
// share a name are both removed, and fails the test for each that cannot be
// removed or is still listed afterwards.
func cleanupLive(ctx context.Context, t *testing.T, h Host, names ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	remove := func() []Guest {
		all, err := h.List(ctx)
		if err != nil {
			t.Errorf("cleanup: List: %v", err)
			return nil
		}
		var left []Guest
		for _, g := range all {
			for _, n := range names {
				if g.Name != n {
					continue
				}
				if err := h.DeleteGuest(ctx, g); err != nil && !errors.Is(err, ErrNotFound) {
					t.Errorf("cleanup: delete %s (id %s): %v", g.Name, g.ID, err)
					left = append(left, g)
				}
			}
		}
		return left
	}
	remove()
	// The listing can trail the hypervisor by a few seconds; wait for it.
	deadline := time.Now().Add(time.Minute)
	for {
		all, err := h.List(ctx)
		if err != nil {
			t.Errorf("cleanup: List: %v", err)
			return
		}
		var still []string
		for _, g := range all {
			for _, n := range names {
				if g.Name == n {
					still = append(still, g.Name+" (id "+g.ID+")")
				}
			}
		}
		if len(still) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("cleanup: guests still on the host: %s", strings.Join(still, ", "))
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func hasGuest(gs []Guest, name string) bool {
	for _, g := range gs {
		if g.Name == name {
			return true
		}
	}
	return false
}

// echoOverSerial proves the relay: the boot sector echoes whatever the
// connection writes, so the same bytes must come back, twice on fresh
// connections (the agent protocol opens one connection per request).
func echoOverSerial(ctx context.Context, t *testing.T, h Host, name string) {
	t.Helper()
	for round := range 2 {
		var got []byte
		var seen []string // what each attempt read instead of the echo
		deadline := time.Now().Add(2 * time.Minute)
		for time.Now().Before(deadline) && len(got) == 0 {
			conn, err := h.DialAgent(ctx, name)
			if err != nil {
				seen = append(seen, "dial: "+err.Error())
				time.Sleep(2 * time.Second)
				continue
			}
			want := []byte(fmt.Sprintf("backroom-echo-%d\n", round))
			if _, err := conn.Write(want); err != nil {
				seen = append(seen, "write: "+err.Error())
				_ = conn.Close()
				continue
			}
			buf := make([]byte, len(want))
			var n int
			done := make(chan struct{})
			go func() { n, _ = io.ReadFull(conn, buf); close(done) }()
			select {
			case <-done:
				if bytes.Equal(buf, want) {
					got = buf
				} else {
					seen = append(seen, fmt.Sprintf("read %q", buf[:n]))
				}
			case <-time.After(10 * time.Second):
				seen = append(seen, "read: nothing within 10s")
			}
			_ = conn.Close()
		}
		if len(got) == 0 {
			if len(seen) > 8 {
				seen = seen[len(seen)-8:]
			}
			t.Fatalf("round %d: the serial relay never echoed (the guest may still be booting, or the relay is wrong); last attempts: %s\n"+
				"rerun with %s=1 for the relay's handshake and first bytes", round, strings.Join(seen, "; "), DebugEnv)
		}
	}
}
