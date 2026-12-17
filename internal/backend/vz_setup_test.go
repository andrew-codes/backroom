//go:build !windows

package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

func TestVZCreateRecordsPortsProvisionCopiesAndMAC(t *testing.T) {
	v, _ := fixture(t, true)
	s := spec("rec")
	src := t.TempDir()
	s.Config.Mounts = []config.Mount{{Source: src, Target: "/work/code", Mode: config.MountCopy}, {Source: src, Target: "/share", ReadOnly: true}}
	s.Config.Provision = []config.Provision{{Name: "p", Run: "true"}}
	s.Config.Ports = []config.Port{{Host: config.PortRange{Start: 8000, End: 8001}, Guest: config.PortRange{Start: 80, End: 81}, Protocol: "udp"}}
	if _, err := v.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	sp, err := v.store.LoadSpec("rec")
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Mounts) != 1 || !sp.Mounts[0].ReadOnly {
		t.Errorf("only the share is attached as a device: %+v", sp.Mounts)
	}
	if len(sp.Copies) != 1 || sp.Copies[0].Target != "/work/code" || sp.Copies[0].Source != src {
		t.Errorf("copies = %+v", sp.Copies)
	}
	if len(sp.Provision) != 1 || sp.Provision[0].Name != "p" {
		t.Errorf("provision = %+v", sp.Provision)
	}
	if len(sp.Ports) != 2 || sp.Ports[1] != (vzstore.Forward{Host: 8001, Guest: 81, Protocol: "udp"}) {
		t.Errorf("ports = %+v", sp.Ports)
	}
	if len(sp.MAC) != 17 || sp.MAC[1] != '2' && sp.MAC[1] != '6' && sp.MAC[1] != 'a' && sp.MAC[1] != 'e' {
		t.Errorf("mac %q is not locally administered unicast", sp.MAC)
	}
	other := spec("rec2")
	if _, err := v.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if sp2, _ := v.store.LoadSpec("rec2"); sp2.MAC == sp.MAC {
		t.Error("two VMs share a MAC address")
	}
}

func TestVZStartCopiesThenProvisionsOnce(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	work := t.TempDir()
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	// "Guest" paths are directories on this machine: the real agent serves them.
	target := filepath.Join(work, "guest", "deep", "code")
	marker := filepath.Join(work, "ran")
	s := spec("cp1")
	s.Config.Mounts = []config.Mount{{Source: src, Target: target, Mode: config.MountCopy}}
	// The step sees the copied files and appends to a marker on every run.
	s.Config.Provision = []config.Provision{{Name: "check", Run: "test -f " + filepath.Join(target, "sub", "a.txt") + " && echo x >> " + marker}}
	if _, err := v.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "cp1"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(target, "sub", "a.txt")); err != nil || string(b) != "a" {
		t.Fatalf("copied file = %q, %v", b, err)
	}
	if sp, _ := v.store.LoadSpec("cp1"); !sp.Copied || !sp.Provisioned {
		t.Errorf("spec = %+v", sp)
	}
	// A reboot repeats neither: what the guest deleted stays deleted.
	if err := os.Remove(filepath.Join(target, "sub", "a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(ctx, "cp1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "cp1"); err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(target, "sub", "a.txt")) {
		t.Error("copy mount copied again on reboot")
	}
	if b, _ := os.ReadFile(marker); string(b) != "x\n" {
		t.Errorf("provision ran more than once: %q", b)
	}
}

func TestVZStartProvisionFailureStopsTheVMAndRetries(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	flag := filepath.Join(t.TempDir(), "ok")
	s := spec("pf")
	s.Config.Mounts = nil
	s.Config.Provision = []config.Provision{
		{Name: "first", Run: "true"},
		{Name: "second", Run: "echo boom >&2; test -f " + flag},
	}
	if _, err := v.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	err := v.Start(ctx, "pf")
	if err == nil || !strings.Contains(err.Error(), `provision step "second" failed with exit code 1`) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if v.store.PIDAlive("pf", v.sys.PIDAlive) {
		t.Error("a failed setup left the VM running")
	}
	if sp, _ := v.store.LoadSpec("pf"); sp.Provisioned {
		t.Error("a failed provision was recorded")
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "pf"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if sp, _ := v.store.LoadSpec("pf"); !sp.Provisioned {
		t.Error("a successful provision was not recorded")
	}
}

func TestVZStartCopyFailureStopsTheVM(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	s := spec("cf")
	src := t.TempDir()
	s.Config.Mounts = []config.Mount{{Source: src, Target: "/x/y", Mode: config.MountCopy}}
	if _, err := v.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "cf"); err == nil || !strings.Contains(err.Error(), "copy ") {
		t.Fatalf("err = %v", err)
	}
	if v.store.PIDAlive("cf", v.sys.PIDAlive) {
		t.Error("a failed copy left the VM running")
	}
	if sp, _ := v.store.LoadSpec("cf"); sp.Copied {
		t.Error("a failed copy was recorded")
	}
}

func TestVZCreateChecksTheGuest(t *testing.T) {
	ctx := context.Background()
	t.Run("shell the guest lacks", func(t *testing.T) {
		v, _ := fixture(t, true)
		s := spec("sh")
		s.Config.Provision = []config.Provision{{Name: "p", Run: "x", Shell: config.ShellCmd}}
		if _, err := v.Create(ctx, s); err == nil || !strings.Contains(err.Error(), `shell "cmd" is not available`) {
			t.Errorf("err = %v", err)
		}
		if fileExists(v.store.VMDir("sh")) {
			t.Error("a rejected create left a VM directory")
		}
	})
	t.Run("image without agent", func(t *testing.T) {
		v, _ := fixture(t, false)
		for name, edit := range map[string]func(*config.Config){
			"provision": func(c *config.Config) { c.Provision = []config.Provision{{Name: "p", Run: "true"}} },
			"copy":      func(c *config.Config) { c.Mounts = []config.Mount{{Source: ".", Target: "/w", Mode: config.MountCopy}} },
		} {
			s := spec("na-" + name)
			edit(&s.Config)
			if _, err := v.Create(ctx, s); err == nil || !strings.Contains(err.Error(), "needs the guest agent") {
				t.Errorf("%s: err = %v", name, err)
			}
		}
		// Shares and ports need no agent.
		s := spec("na-ok")
		s.Config.Ports = []config.Port{{Host: config.Single(8000), Guest: config.Single(80)}}
		if _, err := v.Create(ctx, s); err != nil {
			t.Errorf("ports without agent: %v", err)
		}
	})
}

func TestVZLinuxProvisionsAndCopies(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	dir := bundle(t, directManifest, map[string]string{"vmlinux": "K", "initrd.img": "I"})
	work := t.TempDir()
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(work, "guest", "code")
	cs := linuxSpec("lp", dir)
	cs.Config.Mounts = []config.Mount{{Source: src, Target: target, Mode: config.MountCopy}}
	cs.Config.Provision = []config.Provision{{Name: "bash", Shell: config.ShellBash, Run: "test -f " + filepath.Join(target, "f")}}
	if _, err := v.Create(ctx, cs); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "lp"); err != nil {
		t.Fatal(err)
	}
	if sp, _ := v.store.LoadSpec("lp"); !sp.Copied || !sp.Provisioned {
		t.Errorf("spec = %+v", sp)
	}
	// PowerShell on a Linux guest needs pwsh; the shell table allows it.
	bad := linuxSpec("lp2", dir)
	bad.Config.Provision = []config.Provision{{Name: "p", Shell: config.ShellCmd, Run: "x"}}
	if _, err := v.Create(ctx, bad); err == nil || !strings.Contains(err.Error(), "not available on a linux guest") {
		t.Errorf("cmd on linux: %v", err)
	}
}

func TestVZStartCopyTargetAtRootIsRejected(t *testing.T) {
	ctx := context.Background()
	v, _ := fixture(t, true)
	s := spec("rt")
	s.Config.Mounts = []config.Mount{{Source: t.TempDir(), Target: "/", Mode: config.MountCopy}}
	if _, err := v.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, "rt"); err == nil || !strings.Contains(err.Error(), "below the root") {
		t.Errorf("err = %v", err)
	}
}
