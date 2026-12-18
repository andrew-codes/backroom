<#
.SYNOPSIS
Drives a real Hyper-V guest through backroom on a Windows host and reports PASS or FAIL for each step.

.DESCRIPTION
Run it from an elevated Windows PowerShell on a machine with the Hyper-V role, with a
backroom.exe and an image bundle that has a VHDX disk (docs/images/verification-runbook.md).
It imports the bundle into a throwaway BACKROOM_HOME, defines one guest, and runs up, status,
ls, exec (output, exit code, a second command), cp both ways (a 1 KB and a 200 KB file, compared byte for byte), screenshot, and down, then checks that no
backroom-* VM or file is left. -Snapshots adds snapshot, restore and branch. Every backroom
call has a timeout, so a hung exec fails the step instead of hanging the script.

Exit 0: every step passed. Exit 1: a step failed (the guest is still removed unless -Keep).
Exit 2: bad usage or a missing prerequisite. Nothing here fakes Hyper-V: the result is the
proof that a guest booted and answered exec.

.PARAMETER Backroom
Path to backroom.exe.

.PARAMETER Image
Path to the image bundle (.tar.gz) built for the hyperv backend.

.PARAMETER Guest
The guest OS of the image: windows or linux. It picks the commands exec runs.

.PARAMETER Memory
Guest memory, for example 4GiB. A Windows 11 guest wants 4GiB or more.

.PARAMETER Disk
Guest disk. It must not be larger than the image's base disk (a Hyper-V differencing disk cannot grow).

.PARAMETER Cpus
Guest CPUs.

.PARAMETER BootTimeout
How long `up` waits for the agent, as a Go duration (BACKROOM_BOOT_TIMEOUT). Default 15m.

.PARAMETER StepTimeoutSeconds
How long any other backroom call may take before the step fails. Default 120.

.PARAMETER CpTimeoutSeconds
How long each cp may take. COM1 carries well under 1 KB/s here, so the 200 KB file needs minutes in each direction. Default 1800.

.PARAMETER Snapshots
Also run snapshot create, branch, restore and teardown of the branch (not run against a live host before).

.PARAMETER Trace
Set BACKROOM_DEBUG_AGENT=1 and keep each call's stderr in the log directory, for a hung exec.

.PARAMETER LogDir
Where the per-step output is written. Default: a new folder under the temp directory.

.PARAMETER Keep
Leave the guest and the throwaway home in place after the run.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$Backroom,
    [Parameter(Mandatory = $true)][string]$Image,
    [ValidateSet('windows', 'linux')][string]$Guest = 'windows',
    [string]$Memory = '4GiB',
    [string]$Disk = '',
    [int]$Cpus = 2,
    [string]$BootTimeout = '15m',
    [int]$StepTimeoutSeconds = 120,
    [int]$CpTimeoutSeconds = 1800,
    [switch]$Snapshots,
    [switch]$Trace,
    [string]$LogDir = '',
    [switch]$Keep
)

$ErrorActionPreference = 'Stop'

function Stop-Usage([string]$Message) {
    [Console]::Error.WriteLine($Message)
    exit 2
}

if (-not (Test-Path -LiteralPath $Backroom -PathType Leaf)) { Stop-Usage "no backroom binary at $Backroom (build it: go build -o backroom.exe ./cmd/backroom)" }
if (-not (Test-Path -LiteralPath $Image -PathType Leaf)) { Stop-Usage "no image bundle at $Image" }
$Backroom = (Resolve-Path -LiteralPath $Backroom).Path
$Image = (Resolve-Path -LiteralPath $Image).Path

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$isAdmin = (New-Object Security.Principal.WindowsPrincipal $identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $isAdmin) { Stop-Usage 'run this from an elevated PowerShell (Run as administrator)' }
try { Get-VM | Out-Null } catch { Stop-Usage "Hyper-V is not usable here: $($_.Exception.Message)" }

if ($Disk -eq '') { $Disk = if ($Guest -eq 'windows') { '64GiB' } else { '4GiB' } }
if ($LogDir -eq '') { $LogDir = Join-Path ([IO.Path]::GetTempPath()) ('verify-hyperv-' + (Get-Date -Format 'yyyyMMdd-HHmmss')) }
New-Item -ItemType Directory -Force -Path $LogDir | Out-Null

$work = Join-Path ([IO.Path]::GetTempPath()) ('bkhv' + [Guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Force -Path $work | Out-Null
$name = 'bkv' + (Get-Random -Maximum 99999)
$branchName = "$name-b"
$config = Join-Path $work 'backroom.yaml'
Set-Content -LiteralPath $config -Encoding ASCII -Value @"
version: 1
name: $name
backend: hyperv
image:
  name: hvverify
  tag: "1"
resources:
  cpus: $Cpus
  memory: $Memory
  disk: $Disk
"@

$env:BACKROOM_HOME = Join-Path $work 'home'
$env:BACKROOM_BOOT_TIMEOUT = $BootTimeout
if ($Trace) { $env:BACKROOM_DEBUG_AGENT = '1' }

$script:fails = 0
$script:step = 0

function Join-Arguments([string[]]$Items) {
    ($Items | ForEach-Object {
            if ($_ -match '[\s"]' -or $_ -eq '') { '"' + ($_ -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"' } else { $_ }
        }) -join ' '
}

# Runs backroom with a timeout. Returns an object with ExitCode (-1 on timeout), Out and Err.
function Invoke-Backroom([string[]]$Arguments, [int]$TimeoutSeconds = $StepTimeoutSeconds) {
    $psi = New-Object Diagnostics.ProcessStartInfo
    $psi.FileName = $Backroom
    $psi.Arguments = Join-Arguments (@('-c', $config) + $Arguments)
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.CreateNoWindow = $true
    $proc = New-Object Diagnostics.Process
    $proc.StartInfo = $psi
    $null = $proc.Start()
    $outTask = $proc.StandardOutput.ReadToEndAsync()
    $errTask = $proc.StandardError.ReadToEndAsync()
    $timedOut = $false
    if (-not $proc.WaitForExit($TimeoutSeconds * 1000)) {
        $timedOut = $true
        try { $proc.Kill() } catch { Write-Verbose "kill: $_" }
        $null = $proc.WaitForExit(10000)
    }
    $outText = ''
    $errText = ''
    if ($outTask.Wait(5000)) { $outText = $outTask.Result }
    if ($errTask.Wait(5000)) { $errText = $errTask.Result }
    [pscustomobject]@{
        ExitCode = $(if ($timedOut) { -1 } else { $proc.ExitCode })
        TimedOut = $timedOut
        Out      = $outText
        Err      = $errText
    }
}

function Save-Log([string]$Label, $Result) {
    $script:step++
    $file = Join-Path $LogDir ('{0:00}-{1}.txt' -f $script:step, ($Label -replace '[^A-Za-z0-9]+', '-'))
    $text = "exit: $($Result.ExitCode)`r`ntimed out: $($Result.TimedOut)`r`n--- stdout ---`r`n$($Result.Out)`r`n--- stderr ---`r`n$($Result.Err)"
    Set-Content -LiteralPath $file -Value $text -Encoding UTF8
    $file
}

# Go duration (15m, 90s, 1h) to seconds.
function ConvertTo-Seconds([string]$Duration) {
    if ($Duration -notmatch '^(\d+)([smh])$') { Stop-Usage "BootTimeout must look like 90s, 15m or 1h, got $Duration" }
    $n = [int]$Matches[1]
    switch ($Matches[2]) { 's' { $n } 'm' { $n * 60 } 'h' { $n * 3600 } }
}

function Write-Pass([string]$Label) { Write-Host "PASS  $Label" }
function Write-Fail([string]$Label, [string]$Why) {
    $script:fails++
    Write-Host "FAIL  $Label - $Why"
}

# Runs one step: backroom $Arguments must exit $WantExit, and $Check (optional) must accept the stdout.
function Test-Step([string]$Label, [string[]]$Arguments, [int]$WantExit = 0, [scriptblock]$Check = $null, [int]$TimeoutSeconds = $StepTimeoutSeconds) {
    $r = Invoke-Backroom $Arguments $TimeoutSeconds
    $log = Save-Log $Label $r
    if ($r.TimedOut) { Write-Fail $Label "no answer after $TimeoutSeconds seconds (log: $log)"; return $r }
    if ($r.ExitCode -ne $WantExit) { Write-Fail $Label "exit $($r.ExitCode), want $WantExit (log: $log)"; return $r }
    if ($Check -and -not (& $Check $r.Out)) { Write-Fail $Label "unexpected output (log: $log)"; return $r }
    Write-Pass $Label
    return $r
}

function Remove-Everything {
    if ($Keep) { Write-Host "kept: guest $name, home $env:BACKROOM_HOME, logs $LogDir"; return }
    foreach ($n in @($branchName, $name)) {
        $null = Invoke-Backroom @('down', $n) 180
    }
    Remove-Item -Recurse -Force -LiteralPath $work -ErrorAction SilentlyContinue
}

$ok = $false
try {
    Write-Host "verify-hyperv: guest=$Guest image=$Image logs=$LogDir"
    $null = Test-Step 'version' @('version')

    $null = Test-Step 'image import' @('image', 'import', $Image, 'hvverify:1') 0 $null 900

    $up = Test-Step 'up' @('up', '--wait') 0 $null ((ConvertTo-Seconds $BootTimeout) + 120)
    if ($up.ExitCode -eq 0) {
        $null = Test-Step 'status is running' @('-o', 'json', 'status', $name) 0 { param($o) $o -match '"running"' }
        $null = Test-Step 'ls lists the guest' @('ls') 0 { param($o) $o -match [regex]::Escape($name) }

        if ($Guest -eq 'windows') {
            $null = Test-Step 'exec prints output' @('exec', $name, '--', 'cmd', '/c', 'echo', 'hello-hyperv') 0 { param($o) $o -match 'hello-hyperv' }
            $null = Test-Step 'exec returns the exit code' @('exec', $name, '--', 'cmd', '/c', 'exit', '7') 7
            $null = Test-Step 'exec runs PowerShell' @('exec', $name, '--', 'powershell', '-NoProfile', '-Command', 'Write-Output ((Get-CimInstance Win32_OperatingSystem).Caption)') 0 { param($o) $o -match 'Windows' }
        } else {
            $null = Test-Step 'exec prints output' @('exec', $name, '--', 'sh', '-c', 'echo hello-hyperv') 0 { param($o) $o -match 'hello-hyperv' }
            $null = Test-Step 'exec returns the exit code' @('exec', $name, '--', 'sh', '-c', 'exit 7') 7
            $null = Test-Step 'exec reports the kernel' @('exec', $name, '--', 'uname', '-sm') 0 { param($o) $o -match 'Linux x86_64' }
        }

        # cp both ways: a 1 KB and a 200 KB file go to the guest and come back, and the
        # bytes that return must equal the bytes that left. The 200 KB file spans many put
        # chunks (every Hyper-V guest takes small ones, decision 0049).
        $guestDir = if ($Guest -eq 'windows') { 'C:\Windows\Temp\' } else { '/tmp/' }
        foreach ($size in @(1KB, 200KB)) {
            $label = "$($size / 1KB)kb"
            $src = Join-Path $work "cp-$label.bin"
            $back = Join-Path $work "cp-$label.back"
            $guestFile = "${guestDir}cp-$label.bin"
            $bytes = New-Object byte[] $size
            (New-Object Random 42).NextBytes($bytes)
            [IO.File]::WriteAllBytes($src, $bytes)
            $sw = [Diagnostics.Stopwatch]::StartNew()
            $put = Test-Step "cp $label to the guest" @('cp', $src, "${name}:$guestFile") 0 $null $CpTimeoutSeconds
            $putSeconds = $sw.Elapsed.TotalSeconds
            $sw.Restart()
            $get = Test-Step "cp $label from the guest" @('cp', "${name}:$guestFile", $back) 0 $null $CpTimeoutSeconds
            $getSeconds = $sw.Elapsed.TotalSeconds
            if ($put.ExitCode -eq 0 -and $get.ExitCode -eq 0) {
                $same = (Test-Path -LiteralPath $back) -and ((Get-FileHash -Algorithm SHA256 -LiteralPath $src).Hash -eq (Get-FileHash -Algorithm SHA256 -LiteralPath $back).Hash)
                if ($same) {
                    Write-Pass ('cp {0} comes back byte for byte (to guest {1:N1} s, from guest {2:N1} s, {3:N1} KB/s up)' -f $label, $putSeconds, $getSeconds, ($size / 1KB / [Math]::Max($putSeconds, 0.001)))
                } else {
                    Write-Fail "cp $label comes back byte for byte" "$back is missing or differs from $src"
                }
            }
        }

        $png = Join-Path $LogDir 'screenshot.png'
        $shot = Test-Step 'screenshot' @('screenshot', $name, '--file', $png)
        if ($shot.ExitCode -eq 0) {
            $bytes = if (Test-Path -LiteralPath $png) { [IO.File]::ReadAllBytes($png) } else { @() }
            if ($bytes.Length -gt 8 -and $bytes[0] -eq 0x89 -and $bytes[1] -eq 0x50 -and $bytes[2] -eq 0x4E -and $bytes[3] -eq 0x47) {
                Write-Pass "screenshot is a PNG ($($bytes.Length) bytes, saved to $png)"
            } else {
                Write-Fail 'screenshot is a PNG' "$png is missing or not a PNG"
            }
        }

        if ($Snapshots) {
            $null = Test-Step 'exec writes a marker' @('exec', $name, '--', $(if ($Guest -eq 'windows') { 'cmd' } else { 'sh' }), $(if ($Guest -eq 'windows') { '/c' } else { '-c' }), $(if ($Guest -eq 'windows') { 'echo before> C:\marker.txt' } else { 'echo before > /tmp/marker; sync' }))
            $null = Test-Step 'snapshot create --stop' @('snapshot', 'create', 's1', $name, '--stop') 0 $null 600
            $null = Test-Step 'branch --stop' @('branch', $branchName, $name, '--stop') 0 $null 600
            $null = Test-Step 'up the branch' @('up', $branchName) 0 $null 1500
            $null = Test-Step 'restore --stop' @('restore', 's1', $name, '--stop') 0 $null 600
            $null = Test-Step 'up after restore' @('up', '--wait') 0 $null 1500
        }
    }

    $null = Test-Step 'down' @('down', $name) 0 $null 300
    if ($Snapshots) { $null = Test-Step 'down the branch' @('down', $branchName) 0 $null 300 }

    $left = @(Get-VM | Where-Object { $_.Name -like 'backroom-*' -and ($_.Name -eq "backroom-$name" -or $_.Name -eq "backroom-$branchName") })
    if ($left.Count -eq 0) { Write-Pass 'no VM left in Hyper-V' } else { Write-Fail 'no VM left in Hyper-V' ('still there: ' + (($left | ForEach-Object { $_.Name }) -join ', ')) }
    $vmDir = Join-Path $env:BACKROOM_HOME 'vms'
    $files = @(if (Test-Path -LiteralPath $vmDir) { Get-ChildItem -LiteralPath $vmDir -Force })
    if ($files.Count -eq 0) { Write-Pass 'no VM files left' } else { Write-Fail 'no VM files left' "$vmDir holds $($files.Count) entries" }
    $ok = $true
}
finally {
    if (-not $ok) { Write-Host 'the script stopped early; cleaning up' }
    Remove-Everything
}

if ($script:fails -eq 0) { Write-Host 'all checks passed'; exit 0 }
Write-Host "$($script:fails) check(s) failed; logs in $LogDir"
exit 1
