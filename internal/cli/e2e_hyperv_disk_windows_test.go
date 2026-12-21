//go:build windows && hyperv_integration

package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/hyperv"
)

// TestE2EHyperVReplacementDiskBoot covers the Hyper-V restart failure after
// snapshot or restore in a profile's state folder. Branch replaces the source
// disk the same way, so the source must still start after a branch too.
func TestE2EHyperVReplacementDiskBoot(t *testing.T) {
	testImage := os.Getenv(envHyperVImage)
	if testImage == "" {
		if os.Getenv(envHyperVRequire) != "" {
			t.Fatalf("%s not set", envHyperVImage)
		}
		t.Skipf("%s not set", envHyperVImage)
	}

	// Hyper-V repeats the VM name inside the state path and limits the resulting path.
	home, err := os.MkdirTemp("", "br-acl'")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Errorf("remove state folder: %v", err)
		}
	})
	t.Setenv("BACKROOM_HOME", home)
	t.Setenv(backend.EnvBootTimeout, "5m")
	name := "e2e-hv-disk-" + strings.ToLower(rand.Text()[:10])
	branch := name + "-branch"
	t.Setenv("BACKROOM_TEST_HYPERV_VM", hyperv.HostName(name))
	const setProfileACL = `$me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$acl = Get-Acl -LiteralPath $env:BACKROOM_HOME
$acl.SetSecurityDescriptorSddlForm("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;$me)", 'Access')
Set-Acl -LiteralPath $env:BACKROOM_HOME -AclObject $acl`
	readHyperVTestHost(t, setProfileACL)

	cfg := filepath.Join(home, "backroom.yaml")
	yaml := fmt.Sprintf(`version: 1
name: %s
backend: hyperv
image: {name: e2e-hyperv, tag: test}
resources: {cpus: 2, memory: 2GiB, disk: 1GiB}
network: {mode: none}
`, name)
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		code := Execute(append([]string{"-c", cfg}, args...), &out, &errOut)
		t.Logf("backroom %s -> %d\n%s%s", strings.Join(args, " "), code, out.String(), errOut.String())
		if code != ExitOK {
			t.Fatalf("backroom %s failed with exit %d", strings.Join(args, " "), code)
		}
		return out.String()
	}
	t.Cleanup(func() {
		for _, id := range []string{branch, name} {
			if _, err := os.Stat(filepath.Join(home, "vms", id, "vm.json")); os.IsNotExist(err) {
				continue
			}
			var out, errOut bytes.Buffer
			if code := Execute([]string{"-c", cfg, "down", id}, &out, &errOut); code != ExitOK {
				t.Errorf("down %s failed with exit %d: %s", id, code, errOut.String())
			}
		}
	})
	boot := func(t *testing.T) {
		t.Helper()
		out := run(t, "-o", "json", "up")
		var status backend.Status
		if err := json.Unmarshal([]byte(out), &status); err != nil || status.State != backend.StateRunning || status.VM.Name != name {
			t.Fatalf("up did not report the source running: %q", out)
		}
	}

	run(t, "image", "import", testImage, "e2e-hyperv:test")
	boot(t)
	const vmAndHomePolicy = `$vm = Get-VM -Name $env:BACKROOM_TEST_HYPERV_VM
$vm.Id.ToString()
(Get-Acl -LiteralPath $env:BACKROOM_HOME).GetSecurityDescriptorSddlForm('Access')`
	const diskPolicy = vmAndHomePolicy + `
$worker = [Security.Principal.NTAccount]::new('NT VIRTUAL MACHINE', $vm.Id.ToString()).Translate([Security.Principal.SecurityIdentifier])
$disk = (Get-VMHardDiskDrive -VM $vm).Path
(Get-Acl -LiteralPath $disk).GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]) |
  Where-Object { $_.IdentityReference.Value -ne $worker.Value } |
  ForEach-Object { "$($_.IdentityReference.Value) $($_.AccessControlType) $($_.FileSystemRights)" } | Sort-Object`
	initialVMAndHome := readHyperVTestHost(t, vmAndHomePolicy)

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"snapshot", []string{"snapshot", "create", "before-changes", name, "--stop"}},
		{"restore", []string{"restore", "before-changes", name, "--stop"}},
		{"branch_source", []string{"branch", branch, name, "--stop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run(t, tc.args...)
			beforeBoot := readHyperVTestHost(t, diskPolicy)
			if !strings.HasPrefix(beforeBoot, initialVMAndHome+"\n") {
				t.Errorf("disk replacement changed the VM identity or state folder ACL:\n%s", beforeBoot)
			}
			boot(t)
			if got := readHyperVTestHost(t, diskPolicy); got != beforeBoot {
				t.Errorf("VM identity, state folder ACL, or unrelated disk ACL entries changed on boot:\nbefore:\n%s\nafter:\n%s", beforeBoot, got)
			}
		})
	}
}

func readHyperVTestHost(t *testing.T, script string) string {
	t.Helper()
	out, err := (hyperv.ExecRunner{}).Run(t.Context(), script)
	if err != nil {
		t.Fatalf("Hyper-V host setup or inspection failed: %v", err)
	}
	return strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n"))
}
