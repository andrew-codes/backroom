package backend

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
)

// startedDesktopCOM starts a guest of the VirtualBox and VMware driver whose
// real agent sits behind a serial port; a Windows guest's port is a COM1 that
// loses long lines.
func startedDesktopCOM(t *testing.T, manifest string, mounts ...config.Mount) (*desktopBackend, *comGuest) {
	t.Helper()
	t.Setenv(EnvBootTimeout, "20s")
	g := &comGuest{lossy: manifest == winVMDKManifest}
	b, _ := newTestDesktop(t, g.DialAgent)
	spec := dtSpec(t, "vm")
	spec.ImagePath = vmdkImage(t, manifest)
	spec.Config.Mounts = mounts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "vm"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return b, g
}

// Intent: `backroom cp` into a Windows guest on VirtualBox or VMware delivers a
// file of any size intact, also into a branch, which is a guest of its own.
func TestDesktopCopyIntoWindowsGuestSurvivesCOM1(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, _ := startedDesktopCOM(t, winVMDKManifest)
	src := filepath.Join(t.TempDir(), "in.bin")
	want := blob(t, src, 200_000)
	dst := filepath.Join(t.TempDir(), "guest.bin")
	if err := b.Copy(ctx, "vm", CopyRequest{HostPath: src, GuestPath: dst, ToGuest: true}); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	wantFile(t, dst, want)

	if err := b.Stop(ctx, "vm"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Clone(ctx, "vm", "branch"); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "branch"); err != nil {
		t.Fatal(err)
	}
	dst = filepath.Join(t.TempDir(), "branch.bin")
	if err := b.Copy(ctx, "branch", CopyRequest{HostPath: src, GuestPath: dst, ToGuest: true}); err != nil {
		t.Fatalf("Copy into a branch: %v", err)
	}
	wantFile(t, dst, want)
}

// Intent: a copy into a Windows guest on VirtualBox or VMware leaves there
// exactly the bytes that were sent, or refuses the path before it sends
// anything.
func TestDesktopCopyIntoWindowsGuestKeepsEveryByte(t *testing.T) {
	b, _ := startedDesktopCOM(t, winVMDKManifest)
	checkCopiesKeepEveryByte(t, b, "vm")
}

// Intent: a copy mount of a Windows guest on COM1 arrives intact at the first
// start, as `backroom cp` does.
func TestDesktopCopyMountIntoWindowsGuestSurvivesCOM1(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "work")
	want := blob(t, filepath.Join(src, "in.bin"), 64_000)
	startedDesktopCOM(t, winVMDKManifest, config.Mount{Source: src, Target: dst, Mode: config.MountCopy})
	wantFile(t, filepath.Join(dst, "in.bin"), want)
}

// Intent: an exec whose request a COM1 guest would lose fails at once with the
// limit, streamed or not (decision 0047).
func TestDesktopExecOverTheCOMLimitIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, _ := startedDesktopCOM(t, winVMDKManifest)
	req := ExecRequest{Command: []string{"cmd", "/c", strings.Repeat("x", 5000)}}
	if _, err := b.Exec(ctx, "vm", req); err == nil || !strings.Contains(err.Error(), "3800") {
		t.Errorf("Exec err = %v, want it to name the 3800-byte limit", err)
	}
	var out strings.Builder
	if _, err := b.ExecStream(ctx, "vm", req, &out, &out); err == nil || !strings.Contains(err.Error(), "3800") {
		t.Errorf("ExecStream err = %v, want it to name the 3800-byte limit", err)
	}
}

// Intent: only a Windows guest gets small pieces. A Linux guest's serial driver
// keeps up with long lines, and small pieces would slow its copies many times.
func TestDesktopCopyIntoLinuxGuestKeepsLargeChunks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, g := startedDesktopCOM(t, vmdkManifest)
	src, dst := filepath.Join(t.TempDir(), "in.bin"), filepath.Join(t.TempDir(), "guest.bin")
	want := blob(t, src, 100_000)
	if err := b.Copy(ctx, "vm", CopyRequest{HostPath: src, GuestPath: dst, ToGuest: true}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, dst, want)
	if _, puts := g.counts(); puts != 1 {
		t.Errorf("a 100 KB copy took %d put requests, want 1", puts)
	}
}
