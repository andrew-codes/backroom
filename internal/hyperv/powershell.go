package hyperv

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"unicode/utf16"
)

// Prefix is put in front of every VM name in Hyper-V, so backroom VMs are easy
// to tell from the user's own and List never touches the latter.
const Prefix = "backroom-"

// HostName is the Hyper-V name of the backroom VM called name.
func HostName(name string) string { return Prefix + name }

// PipePath is the named pipe Hyper-V exposes the guest's COM1 on.
func PipePath(name string) string { return `\\.\pipe\backroom-` + name }

// Runner executes one PowerShell script and returns its standard output. A
// non-nil error carries the script's error text.
type Runner interface {
	Run(ctx context.Context, script string) ([]byte, error)
}

// ExecRunner runs scripts with the PowerShell found on PATH. The command line
// carries only a fixed bootstrap, as -EncodedCommand, and the script follows on
// standard input. Windows caps a command line at 32,767 characters and
// -EncodedCommand is about 2.7 times the script, so the command line cannot
// carry a script past about 12,000 characters, which `input type` reaches at
// 29 letters. No quoting survives the command line and no script file is
// written; the execution policy never applies, and Bypass is passed anyway so
// a locked-down host cannot block it.
type ExecRunner struct {
	// Exe overrides the PowerShell binary. The default is powershell.exe
	// (Windows PowerShell 5.1, where the Hyper-V module lives), else pwsh.
	Exe string
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, script string) ([]byte, error) {
	exe := r.Exe
	if exe == "" {
		var err error
		if exe, err = findPowerShell(); err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", //nolint:gosec // fixed binary, script is built by this package
		"-EncodedCommand", encodedBootstrap)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(script), &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, &ScriptError{Message: msg}
	}
	return stdout.Bytes(), nil
}

func findPowerShell() (string, error) {
	for _, name := range []string{"powershell.exe", "pwsh"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("powershell.exe not found on PATH; the Hyper-V driver needs Windows PowerShell")
}

// ScriptError is a failure reported by a PowerShell script.
type ScriptError struct{ Message string }

func (e *ScriptError) Error() string {
	msg := "hyper-v: " + e.Message
	if dir := refusedFolder(e.Message); dir != "" {
		msg += "\nHyper-V runs as SYSTEM and could not use " + dir + ", so that folder's permissions are the likely cause, not your rights:" +
			" give SYSTEM full control of backroom's state folder (BACKROOM_HOME, else %AppData%\\backroom)," +
			` for example with icacls "<folder>" /grant "*S-1-5-18:(OI)(CI)F", or set BACKROOM_HOME to a folder that grants it`
	} else if isPermission(e.Message) {
		msg += "\nrun backroom as Administrator or add your user to the Hyper-V Administrators group (then sign out and in)"
	}
	return msg
}

// quotedPath matches a Windows path in single quotes, as Hyper-V names a file
// or folder in its messages.
var quotedPath = regexp.MustCompile(`'([A-Za-z]:\\[^']*|\\\\[^']+)'`)

// refusedFolder returns the path Hyper-V names before "Access is denied", or ""
// when the message names none. Hyper-V checks the caller's rights before it
// touches a file, so a refused path means its service, which runs as SYSTEM,
// could not use that folder: telling an Administrator to become one would be
// wrong. Seen when BACKROOM_HOME was in a folder that granted only the user:
// "Failed to change Smart Paging store for virtual machine 'backroom-x' to
// 'C:\...\hv\backroom-x':Access is denied. (0x80070005)".
func refusedFolder(msg string) string {
	i := strings.Index(strings.ToLower(msg), "access is denied")
	if i < 0 {
		return ""
	}
	m := quotedPath.FindAllStringSubmatch(msg[:i], -1)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1][1]
}

func isPermission(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "required permission") || strings.Contains(m, "access is denied") ||
		strings.Contains(m, "authorization")
}

// wrap makes a script fail cleanly: errors become one plain line on stderr
// (without it -EncodedCommand reports them as CLIXML) and a non-zero exit.
func wrap(script string) string {
	return "$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'\n" +
		"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8\n" +
		"try {\n" + script + "\n} catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }\n"
}

// encodedBootstrap is the -EncodedCommand of every run. It reads the script
// from standard input as UTF-8, bypassing the console's code page, and
// dot-sources it, so the script runs in wrap's scope and under its catch, which
// also reports a script that does not parse. It sets no variable a script could
// collide with.
var encodedBootstrap = encodeCommand(wrap(". ([scriptblock]::Create((New-Object IO.StreamReader([Console]::OpenStandardInput(), (New-Object Text.UTF8Encoding $false))).ReadToEnd()))"))

// encodeCommand is the base64 of the script as UTF-16LE, which is what
// powershell -EncodedCommand expects.
func encodeCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// quote returns s as a PowerShell single-quoted string literal. PowerShell
// treats the typographic single quotes as quote characters too, so each is
// doubled the same way as the ASCII one.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		b.WriteRune(r)
		switch r {
		case '\'', '‘', '’', '‚', '‛':
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// PowerShell is the Hyper-V control surface, built on the Hyper-V cmdlets.
type PowerShell struct{ Runner Runner }

// VMSpec is what New-VM needs.
type VMSpec struct {
	// Name is the backroom name; the Hyper-V name is HostName(Name).
	Name string
	// Dir holds the VM's configuration files.
	Dir         string
	DiskPath    string
	CPUs        int
	MemoryBytes uint64
	// Switch is the virtual switch to connect. Empty means the "Default Switch"
	// when the host has one, else no network.
	Switch string
	// NoNetwork leaves the VM with no network adapter at all.
	NoNetwork bool
	// Width and Height set the video resolution; zero keeps Hyper-V's default.
	Width, Height int
}

// DiskSpec describes one VHDX to create.
type DiskSpec struct {
	Path string
	// Parent makes it a differencing disk over this VHDX. Without a parent a
	// dynamic disk of SizeBytes is created.
	Parent    string
	SizeBytes uint64
}

// CreateVM defines a generation 2 VM with its COM1 on the named pipe. It
// removes the half-made VM when a later step fails.
func (p PowerShell) CreateVM(ctx context.Context, s VMSpec) error {
	n := quote(HostName(s.Name))
	script := fmt.Sprintf(`$sw = %s
if (-not $sw -and (Get-VMSwitch -Name 'Default Switch' -ErrorAction SilentlyContinue)) { $sw = 'Default Switch' }
$p = @{ Name = %s; Generation = 2; MemoryStartupBytes = [uint64]%d; VHDPath = %s; Path = %s }
if ($sw) { $p.SwitchName = $sw }
New-VM @p | Out-Null
try {
  Set-VM -Name %s -ProcessorCount %d -StaticMemory -CheckpointType Disabled -AutomaticStopAction TurnOff
  Set-VMFirmware -VMName %s -EnableSecureBoot Off
  Set-VMComPort -VMName %s -Number 1 -Path %s%s%s
} catch {
  Remove-VM -Name %s -Force -ErrorAction SilentlyContinue
  throw
}`, quote(s.Switch), n, s.MemoryBytes, quote(s.DiskPath), quote(s.Dir), n, s.CPUs, n, n, quote(PipePath(s.Name)), dropNICs(s, n), setVideo(s, n), n)
	_, err := p.Runner.Run(ctx, script)
	return err
}

// setVideo is the script line that sets a fixed video resolution when the spec
// asks for one.
func setVideo(s VMSpec, quotedName string) string {
	if s.Width <= 0 || s.Height <= 0 {
		return ""
	}
	return fmt.Sprintf("\n  Set-VMVideo -VMName %s -HorizontalResolution %d -VerticalResolution %d -ResolutionType Single", quotedName, s.Width, s.Height)
}

// dropNICs is the script line that removes every network adapter when the spec
// asks for no network. The agent talks over COM1, so the guest does not need one.
func dropNICs(s VMSpec, quotedName string) string {
	if !s.NoNetwork {
		return ""
	}
	return "\n  Get-VMNetworkAdapter -VMName " + quotedName + " | Remove-VMNetworkAdapter"
}

// NewDisk creates a VHDX, a differencing disk when spec.Parent is set.
func (p PowerShell) NewDisk(ctx context.Context, d DiskSpec) error {
	var script string
	if d.Parent != "" {
		script = fmt.Sprintf("New-VHD -Path %s -ParentPath %s -Differencing | Out-Null", quote(d.Path), quote(d.Parent))
	} else {
		script = fmt.Sprintf("New-VHD -Path %s -SizeBytes ([uint64]%d) -Dynamic | Out-Null", quote(d.Path), d.SizeBytes)
	}
	_, err := p.Runner.Run(ctx, script)
	return err
}

// DiskSize is the virtual size in bytes of a VHDX.
func (p PowerShell) DiskSize(ctx context.Context, path string) (uint64, error) {
	out, err := p.Runner.Run(ctx, fmt.Sprintf("(Get-VHD -Path %s).Size", quote(path)))
	if err != nil {
		return 0, err
	}
	var n uint64
	if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n); err != nil {
		return 0, fmt.Errorf("hyper-v: unexpected disk size output %q", strings.TrimSpace(string(out)))
	}
	return n, nil
}

// StartVM powers the VM on.
func (p PowerShell) StartVM(ctx context.Context, name string) error {
	_, err := p.Runner.Run(ctx, fmt.Sprintf("Start-VM -Name %s", quote(HostName(name))))
	return err
}

// StartVMWithReplacementDisk restores the per-VM disk access that New-VM
// grants on the original file. Replacing the file keeps its path, not its ACL.
func (p PowerShell) StartVMWithReplacementDisk(ctx context.Context, name, path string) error {
	script := fmt.Sprintf(`$vm = Get-VM -Name %s
$disk = %s
if ($vm.State -eq 'Off') {
  $sid = [Security.Principal.NTAccount]::new('NT VIRTUAL MACHINE', $vm.Id.ToString()).Translate([Security.Principal.SecurityIdentifier])
  $rights = [Security.AccessControl.FileSystemRights]'Read, Write, Synchronize'
  $acl = Get-Acl -LiteralPath $disk
  $granted = 0
  foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
    if ($rule.IdentityReference.Value -eq $sid.Value -and $rule.AccessControlType -eq 'Allow') {
      $granted = $granted -bor $rule.FileSystemRights
    }
  }
  if (($granted -band $rights) -ne $rights) {
    $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid, $rights, 'Allow'))
    Set-Acl -LiteralPath $disk -AclObject $acl
  }
}
Start-VM -VM $vm`, quote(HostName(name)), quote(path))
	_, err := p.Runner.Run(ctx, script)
	return err
}

const turnOff = `$v = Get-VM -Name %s -ErrorAction SilentlyContinue
if ($v -and $v.State -ne 'Off') { Stop-VM -Name %s -TurnOff -Force }
`

// StopVM turns the VM off immediately, like pulling the plug. It is not an
// error if the VM is already off or gone.
func (p PowerShell) StopVM(ctx context.Context, name string) error {
	n := quote(HostName(name))
	_, err := p.Runner.Run(ctx, fmt.Sprintf(turnOff, n, n))
	return err
}

// PauseVM suspends a running VM with Suspend-VM: the vCPUs stop and the host
// keeps the guest's memory. ResumeVM continues it. Both fail when the VM is not
// in the state the cmdlet needs, which the caller checks first.
func (p PowerShell) PauseVM(ctx context.Context, name string) error {
	_, err := p.Runner.Run(ctx, fmt.Sprintf("Suspend-VM -Name %s", quote(HostName(name))))
	return err
}

// ResumeVM continues a VM that PauseVM suspended.
func (p PowerShell) ResumeVM(ctx context.Context, name string) error {
	_, err := p.Runner.Run(ctx, fmt.Sprintf("Resume-VM -Name %s", quote(HostName(name))))
	return err
}

// SaveVM writes the memory and device state of a running or paused VM to disk
// with Save-VM and leaves it in Hyper-V's Saved state, from which StartVM
// restores it where it left off.
func (p PowerShell) SaveVM(ctx context.Context, name string) error {
	_, err := p.Runner.Run(ctx, fmt.Sprintf("Save-VM -Name %s", quote(HostName(name))))
	return err
}

const discardSaved = `$v = Get-VM -Name %s -ErrorAction SilentlyContinue
if ($v -and $v.State -eq 'Saved') { Remove-VMSavedState -VMName %s }
`

// DiscardSavedState deletes the saved state of a VM in the Saved state, which
// leaves it Off. It is not an error if the VM has none or is gone.
func (p PowerShell) DiscardSavedState(ctx context.Context, name string) error {
	n := quote(HostName(name))
	_, err := p.Runner.Run(ctx, fmt.Sprintf(discardSaved, n, n))
	return err
}

// ShutdownVM asks the guest OS to shut down through the Hyper-V shutdown
// integration service and returns once the VM is off. It fails when the guest
// has no such service; callers bound it with ctx and follow up with StopVM.
func (p PowerShell) ShutdownVM(ctx context.Context, name string) error {
	n := quote(HostName(name))
	_, err := p.Runner.Run(ctx, fmt.Sprintf(`$v = Get-VM -Name %s -ErrorAction SilentlyContinue
if ($v -and $v.State -ne 'Off') { Stop-VM -Name %s -Force }
`, n, n))
	return err
}

// RemoveVM turns the VM off and deletes its definition. The disk files stay.
func (p PowerShell) RemoveVM(ctx context.Context, name string) error {
	n := quote(HostName(name))
	script := fmt.Sprintf(turnOff, n, n) + fmt.Sprintf("if ($v) { Remove-VM -Name %s -Force }", n)
	_, err := p.Runner.Run(ctx, script)
	return err
}

// VMStates returns the Hyper-V state ("Running", "Off", ...) of every backroom
// VM, keyed by backroom name, in one PowerShell run. A VM removed while it runs
// is left out, as if the query had run after the removal.
func (p PowerShell) VMStates(ctx context.Context) (map[string]string, error) {
	out, err := p.Runner.Run(ctx, fmt.Sprintf(vmStatesScript, quote(Prefix+"*")))
	if err != nil {
		return nil, err
	}
	return parseStates(out)
}

// vmStatesScript lists the backroom VMs with their states. Get-VM takes the
// names of every VM in one call and then reads each matching VM on its own, so
// a VM another process removes in between comes back as a non-terminating
// error with the ObjectNotFound id. wrap's Stop preference made that error fail
// the whole query, so a command on one VM failed while another VM was being
// removed. Only that error is dropped: any other, such as a permission error,
// still fails the query, so no VM is reported missing because Hyper-V could not
// be asked. Reading State cannot fail the same way: PowerShell swallows a
// property getter's exception, so a VM removed after Get-VM read it comes back
// with its last known state or "", never an error. -Name keeps Get-VM from
// reading VMs that are not backroom's at all.
const vmStatesScript = `$listErrors = @()
$r = @(Get-VM -Name %s -ErrorAction SilentlyContinue -ErrorVariable listErrors | ForEach-Object { [pscustomobject]@{ name = $_.Name; state = [string]$_.State } })
foreach ($e in $listErrors) {
  if ($e.CategoryInfo.Category -ne 'ObjectNotFound' -or $e.FullyQualifiedErrorId -notlike 'ObjectNotFound,*') { throw $e }
}
ConvertTo-Json -InputObject $r -Compress`

func parseStates(out []byte) (map[string]string, error) {
	out = bytes.TrimSpace(out)
	states := map[string]string{}
	if len(out) == 0 {
		return states, nil
	}
	var rows []struct{ Name, State string }
	if out[0] == '{' { // a lone object, if PowerShell unrolled the array
		out = append(append([]byte{'['}, out...), ']')
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("hyper-v: parse vm list: %w", err)
	}
	for _, r := range rows {
		if n, ok := strings.CutPrefix(r.Name, Prefix); ok {
			states[n] = r.State
		}
	}
	return states, nil
}

// Thumbnail is a raw RGB565 frame of the guest display.
type Thumbnail struct {
	Width, Height int
	// Data is Width*Height little-endian RGB565 pixels.
	Data []byte
}

// thumbnailHeaderLen is the length of the header some hosts put before the
// pixels of a thumbnail frame.
const thumbnailHeaderLen = 4

// Screenshot reads the guest display through the virtual system management
// service. It talks to the hypervisor, not to a console window, so nothing
// opens on the host and no focus moves. The size is the guest's current
// resolution, or 1024x768 while the guest has none yet.
func (p PowerShell) Screenshot(ctx context.Context, name string) (Thumbnail, error) {
	out, err := p.Runner.Run(ctx, fmt.Sprintf(screenshotScript, quote(HostName(name))))
	if err != nil {
		return Thumbnail{}, err
	}
	var r struct {
		Width, Height int
		Data          []byte
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return Thumbnail{}, fmt.Errorf("hyper-v: parse screenshot: %w", err)
	}
	if r.Width <= 0 || r.Height <= 0 {
		return Thumbnail{}, fmt.Errorf("hyper-v: screenshot is %d bytes for %dx%d pixels", len(r.Data), r.Width, r.Height)
	}
	// A real host returns the pixels behind a 4-byte header. Skip it without
	// interpreting it; an exact-size frame has none.
	switch pixels := r.Width * r.Height * 2; len(r.Data) {
	case pixels:
	case pixels + thumbnailHeaderLen:
		r.Data = r.Data[thumbnailHeaderLen:]
	default:
		return Thumbnail{}, fmt.Errorf("hyper-v: screenshot is %d bytes for %dx%d pixels", len(r.Data), r.Width, r.Height)
	}
	return Thumbnail{Width: r.Width, Height: r.Height, Data: r.Data}, nil
}

// The thumbnail call wants the virtual system setting data of the VM and a
// size. Msvm_VideoHead carries the current resolution of the synthetic video.
// ConvertTo-Json writes byte[] as a number array, so the bytes go out as
// base64, which encoding/json reads back into a []byte.
const screenshotScript = `$ns = 'root\virtualization\v2'
$vm = Get-CimInstance -Namespace $ns -ClassName Msvm_ComputerSystem -Filter ("ElementName='" + (%s) + "'")
if (-not $vm) { throw 'vm not found' }
$svc = Get-CimInstance -Namespace $ns -ClassName Msvm_VirtualSystemManagementService
$sd = Get-CimAssociatedInstance -InputObject $vm -Association Msvm_SettingsDefineState -ResultClassName Msvm_VirtualSystemSettingData | Select-Object -First 1
$w = 1024; $h = 768
$ctrl = Get-CimAssociatedInstance -InputObject $vm -ResultClassName Msvm_SyntheticDisplayController | Select-Object -First 1
if ($ctrl) {
  $head = Get-CimAssociatedInstance -InputObject $ctrl -ResultClassName Msvm_VideoHead | Select-Object -First 1
  if ($head -and $head.CurrentHorizontalResolution -gt 0 -and $head.CurrentVerticalResolution -gt 0) {
    $w = [int]$head.CurrentHorizontalResolution; $h = [int]$head.CurrentVerticalResolution
  }
}
$r = Invoke-CimMethod -InputObject $svc -MethodName GetVirtualSystemThumbnailImage -Arguments @{ TargetSystem = $sd; WidthPixels = [uint16]$w; HeightPixels = [uint16]$h }
if ($r.ReturnValue -ne 0 -or -not $r.ImageData) { throw ('no image from the video console (return value ' + $r.ReturnValue + '); is the vm running?') }
ConvertTo-Json -Compress -InputObject ([pscustomobject]@{ Width = $w; Height = $h; Data = [Convert]::ToBase64String([byte[]]$r.ImageData) })`
