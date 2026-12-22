package hyperv

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"maps"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/andrew-codes/backroom/internal/input"
)

// recorder is a Runner that returns canned output and remembers the scripts.
type recorder struct {
	out     string
	err     error
	scripts []string
}

func (r *recorder) Run(_ context.Context, script string) ([]byte, error) {
	r.scripts = append(r.scripts, script)
	return []byte(r.out), r.err
}

func TestNames(t *testing.T) {
	if HostName("web") != "backroom-web" {
		t.Error(HostName("web"))
	}
	if PipePath("web") != `\\.\pipe\backroom-web` {
		t.Error(PipePath("web"))
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"plain":         "'plain'",
		"it's":          "'it''s'",
		"C:\\a b\\c":    "'C:\\a b\\c'",
		"\u2018x\u2019": "'\u2018\u2018x\u2019\u2019'",
		"$(calc)":       "'$(calc)'",
		"":              "''",
	} {
		if got := quote(in); got != want {
			t.Errorf("quote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEncodeCommand(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(encodeCommand("a\u00e9😀"))
	if err != nil {
		t.Fatal(err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != "a\u00e9😀" {
		t.Errorf("round trip = %q", got)
	}
}

func TestWrapCatchesErrors(t *testing.T) {
	w := wrap("Get-VM")
	for _, want := range []string{"$ErrorActionPreference='Stop'", "try {\nGet-VM\n}", "[Console]::Error.WriteLine", "exit 1"} {
		if !strings.Contains(w, want) {
			t.Errorf("wrapped script lacks %q:\n%s", want, w)
		}
	}
}

func TestScriptErrorHintsAtPermissions(t *testing.T) {
	denied := (&ScriptError{Message: "You do not have the required permission to complete this task."}).Error()
	if !strings.Contains(denied, "Hyper-V Administrators") {
		t.Errorf("no hint: %s", denied)
	}
	other := (&ScriptError{Message: "disk is full"}).Error()
	if strings.Contains(other, "Administrators") || !strings.Contains(other, "disk is full") {
		t.Errorf("unexpected: %s", other)
	}
}

// TestScriptErrorNamesRefusedFolder covers New-VM run by an elevated
// Administrator with BACKROOM_HOME in a folder whose ACL grants only that user,
// not SYSTEM. The message is the one Hyper-V printed, with the path shortened.
// The hint must name that folder's permissions, not tell an Administrator to
// become one.
func TestScriptErrorNamesRefusedFolder(t *testing.T) {
	const vmDir = `C:\Users\dev\brhome\vms\web\hv\backroom-web`
	got := (&ScriptError{Message: "Failed to create a new virtual machine.\n\n'backroom-web' failed to realize.\n\n" +
		"Failed to change Smart Paging location to '" + vmDir + "'.\n\nFailed to create a new virtual machine.\n\n" +
		"'backroom-web' failed to realize. (Virtual machine ID 5B7C5A03-C154-4F4B-B4F7-C11B32B7399D)\n\n" +
		"Failed to change Smart Paging store for virtual machine 'backroom-web' to '" + vmDir + "':Access is denied. (0x80070005). " +
		"(Virtual machine ID 5B7C5A03-C154-4F4B-B4F7-C11B32B7399D)"}).Error()
	hint := got[strings.LastIndex(got, "\n")+1:]
	for _, want := range []string{"SYSTEM", "could not use " + vmDir + ",", "permissions", "BACKROOM_HOME", `/grant "*S-1-5-18:(OI)(CI)F"`} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint lacks %q: %s", want, hint)
		}
	}
	if strings.Contains(got, "Hyper-V Administrators") || strings.Contains(got, "run backroom as Administrator") {
		t.Errorf("hint tells an Administrator to become one: %s", hint)
	}
	// Access denied with no path, as a share or a port proxy reports it, keeps the rights hint.
	if bare := (&ScriptError{Message: "Access is denied."}).Error(); !strings.Contains(bare, "Hyper-V Administrators") {
		t.Errorf("no rights hint: %s", bare)
	}
}

func TestCreateVMNoNetwork(t *testing.T) {
	r := &recorder{}
	if err := (PowerShell{r}).CreateVM(context.Background(), VMSpec{Name: "web", NoNetwork: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], `Get-VMNetworkAdapter -VMName 'backroom-web' | Remove-VMNetworkAdapter`) {
		t.Errorf("script must remove the adapters:\n%s", r.scripts[0])
	}
	r = &recorder{}
	_ = (PowerShell{r}).CreateVM(context.Background(), VMSpec{Name: "web"})
	if strings.Contains(r.scripts[0], "Remove-VMNetworkAdapter") {
		t.Errorf("default keeps the adapter:\n%s", r.scripts[0])
	}
}

func TestCreateVMDisplay(t *testing.T) {
	r := &recorder{}
	if err := (PowerShell{r}).CreateVM(context.Background(), VMSpec{Name: "web", Width: 1280, Height: 720}); err != nil {
		t.Fatal(err)
	}
	if want := `Set-VMVideo -VMName 'backroom-web' -HorizontalResolution 1280 -VerticalResolution 720 -ResolutionType Single`; !strings.Contains(r.scripts[0], want) {
		t.Errorf("script lacks %q:\n%s", want, r.scripts[0])
	}
	for _, spec := range []VMSpec{{Name: "web"}, {Name: "web", Width: 1280}} {
		r = &recorder{}
		_ = (PowerShell{r}).CreateVM(context.Background(), spec)
		if strings.Contains(r.scripts[0], "Set-VMVideo") {
			t.Errorf("%+v must keep the default resolution:\n%s", spec, r.scripts[0])
		}
	}
}

func TestPauseAndResumeVM(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{r}
	if err := ps.PauseVM(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if err := ps.ResumeVM(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if r.scripts[0] != "Suspend-VM -Name 'backroom-web'" || r.scripts[1] != "Resume-VM -Name 'backroom-web'" {
		t.Errorf("scripts = %q", r.scripts)
	}
	r.err = errors.New("boom")
	if err := ps.PauseVM(context.Background(), "web"); !errors.Is(err, r.err) {
		t.Errorf("PauseVM: %v", err)
	}
	if err := ps.ResumeVM(context.Background(), "web"); !errors.Is(err, r.err) {
		t.Errorf("ResumeVM: %v", err)
	}
}

func TestCreateVMScript(t *testing.T) {
	r := &recorder{}
	err := PowerShell{r}.CreateVM(context.Background(), VMSpec{
		Name: "web", Dir: `C:\b'room\vms\web\hv`, DiskPath: `C:\b'room\vms\web\disk.vhdx`,
		CPUs: 4, MemoryBytes: 2 << 30, Switch: "Lab",
	})
	if err != nil {
		t.Fatal(err)
	}
	s := r.scripts[0]
	for _, want := range []string{
		`$sw = 'Lab'`, `Name = 'backroom-web'`, `Generation = 2`, `MemoryStartupBytes = [uint64]2147483648`,
		`VHDPath = 'C:\b''room\vms\web\disk.vhdx'`, `Path = 'C:\b''room\vms\web\hv'`,
		`Set-VM -Name 'backroom-web' -ProcessorCount 4 -StaticMemory -CheckpointType Disabled -AutomaticStopAction TurnOff`,
		`Set-VMFirmware -VMName 'backroom-web' -EnableSecureBoot Off`,
		`Set-VMComPort -VMName 'backroom-web' -Number 1 -Path '\\.\pipe\backroom-web'`,
		`Remove-VM -Name 'backroom-web' -Force`, `'Default Switch'`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	r.err = errors.New("boom")
	if err := (PowerShell{r}).CreateVM(context.Background(), VMSpec{Name: "web"}); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
}

func TestNewDiskScripts(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{r}
	if err := ps.NewDisk(context.Background(), DiskSpec{Path: `C:\d.vhdx`, Parent: `C:\base.vhdx`}); err != nil {
		t.Fatal(err)
	}
	if err := ps.NewDisk(context.Background(), DiskSpec{Path: `C:\d.vhdx`, SizeBytes: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], `New-VHD -Path 'C:\d.vhdx' -ParentPath 'C:\base.vhdx' -Differencing`) {
		t.Errorf("differencing script: %s", r.scripts[0])
	}
	if !strings.Contains(r.scripts[1], `-SizeBytes ([uint64]1073741824) -Dynamic`) {
		t.Errorf("dynamic script: %s", r.scripts[1])
	}
}

func TestDiskSize(t *testing.T) {
	r := &recorder{out: "10737418240\r\n"}
	n, err := PowerShell{r}.DiskSize(context.Background(), `C:\base.vhdx`)
	if err != nil || n != 10737418240 {
		t.Errorf("DiskSize = %d, %v", n, err)
	}
	if !strings.Contains(r.scripts[0], `(Get-VHD -Path 'C:\base.vhdx').Size`) {
		t.Errorf("script: %s", r.scripts[0])
	}
	r.out = "garbage"
	if _, err := (PowerShell{r}).DiskSize(context.Background(), "x"); err == nil {
		t.Error("garbage output should fail")
	}
	r.err = errors.New("no file")
	if _, err := (PowerShell{r}).DiskSize(context.Background(), "x"); err == nil {
		t.Error("runner error should fail")
	}
}

func TestPowerOperations(t *testing.T) {
	ctx := context.Background()
	r := &recorder{}
	ps := PowerShell{r}
	if err := ps.StartVM(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := ps.StopVM(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := ps.RemoveVM(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{
		"Start-VM -Name 'backroom-web'",
		"Stop-VM -Name 'backroom-web' -TurnOff -Force",
		"Remove-VM -Name 'backroom-web' -Force",
	} {
		if !strings.Contains(r.scripts[i], want) {
			t.Errorf("script %d lacks %q:\n%s", i, want, r.scripts[i])
		}
	}
	if !strings.Contains(r.scripts[1], "-ErrorAction SilentlyContinue") {
		t.Error("Stop must tolerate a missing VM")
	}
}

func TestVMStates(t *testing.T) {
	ctx := context.Background()
	r := &recorder{out: `[{"name":"backroom-a","state":"Running"},{"name":"backroom-b","state":"Off"},{"name":"other","state":"Off"}]`}
	got, err := PowerShell{r}.VMStates(ctx)
	if err != nil || len(got) != 2 || got["a"] != "Running" || got["b"] != "Off" {
		t.Errorf("VMStates = %v, %v", got, err)
	}
	for in, n := range map[string]int{"": 0, "[]\r\n": 0, `{"name":"backroom-a","state":"Off"}`: 1} {
		r.out = in
		got, err := PowerShell{r}.VMStates(ctx)
		if err != nil || len(got) != n {
			t.Errorf("VMStates(%q) = %v, %v", in, got, err)
		}
	}
	r.out = "not json"
	if _, err := (PowerShell{r}).VMStates(ctx); err == nil {
		t.Error("bad json should fail")
	}
	r.err = errors.New("denied")
	if _, err := (PowerShell{r}).VMStates(ctx); err == nil {
		t.Error("runner error should fail")
	}
}

// TestVMStatesWhileVMsAreRemoved checks the rule that removing one VM never
// makes the state query fail or misreport another VM. A command on one VM used
// to fail with "the object was not found" while another VM was being removed:
// Get-VM lists every VM, then reads each one, and writes an ObjectNotFound error
// for a VM removed in between. The check runs the real script in PowerShell
// against a stand-in Get-VM for every set of up to three VMs, each named as
// backroom's or not, and each running, off, removed before Get-VM read it, or
// refused. The stand-in matches names the way Get-VM -Name does and writes the
// error id, category and message Hyper-V wrote on a Windows 11 host.
// Expected: the query fails, with the refusal's message, exactly when one of
// backroom's VMs was refused, and otherwise reports every running or off
// backroom VM and nothing else.
func TestVMStatesWhileVMsAreRemoved(t *testing.T) {
	exe := powershell(t)
	const (
		gone   = "Hyper-V encountered an error trying to access an object on computer 'HV01' because the object was not found. The object might have been deleted. Verify that the Virtual Machine Management service on the computer is running."
		denied = "You do not have the required permission to complete this task. Contact the administrator of the authorization policy for the computer 'HV01'."
	)
	outcomes := []string{"running", "off", "gone", "denied"}
	type vm struct {
		name, outcome string
		ours          bool
	}
	var cases [][]vm
	var grow func(c []vm)
	grow = func(c []vm) {
		cases = append(cases, c)
		if len(c) == 3 {
			return
		}
		for _, ours := range []bool{true, false} {
			for _, o := range outcomes {
				name := fmt.Sprintf("lab-%d", len(c)+1)
				if ours {
					name = HostName(fmt.Sprintf("vm%d", len(c)+1))
				}
				grow(append(append([]vm(nil), c...), vm{name, o, ours}))
			}
		}
	}
	grow(nil)

	r := &recorder{}
	_, _ = PowerShell{r}.VMStates(context.Background())
	var lists []string
	for _, c := range cases {
		var parts []string
		for _, v := range c {
			parts = append(parts, v.name+"="+v.outcome)
		}
		lists = append(lists, quote(strings.Join(parts, ",")))
	}
	harness := `$script = ` + quote(r.scripts[0]) + `
$gone = ` + quote(gone) + `
$denied = ` + quote(denied) + `
function Out64([string]$s) { [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($s)) }
foreach ($list in @(` + strings.Join(lists, ",") + `)) {
  $vms = @($list -split ',' | Where-Object { $_ } | ForEach-Object { $n, $o = $_ -split '='; [pscustomobject]@{ Name = $n; Outcome = $o } })
  & {
    function Get-VM {
      [CmdletBinding()] param([string[]]$Name)
      foreach ($v in $vms) {
        if ($Name -and -not @($Name | Where-Object { $v.Name -like $_ })) { continue }
        switch ($v.Outcome) {
          'running' { [pscustomobject]@{ Name = $v.Name; State = 'Running' } }
          'off' { [pscustomobject]@{ Name = $v.Name; State = 'Off' } }
          'gone' { $PSCmdlet.WriteError([Management.Automation.ErrorRecord]::new([Exception]::new($gone), 'ObjectNotFound', 'ObjectNotFound', $null)) }
          'denied' { $PSCmdlet.WriteError([Management.Automation.ErrorRecord]::new([Exception]::new($denied), 'AccessDenied', 'PermissionDenied', $null)) }
        }
      }
    }
    $ErrorActionPreference = 'Stop'
    try { 'ok:' + (Out64 ((. ([scriptblock]::Create($script))) -join '')) } catch { 'err:' + (Out64 $_.Exception.Message) }
  }
}`
	out, err := ExecRunner{Exe: exe}.Run(context.Background(), harness)
	if err != nil {
		t.Fatalf("harness: %v", err)
	}
	lines := strings.Fields(string(out))
	if len(lines) != len(cases) {
		t.Fatalf("harness printed %d results for %d cases:\n%s", len(lines), len(cases), out)
	}
	for i, c := range cases {
		want := map[string]string{}
		refused := false
		for _, v := range c {
			if !v.ours {
				continue
			}
			switch v.outcome {
			case "running":
				want[strings.TrimPrefix(v.name, Prefix)] = "Running"
			case "off":
				want[strings.TrimPrefix(v.name, Prefix)] = "Off"
			case "denied":
				refused = true
			}
		}
		kind, payload, _ := strings.Cut(lines[i], ":")
		text, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			t.Fatalf("case %d: bad result %q", i, lines[i])
		}
		switch {
		case refused && (kind != "err" || string(text) != denied):
			t.Errorf("%v: query gave %s %q, want the refusal", c, kind, text)
		case refused:
		case kind != "ok":
			t.Errorf("%v: query failed with %q, want %v", c, text, want)
		default:
			got, err := parseStates(text)
			if err != nil || !maps.Equal(got, want) {
				t.Errorf("%v: query reported %v (%v), want %v", c, got, err, want)
			}
		}
	}
}

func TestScreenshot(t *testing.T) {
	ctx := context.Background()
	data := base64.StdEncoding.EncodeToString([]byte{0xff, 0xff, 0x00, 0xf8})
	r := &recorder{out: `{"Width":2,"Height":1,"Data":"` + data + `"}`}
	th, err := PowerShell{r}.Screenshot(ctx, "web")
	if err != nil || th.Width != 2 || th.Height != 1 || len(th.Data) != 4 {
		t.Fatalf("Screenshot = %+v, %v", th, err)
	}
	for _, want := range []string{"GetVirtualSystemThumbnailImage", "Msvm_VideoHead", `('backroom-web')`, "root\\virtualization\\v2"} {
		if !strings.Contains(r.scripts[0], want) {
			t.Errorf("script lacks %q", want)
		}
	}
	for name, out := range map[string]string{
		"short data": `{"Width":2,"Height":2,"Data":"` + data + `"}`,
		"no size":    `{"Width":0,"Height":0,"Data":""}`,
		"not json":   "nope",
	} {
		r.out = out
		if _, err := (PowerShell{r}).Screenshot(ctx, "web"); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	r.err = errors.New("no console")
	if _, err := (PowerShell{r}).Screenshot(ctx, "web"); err == nil {
		t.Error("runner error should fail")
	}
}

func TestScreenshotHeader(t *testing.T) {
	ctx := context.Background()
	white, red := []byte{0xff, 0xff}, []byte{0x00, 0xf8}
	pixels := append(append([]byte{}, white...), red...) // 2x1
	header := []byte{0x00, 0x18, 0x00, 0x04}
	for _, tc := range []struct {
		name    string
		data    []byte
		wantErr bool
	}{
		{"exact size", pixels, false},
		{"size plus header", append(append([]byte{}, header...), pixels...), false},
		{"one byte short", pixels[:3], true},
		{"size plus 2", append([]byte{1, 2}, pixels...), true},
		{"size plus 8", append(append(append([]byte{}, header...), header...), pixels...), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := `{"Width":2,"Height":1,"Data":"` + base64.StdEncoding.EncodeToString(tc.data) + `"}`
			th, err := PowerShell{&recorder{out: out}}.Screenshot(ctx, "web")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", th)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			b, err := ThumbnailToPNG(th)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if r, g, bl, _ := img.At(0, 0).RGBA(); r != 0xffff || g != 0xffff || bl != 0xffff {
				t.Errorf("pixel 0 = %x %x %x, want white", r, g, bl)
			}
			if r, g, bl, _ := img.At(1, 0).RGBA(); r != 0xffff || g != 0 || bl != 0 {
				t.Errorf("pixel 1 = %x %x %x, want red", r, g, bl)
			}
		})
	}
}

func TestThumbnailToPNG(t *testing.T) {
	// White (0xffff) then pure red (0xf800), little endian.
	data, err := ThumbnailToPNG(Thumbnail{Width: 2, Height: 1, Data: []byte{0xff, 0xff, 0x00, 0xf8}})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := img.At(0, 0).RGBA(); r != 0xffff || g != 0xffff || b != 0xffff {
		t.Errorf("pixel 0 = %x %x %x, want white", r, g, b)
	}
	if r, g, b, _ := img.At(1, 0).RGBA(); r != 0xffff || g != 0 || b != 0 {
		t.Errorf("pixel 1 = %x %x %x, want red", r, g, b)
	}
}

// powershell finds any PowerShell, so ExecRunner is tested for real wherever
// one exists (Windows runners have powershell.exe, developers often have pwsh).
func powershell(t *testing.T) string {
	t.Helper()
	exe, err := findPowerShell()
	if err != nil {
		t.Skip("no PowerShell on PATH")
	}
	return exe
}

func TestExecRunner(t *testing.T) {
	exe := powershell(t)
	ctx := context.Background()
	out, err := ExecRunner{Exe: exe}.Run(ctx, "Write-Output 'h\u00e9llo'")
	if err != nil || strings.TrimSpace(string(out)) != "h\u00e9llo" {
		t.Errorf("Run = %q, %v", out, err)
	}
	// The default binary is looked up on PATH.
	if out, err := (ExecRunner{}).Run(ctx, "Write-Output ok"); err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Errorf("Run with default exe = %q, %v", out, err)
	}
	_, err = ExecRunner{Exe: exe}.Run(ctx, "throw 'nope, said the script'")
	var se *ScriptError
	if !errors.As(err, &se) || !strings.Contains(se.Message, "nope, said the script") {
		t.Errorf("script failure err = %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := (ExecRunner{Exe: exe}).Run(cctx, "Start-Sleep 5"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled err = %v", err)
	}
}

// TestExecRunnerRunsScriptsWhole checks the rule that PowerShell runs exactly
// the script backroom built, whatever its length and characters. A script
// longer than the Windows command line once failed before PowerShell started
// ("The filename or extension is too long"), which broke `input type` past
// about 28 characters. Each run quotes several generated values into one
// script, which prints each back as base64 of its UTF-8 bytes; every value must
// come back unchanged. Values mix the shapes scripts carry (names, Windows
// paths, passwords with quotes, key codes) with non-ASCII text, PowerShell's
// own quote and escape characters and line breaks, and run from empty to
// 100,000 characters, so some runs are far past the old limit.
func TestExecRunnerRunsScriptsWhole(t *testing.T) {
	exe := powershell(t)
	const runs = 8
	rng := rand.New(rand.NewPCG(20261216, 1))
	pieces := []string{
		"backroom-web", `C:\Users\Zoë\AppData\Roaming\backroom\vms\web`, `\\.\pipe\backroom-web`, "p'w", "it’s", "‘x’",
		"$(calc)", "`n", "@'", "'@", `"`, "#", ";", "{", "}", "\r\n", "\n", "\t", " ",
		"é", "ß", "Ж", "中文", "😀", "@{ keyCode = [uint32]160 }", "0x80070005", "Access is denied.",
	}
	lengths := []int{0, 1, 40, 2_000, 15_000, 100_000}
	for run := range runs {
		var want []string
		var script strings.Builder
		for range 1 + rng.IntN(4) {
			n := lengths[rng.IntN(len(lengths))]
			var v strings.Builder
			for v.Len() < n {
				if rng.IntN(3) == 0 {
					v.WriteString(pieces[rng.IntN(len(pieces))])
				} else {
					v.WriteByte(byte(' ' + rng.IntN('~'-' '+1)))
				}
			}
			want = append(want, v.String())
			fmt.Fprintf(&script, "'v:' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(%s))\n", quote(v.String()))
		}
		out, err := ExecRunner{Exe: exe}.Run(context.Background(), script.String())
		if err != nil {
			t.Fatalf("run %d (%d characters): %v", run, script.Len(), err)
		}
		lines := strings.Fields(string(out))
		if len(lines) != len(want) {
			t.Fatalf("run %d printed %d values, want %d", run, len(lines), len(want))
		}
		for i, line := range lines {
			got, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "v:"))
			if err != nil || string(got) != want[i] {
				t.Errorf("run %d value %d (%d characters) came back changed: %v", run, i, len(want[i]), err)
			}
		}
	}
}

func TestExecRunnerBadBinary(t *testing.T) {
	// A binary that fails without writing to stderr still yields an error.
	exe, err := exec.LookPath("false")
	if err != nil {
		t.Skip("no false binary")
	}
	_, err = ExecRunner{Exe: exe}.Run(context.Background(), "x")
	var se *ScriptError
	if !errors.As(err, &se) || se.Message == "" {
		t.Errorf("err = %v", err)
	}
}

func TestFindPowerShellMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := findPowerShell(); err == nil || !strings.Contains(err.Error(), "powershell.exe") {
		t.Errorf("err = %v", err)
	}
	if _, err := (ExecRunner{}).Run(context.Background(), "x"); err == nil {
		t.Error("Run without PowerShell should fail")
	}
}

// TestGeneratedScriptsParse feeds every script the package can build through
// the PowerShell parser, so a typo in a script fails here instead of on a
// Hyper-V host. It needs a PowerShell but not Hyper-V.
func TestGeneratedScriptsParse(t *testing.T) {
	exe := powershell(t)
	ctx := context.Background()
	r := &recorder{out: `{"Width":1,"Height":1,"Data":"AAA="}`}
	ps := PowerShell{r}
	_ = ps.CreateVM(ctx, VMSpec{Name: "web", Dir: `C:\a'b`, DiskPath: `C:\d.vhdx`, CPUs: 2, MemoryBytes: 1 << 30})
	_ = ps.CreateVM(ctx, VMSpec{Name: "web", Switch: "Lab", Width: 1920, Height: 1080})
	_ = ps.PauseVM(ctx, "web")
	_ = ps.ResumeVM(ctx, "web")
	_ = ps.SaveVM(ctx, "web")
	_ = ps.DiscardSavedState(ctx, "web")
	_ = ps.NewDisk(ctx, DiskSpec{Path: "a", Parent: "b"})
	_ = ps.NewDisk(ctx, DiskSpec{Path: "a", SizeBytes: 1})
	_, _ = ps.DiskSize(ctx, "a")
	_ = ps.StartVM(ctx, "web")
	_ = ps.StartVMWithReplacementDisk(ctx, "web", `C:\Users\O'Neil\AppData\Roaming\backroom\vms\web\disk.vhdx`)
	_ = ps.StopVM(ctx, "web")
	_ = ps.ShutdownVM(ctx, "web")
	_ = ps.RemoveVM(ctx, "web")
	_, _ = ps.VMStates(ctx)
	_, _ = ps.Screenshot(ctx, "web")
	_, _ = ps.GuestAddr(ctx, "web")
	_, _ = ps.HostAddr(ctx, "web")
	_ = ps.Share(ctx, ShareSpec{VM: "web", User: ShareUser("web"), Password: "p'w", GuestAddr: "10.0.0.2",
		Shares: []Share{{Name: ShareName("web", 0), Path: `C:\a'b`}, {Name: ShareName("web", 1), Path: `C:\c`, ReadOnly: true}}})
	_ = ps.Unshare(ctx, "web", []string{`C:\a'b`})
	_ = ps.Forward(ctx, "10.0.0.2", []Forward{{Host: 80, Guest: 8080}})
	_ = ps.Unforward(ctx, []Forward{{Host: 80, Guest: 8080}})
	if len(r.scripts) == 0 {
		t.Fatal("no scripts to parse")
	}
	for i, s := range r.scripts {
		b64 := base64.StdEncoding.EncodeToString([]byte(wrap(s)))
		check := `$e = $null; [void][System.Management.Automation.Language.Parser]::ParseInput([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('` +
			b64 + `')), [ref]$null, [ref]$e); $e | ForEach-Object { $_.Message }; "errors=" + @($e).Count`
		out, err := ExecRunner{Exe: exe}.Run(ctx, check)
		if err != nil || strings.TrimSpace(string(out)) != "errors=0" {
			t.Errorf("script %d does not parse: %v\n%s\n--- script ---\n%s", i, err, out, s)
		}
	}
}

func TestSaveVMAndDiscardSavedState(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{Runner: r}
	if err := ps.SaveVM(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if err := ps.DiscardSavedState(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 2 || r.scripts[0] != "Save-VM -Name 'backroom-web'" {
		t.Fatalf("scripts: %q", r.scripts)
	}
	// Discarding only touches a VM that is Saved, so it is safe on any other state.
	if d := r.scripts[1]; !strings.Contains(d, "$v.State -eq 'Saved'") || !strings.Contains(d, "Remove-VMSavedState -VMName 'backroom-web'") || !strings.Contains(d, "SilentlyContinue") {
		t.Errorf("discard script:\n%s", d)
	}
	r.err = errors.New("access denied")
	if err := ps.SaveVM(context.Background(), "web"); !errors.Is(err, r.err) {
		t.Errorf("SaveVM: %v", err)
	}
	if err := ps.DiscardSavedState(context.Background(), "web"); !errors.Is(err, r.err) {
		t.Errorf("DiscardSavedState: %v", err)
	}
}

func TestShutdownVMIsGraceful(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{Runner: r}
	if err := ps.ShutdownVM(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 1 || !strings.Contains(r.scripts[0], "Stop-VM -Name 'backroom-web' -Force") || strings.Contains(r.scripts[0], "-TurnOff") {
		t.Errorf("want a clean Stop-VM without -TurnOff:\n%v", r.scripts)
	}
}

func TestVirtualKeyAndActions(t *testing.T) {
	for key, want := range map[string]int{"a": 0x41, "z": 0x5A, "0": 0x30, "enter": 0x0D, "f1": 0x70, "f12": 0x7B, "/": 0xBF, "delete": 0x2E} {
		if got, err := VirtualKey(key); err != nil || got != want {
			t.Errorf("VirtualKey(%q) = %#x, %v; want %#x", key, got, err, want)
		}
	}
	for _, key := range []string{"", "ab", "f13", "é"} {
		if _, err := VirtualKey(key); err == nil {
			t.Errorf("VirtualKey(%q) should fail", key)
		}
	}
	if _, err := KeyActions(input.Press{Key: "nope"}); err == nil {
		t.Error("KeyActions with an unknown key should fail")
	}
	for name, want := range map[string]int{"": 1, "left": 1, "right": 2, "middle": 3} {
		if got, err := MouseButton(name); err != nil || got != want {
			t.Errorf("MouseButton(%q) = %d, %v", name, got, err)
		}
	}
	if _, err := MouseButton("back"); err == nil {
		t.Error("MouseButton(back) should fail")
	}
}

func TestSendKeysAndPointer(t *testing.T) {
	ctx := context.Background()
	r := &recorder{}
	acts, _ := KeyActions(input.Press{Key: "c", Mods: []string{"ctrl"}})
	if err := (PowerShell{r}).SendKeys(ctx, "web", acts); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Msvm_Keyboard", "('backroom-web')", "PressKey", "ReleaseKey", "[uint32]162", "[uint32]67"} {
		if !strings.Contains(r.scripts[0], want) {
			t.Errorf("keys script lacks %q:\n%s", want, r.scripts[0])
		}
	}
	if err := (PowerShell{r}).SendPointer(ctx, "web", 10, 20, 2); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Msvm_SyntheticMouse", "Msvm_VideoHead", "$w = 1024; $h = 768", "-ge $w -or 20 -ge $h", "is outside the", "SetAbsolutePosition", "[int32]10", "[int32]20", "SetButtonState", "buttonIndex = [uint32]2", "isDown = $true", "isDown = $false"} {
		if !strings.Contains(r.scripts[1], want) {
			t.Errorf("pointer script lacks %q:\n%s", want, r.scripts[1])
		}
	}
	if err := (PowerShell{r}).SendPointer(ctx, "web", 1, 2, 0); err != nil || strings.Contains(r.scripts[2], "SetButtonState") {
		t.Errorf("move-only script clicks: %v", err)
	}
	r.err = errors.New("denied")
	if err := (PowerShell{r}).SendKeys(ctx, "web", acts); err == nil {
		t.Error("runner error should fail")
	}
	if err := (PowerShell{r}).SendPointer(ctx, "web", 1, 2, 0); err == nil {
		t.Error("runner error should fail")
	}
}
