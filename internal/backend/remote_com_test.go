package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/comtest"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/remote"
)

// comGuest is a guest whose real agent sits behind a serial port. With lossy
// set the port is a Windows COM1, which drops what the agent is behind on (see
// comtest.Port).
type comGuest struct {
	*fakeRemoteHost
	lossy bool

	mu    sync.Mutex
	dials int
	puts  int
}

func (g *comGuest) DialAgent(context.Context, string) (io.ReadWriteCloser, error) {
	g.mu.Lock()
	g.dials++
	g.mu.Unlock()
	host, port := g.serial()
	wire, guest := net.Pipe()
	go func() {
		_ = agent.Serve(context.Background(), guest)
		_ = guest.Close()
	}()
	go func() {
		_, _ = io.Copy(port, wire)
		_ = host.Close()
	}()
	go func() {
		defer func() { _ = wire.Close() }()
		sc := bufio.NewScanner(port)
		sc.Buffer(nil, 1<<24)
		for sc.Scan() {
			line := sc.Bytes()
			var req agent.Request
			_ = json.Unmarshal(line, &req)
			if req.Op == agent.OpPut {
				g.mu.Lock()
				g.puts++
				g.mu.Unlock()
			}
			// A copy mount creates its parent with PowerShell, which the machine
			// running this test may lack. The parent is there already.
			if req.Op == agent.OpExec && req.Command[0] == "powershell.exe" {
				ok, _ := json.Marshal(agent.Response{ID: req.ID})
				_, _ = port.Write(append(ok, '\n'))
				continue
			}
			if _, err := wire.Write(append(append([]byte(nil), line...), '\n')); err != nil {
				return
			}
		}
	}()
	return host, nil
}

// serial returns the host's and the guest's end of a new line.
func (g *comGuest) serial() (host io.ReadWriteCloser, guest io.ReadWriter) {
	if g.lossy {
		port := comtest.New()
		return port, port.Open()
	}
	return net.Pipe()
}

func (g *comGuest) counts() (dials, puts int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dials, g.puts
}

func newCOMGuest(t *testing.T, kind string, lossy bool) (*remoteBackend, *comGuest) {
	t.Helper()
	t.Setenv(EnvBootTimeout, "20s")
	fake := newFakeRemoteHost()
	fake.kind = kind
	g := &comGuest{fakeRemoteHost: fake, lossy: lossy}
	return newTestRemoteBackend(t.TempDir(), g, "ann", time.Hour), g
}

// blob writes n bytes no compression or repetition can hide a loss in.
func blob(t *testing.T, path string, n int) []byte {
	t.Helper()
	data := make([]byte, n)
	r := rand.NewChaCha8([32]byte{11})
	_, _ = r.Read(data)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

func wantFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the guest has %d bytes that differ from the %d sent", len(got), len(want))
	}
}

// Intent: `backroom cp` into a Windows guest on Proxmox or libvirt delivers a
// file of any size intact, whichever machine created the guest (decision 0033
// lets any machine of the same owner copy into it). A copy opens one console: a
// Proxmox console is a task in the cluster's log, and each `virsh console` is a
// process.
func TestRemoteCopyIntoWindowsGuestSurvivesCOM1(t *testing.T) {
	for _, kind := range []string{remote.KindProxmox, remote.KindLibvirt} {
		for name, prepare := range map[string]func(*testing.T, *remoteBackend) string{
			"created here": func(*testing.T, *remoteBackend) string { return "win" },
			"created on another machine": func(t *testing.T, b *remoteBackend) string {
				if err := os.RemoveAll(b.dir("win")); err != nil {
					t.Fatal(err)
				}
				return "win"
			},
			"branched from a guest of another machine": func(t *testing.T, b *remoteBackend) string {
				if err := os.RemoveAll(b.dir("win")); err != nil {
					t.Fatal(err)
				}
				if _, err := b.Clone(context.Background(), "win", "win2"); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(b.dir("win2")); err != nil {
					t.Fatal(err)
				}
				return "win2"
			},
		} {
			t.Run(kind+" "+name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				b, g := newCOMGuest(t, kind, true)
				spec := rSpec(t, "win")
				spec.ImagePath = qcowImage(t, winManifest)
				if _, err := b.Create(ctx, spec); err != nil {
					t.Fatal(err)
				}
				id := prepare(t, b)
				if err := b.Start(ctx, id); err != nil {
					t.Fatal(err)
				}
				src, dst := filepath.Join(t.TempDir(), "in.bin"), filepath.Join(t.TempDir(), "guest.bin")
				want := blob(t, src, 200_000)
				before, _ := g.counts()
				if err := b.Copy(ctx, id, CopyRequest{HostPath: src, GuestPath: dst, ToGuest: true}); err != nil {
					t.Fatalf("Copy: %v", err)
				}
				wantFile(t, dst, want)
				if after, _ := g.counts(); after-before != 1 {
					t.Errorf("one copy opened %d consoles, want 1", after-before)
				}
			})
		}
	}
}

// Intent: a copy into a remote Windows guest leaves there exactly the bytes that
// were sent, or refuses the path before it sends anything.
func TestRemoteCopyIntoWindowsGuestKeepsEveryByte(t *testing.T) {
	b, _ := newCOMGuest(t, remote.KindLibvirt, true)
	spec := rSpec(t, "win")
	spec.ImagePath = qcowImage(t, winManifest)
	if _, err := b.Create(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(context.Background(), "win"); err != nil {
		t.Fatal(err)
	}
	checkCopiesKeepEveryByte(t, b, "win")
}

// checkCopiesKeepEveryByte copies files of varied size, name and content into a
// running guest on COM1. Sizes gather around the ends of the pieces a copy is
// cut into, and names around the longest path COM1 can carry with a piece.
func checkCopiesKeepEveryByte(t *testing.T, b Backend, id string) {
	t.Helper()
	const cases = 300
	src := rand.NewChaCha8([32]byte{11})
	r := rand.New(src)
	host, guest := t.TempDir(), t.TempDir()
	refused := 0
	for i := range cases {
		size := r.IntN(20_000)
		if i%2 == 0 {
			size = max(0, 512*r.IntN(24)+r.IntN(5)-2)
		}
		data := make([]byte, size)
		if i%3 == 0 {
			_, _ = src.Read(data) // and else zeros, which a sparse tar could drop
		}
		dir := guest
		// JSON spends 1, 2 and 6 bytes on these, so equal paths differ on the wire.
		letter := []string{"a", "é", "&"}[r.IntN(3)]
		for range r.IntN(5) {
			dir = filepath.Join(dir, strings.Repeat(letter, 1+r.IntN(80)))
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		in := filepath.Join(host, "in "+strings.Repeat("n", r.IntN(200)))
		if err := os.WriteFile(in, data, 0o600); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "out.bin")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := b.Copy(ctx, id, CopyRequest{HostPath: in, GuestPath: out, ToGuest: true})
		cancel()
		if err != nil {
			if _, serr := os.Stat(out); !strings.Contains(err.Error(), "3800") || !os.IsNotExist(serr) {
				t.Fatalf("case %d: %d bytes to a path of %d: %v", i, size, len(out), err)
			}
			refused++
			continue
		}
		got, err := os.ReadFile(out)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("case %d: %d bytes to a path of %d arrived as %d bytes (%v)", i, size, len(out), len(got), err)
		}
		if err := os.Remove(out); err != nil {
			t.Fatal(err)
		}
	}
	if refused == 0 || refused > cases/2 {
		t.Errorf("%d of %d paths were refused; the cases no longer reach both sides of the limit", refused, cases)
	}
}

// losingGuest never gets the third piece of a copy, and says that it does not
// hold it when a ping asks (decision 0060). It is scripted because the real
// agent sweeps its staging files on a clock that a synctest bubble cannot hold.
type losingGuest struct{ *fakeRemoteHost }

func (losingGuest) DialAgent(context.Context, string) (io.ReadWriteCloser, error) {
	host, guest := net.Pipe()
	go func() {
		defer func() { _ = guest.Close() }()
		sc := bufio.NewScanner(guest)
		for puts := 0; sc.Scan(); {
			var req agent.Request
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			if req.Op == agent.OpPut {
				if puts++; puts == 3 {
					continue
				}
			}
			data, _ := json.Marshal(agent.Response{ID: req.ID, Unknown: req.Of})
			if _, err := guest.Write(append(data, '\n')); err != nil {
				return
			}
		}
	}()
	return host, nil
}

// Intent: `cp` ends as `exec` does when the guest lost the request (decision
// 0060, docs/cli/index.md), also over the one console that a copy into a
// Windows guest holds.
func TestRemoteCopyIntoWindowsGuestEndsWhenAPieceIsLost(t *testing.T) {
	b := newTestRemoteBackend(t.TempDir(), losingGuest{newFakeRemoteHost()}, "ann", time.Hour)
	spec := rSpec(t, "win")
	spec.ImagePath = qcowImage(t, winManifest)
	if _, err := b.Create(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(t.Context(), "win"); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "in.bin")
	blob(t, src, 20_000)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := b.Copy(t.Context(), "win", CopyRequest{HostPath: src, GuestPath: "C:/in.bin", ToGuest: true})
		if !errors.Is(err, agent.ErrAnswerLost) {
			t.Fatalf("err = %v, want ErrAnswerLost", err)
		}
		if took := time.Since(start); took > 30*time.Second {
			t.Errorf("took %s, want at most the 30s the docs name", took)
		}
	})
}

// Intent: a copy mount of a Windows guest on COM1 arrives intact at the first
// start, as `backroom cp` does.
func TestRemoteCopyMountIntoWindowsGuestSurvivesCOM1(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, _ := newCOMGuest(t, remote.KindLibvirt, true)
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "work")
	want := blob(t, filepath.Join(src, "in.bin"), 64_000)
	spec := rSpec(t, "win")
	spec.ImagePath = qcowImage(t, winManifest)
	spec.Config.Mounts = []config.Mount{{Source: src, Target: dst, Mode: config.MountCopy}}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "win"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	wantFile(t, filepath.Join(dst, "in.bin"), want)
}

// Intent: an exec whose request a COM1 guest would lose fails at once with the
// size and the limit, where it used to hang (decision 0047).
func TestRemoteExecOverTheCOMLimitIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, _ := newCOMGuest(t, remote.KindProxmox, true)
	spec := rSpec(t, "win")
	spec.ImagePath = qcowImage(t, winManifest)
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "win"); err != nil {
		t.Fatal(err)
	}
	_, err := b.Exec(ctx, "win", ExecRequest{Command: []string{"cmd", "/c", strings.Repeat("x", 5000)}})
	if err == nil || !strings.Contains(err.Error(), "3800") {
		t.Errorf("err = %v, want it to name the 3800-byte limit", err)
	}
}

// Intent: only COM1 has the limit. A Linux guest's serial driver keeps up with
// long lines, and small chunks would make its copies many times slower.
func TestRemoteCopyIntoLinuxGuestKeepsLargeChunks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, g := newCOMGuest(t, remote.KindLibvirt, false)
	if _, err := b.Create(ctx, rSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	src, dst := filepath.Join(t.TempDir(), "in.bin"), filepath.Join(t.TempDir(), "guest.bin")
	want := blob(t, src, 100_000)
	if err := b.Copy(ctx, "web", CopyRequest{HostPath: src, GuestPath: dst, ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, dst, want)
	if _, puts := g.counts(); puts != 1 {
		t.Errorf("a 100 KB copy took %d put requests, want 1", puts)
	}
}
