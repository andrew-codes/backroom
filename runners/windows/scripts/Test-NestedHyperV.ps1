<#
.SYNOPSIS
Checks whether Hyper-V really works inside this Windows guest (nested virtualization).

.DESCRIPTION
Run inside the Windows VM on Proxmox, elevated (or as a member of Hyper-V
Administrators). It prints one PASS, FAIL or WARN line per check with the
evidence behind it, then a final verdict, and exits 0 only when every required
check passed.

Checks, in order:
  1. Windows edition and build
  2. A hypervisor is visible to the guest (true on any KVM guest, so not proof Hyper-V runs;
     vmms, Get-VMHost and the test VM are the real proof)
  3. The Hyper-V role or feature is installed and hypervisorlaunchtype is Auto
  4. The vmms service is running
  5. Get-VMHost answers
  6. A tiny test VM can be created, started, stays running, and is removed
  7. (optional soak) the same start and stop cycle repeated

The test VM has no disk and no OS. Reaching the Running state with a stable
uptime proves the hypervisor can start a guest, which is all this probe needs.
It always cleans up the VM it creates, even when a check fails.

.PARAMETER Cycles
How many create/start/stop/remove cycles to run. Default 1. Use a larger value
together with -HoldSeconds for a soak test.

.PARAMETER HoldSeconds
How long each test VM must stay Running before it counts as healthy. Default 20.

.PARAMETER SkipVmTest
Only run the host checks (1 to 5). Useful before the role is installed.

.PARAMETER JsonPath
Optional path. Writes the full evidence as JSON for attaching to an issue.

.EXAMPLE
.\Test-NestedHyperV.ps1

.EXAMPLE
# Soak: 100 cycles, 30 seconds each
.\Test-NestedHyperV.ps1 -Cycles 100 -HoldSeconds 30 -JsonPath C:\backroom\probe.json
#>
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingWriteHost', '', Justification='Interactive console report with colored PASS/FAIL lines.')]
[CmdletBinding()]
param(
    [ValidateRange(1, 100000)][int]$Cycles = 1,
    [ValidateRange(5, 3600)][int]$HoldSeconds = 20,
    [switch]$SkipVmTest,
    [string]$JsonPath
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$script:Results = New-Object System.Collections.Generic.List[object]
$script:ProbeStart = Get-Date

function Add-Result {
    param(
        [Parameter(Mandatory)][string]$Name,
        [Parameter(Mandatory)][ValidateSet('PASS', 'FAIL', 'WARN')][string]$Status,
        [string]$Evidence = ''
    )
    $script:Results.Add([pscustomobject]@{ Name = $Name; Status = $Status; Evidence = $Evidence })
    $color = switch ($Status) { 'PASS' { 'Green' } 'FAIL' { 'Red' } default { 'Yellow' } }
    Write-Host ('[{0}] {1}' -f $Status, $Name) -ForegroundColor $color
    if ($Evidence) {
        foreach ($line in ($Evidence -split "`r?`n")) {
            Write-Host "       $line"
        }
    }
}

function Test-IsAdministrator {
    $principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
    $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-HyperVEventEvidence {
    # Recent Hyper-V errors often explain a failed start better than the cmdlet error.
    $logs = 'Microsoft-Windows-Hyper-V-Hypervisor-Admin', 'Microsoft-Windows-Hyper-V-VMMS-Admin', 'Microsoft-Windows-Hyper-V-Worker-Admin'
    $since = $script:ProbeStart.AddMinutes(-5)
    $lines = foreach ($log in $logs) {
        Get-WinEvent -FilterHashtable @{ LogName = $log; Level = 1, 2; StartTime = $since } -MaxEvents 5 -ErrorAction SilentlyContinue |
            ForEach-Object { '{0} {1} id={2}: {3}' -f $_.TimeCreated.ToString('s'), $log.Replace('Microsoft-Windows-Hyper-V-', ''), $_.Id, (($_.Message -split "`r?`n")[0]) }
    }
    if ($lines) { $lines -join "`n" } else { 'no recent Hyper-V error events' }
}

function Invoke-VmCycle {
    param([int]$Index, [int]$Hold)

    $name = 'bk-probe-{0}-{1}' -f $Index, ([guid]::NewGuid().ToString('N').Substring(0, 8))
    $vm = $null
    try {
        # Generation 1, no disk, no OS: the smallest VM that still needs the hypervisor.
        $vm = New-VM -Name $name -Generation 1 -MemoryStartupBytes 64MB -NoVHD -ErrorAction Stop
        Set-VMProcessor -VM $vm -Count 1
        Set-VMMemory -VM $vm -DynamicMemoryEnabled $false
        Start-VM -VM $vm -ErrorAction Stop

        $deadline = (Get-Date).AddSeconds($Hold)
        $state = $null
        while ((Get-Date) -lt $deadline) {
            Start-Sleep -Seconds 2
            $state = (Get-VM -Name $name -ErrorAction Stop).State
            if ($state -ne 'Running') {
                break
            }
        }
        $uptime = (Get-VM -Name $name -ErrorAction Stop).Uptime
        if ($state -eq 'Running') {
            Add-Result -Name "test VM cycle $Index" -Status PASS -Evidence ("{0} stayed Running for {1}s, uptime {2}" -f $name, $Hold, $uptime.ToString())
            return $true
        }
        Add-Result -Name "test VM cycle $Index" -Status FAIL -Evidence ("{0} left Running early, state={1}`n{2}" -f $name, $state, (Get-HyperVEventEvidence))
        return $false
    } catch {
        Add-Result -Name "test VM cycle $Index" -Status FAIL -Evidence ("{0}`n{1}" -f $_.Exception.Message, (Get-HyperVEventEvidence))
        return $false
    } finally {
        $leftover = Get-VM -Name $name -ErrorAction SilentlyContinue
        if ($leftover) {
            if ($leftover.State -ne 'Off') {
                Stop-VM -Name $name -TurnOff -Force -ErrorAction SilentlyContinue
            }
            Remove-VM -Name $name -Force -ErrorAction SilentlyContinue
        }
        if (Get-VM -Name $name -ErrorAction SilentlyContinue) {
            Add-Result -Name "cleanup cycle $Index" -Status WARN -Evidence "test VM $name could not be removed. Remove it manually: Remove-VM -Name $name -Force"
        }
    }
}

Write-Host '== backroom nested Hyper-V probe =='
Write-Host ('Started {0}  Host {1}  User {2}' -f $script:ProbeStart.ToString('s'), $env:COMPUTERNAME, [Environment]::UserName)

# 1. Edition and build ---------------------------------------------------------
$os = Get-CimInstance -ClassName Win32_OperatingSystem
Add-Result -Name 'Windows edition' -Status PASS -Evidence ('{0}, build {1}' -f $os.Caption, $os.BuildNumber)

if (-not (Test-IsAdministrator)) {
    Add-Result -Name 'elevated session' -Status WARN -Evidence 'Not running as administrator. Hyper-V cmdlets only work for members of Hyper-V Administrators.'
}

# 2. Hypervisor present --------------------------------------------------------
$cs = Get-CimInstance -ClassName Win32_ComputerSystem
$hypervisorPresent = [bool]$cs.HypervisorPresent
$proc = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
$cpuEvidence = 'CPU: {0}; model={1}' -f $proc.Name.Trim(), $cs.Model
if ($hypervisorPresent) {
    Add-Result -Name 'hypervisor visible to guest' -Status PASS -Evidence ("Win32_ComputerSystem.HypervisorPresent = True`n$cpuEvidence")
} else {
    Add-Result -Name 'hypervisor visible to guest' -Status FAIL -Evidence ("Win32_ComputerSystem.HypervisorPresent = False. No hypervisor is visible to the guest; check that nested virtualization is enabled on the Proxmox VM.`n$cpuEvidence")
}

# 3. Role / feature and boot setting ------------------------------------------
$featureState = 'unknown'
if (Get-Command Get-WindowsFeature -ErrorAction SilentlyContinue) {
    $feature = Get-WindowsFeature -Name Hyper-V -ErrorAction SilentlyContinue
    if ($feature) { $featureState = [string]$feature.InstallState }
} elseif (Get-Command Get-WindowsOptionalFeature -ErrorAction SilentlyContinue) {
    $feature = Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All -ErrorAction SilentlyContinue
    if ($feature) { $featureState = [string]$feature.State }
}
if ($featureState -in 'Installed', 'Enabled') {
    Add-Result -Name 'Hyper-V feature state' -Status PASS -Evidence "Hyper-V = $featureState"
} else {
    Add-Result -Name 'Hyper-V feature state' -Status FAIL -Evidence "Hyper-V = $featureState. Install it with Install-WindowsFeature Hyper-V -IncludeManagementTools, then restart."
}

$launchType = (bcdedit /enum '{current}' 2>$null | Select-String -Pattern 'hypervisorlaunchtype\s+(\S+)')
if ($launchType) {
    $value = $launchType.Matches[0].Groups[1].Value
    if ($value -eq 'Auto') {
        Add-Result -Name 'hypervisorlaunchtype' -Status PASS -Evidence "bcdedit hypervisorlaunchtype = $value"
    } else {
        Add-Result -Name 'hypervisorlaunchtype' -Status FAIL -Evidence "bcdedit hypervisorlaunchtype = $value, expected Auto. Fix: bcdedit /set hypervisorlaunchtype auto, then restart."
    }
} else {
    Add-Result -Name 'hypervisorlaunchtype' -Status WARN -Evidence 'hypervisorlaunchtype not present in bcdedit output (needs an elevated session, or the role is not installed).'
}

# 4. vmms service --------------------------------------------------------------
$vmms = Get-Service -Name vmms -ErrorAction SilentlyContinue
if ($vmms -and $vmms.Status -eq 'Running') {
    Add-Result -Name 'vmms service' -Status PASS -Evidence 'Hyper-V Virtual Machine Management service is Running'
} else {
    $status = if ($vmms) { [string]$vmms.Status } else { 'not installed' }
    Add-Result -Name 'vmms service' -Status FAIL -Evidence "vmms is $status"
}

# 5. Get-VMHost ----------------------------------------------------------------
$hostOk = $false
try {
    $vmHost = Get-VMHost -ErrorAction Stop
    $hostOk = $true
    Add-Result -Name 'Get-VMHost' -Status PASS -Evidence ('ComputerName={0} LogicalProcessorCount={1} MemoryCapacity={2:N1} GiB VirtualMachinePath={3}' -f $vmHost.ComputerName, $vmHost.LogicalProcessorCount, ($vmHost.MemoryCapacity / 1GB), $vmHost.VirtualMachinePath)
} catch {
    Add-Result -Name 'Get-VMHost' -Status FAIL -Evidence $_.Exception.Message
}

# 6 and 7. Test VM, optionally repeated ---------------------------------------
if ($SkipVmTest) {
    Add-Result -Name 'test VM' -Status WARN -Evidence 'Skipped (-SkipVmTest).'
} elseif (-not $hostOk) {
    Add-Result -Name 'test VM' -Status FAIL -Evidence 'Not attempted: Get-VMHost failed, so no VM can be created.'
} else {
    $passed = 0
    for ($i = 1; $i -le $Cycles; $i++) {
        if (Invoke-VmCycle -Index $i -Hold $HoldSeconds) {
            $passed++
        } else {
            break
        }
    }
    if ($Cycles -gt 1) {
        $status = if ($passed -eq $Cycles) { 'PASS' } else { 'FAIL' }
        Add-Result -Name 'soak summary' -Status $status -Evidence ("{0} of {1} cycles passed" -f $passed, $Cycles)
    }
}

# Verdict ----------------------------------------------------------------------
$failed = @($script:Results | Where-Object { $_.Status -eq 'FAIL' })
$warned = @($script:Results | Where-Object { $_.Status -eq 'WARN' })
Write-Host ''
if ($failed.Count -eq 0 -and $SkipVmTest) {
    Write-Host ('RESULT: PASS - host checks passed, VM test skipped, nested Hyper-V not proven ({0} warnings)' -f $warned.Count) -ForegroundColor Yellow
    $exit = 0
} elseif ($failed.Count -eq 0) {
    Write-Host ('RESULT: PASS - nested Hyper-V works ({0} warnings)' -f $warned.Count) -ForegroundColor Green
    $exit = 0
} else {
    Write-Host ('RESULT: FAIL - {0} check(s) failed: {1}' -f $failed.Count, (($failed | ForEach-Object { $_.Name }) -join ', ')) -ForegroundColor Red
    $exit = 1
}

if ($JsonPath) {
    [pscustomobject]@{
        Started  = $script:ProbeStart.ToString('s')
        Computer = $env:COMPUTERNAME
        Os       = $os.Caption
        Build    = $os.BuildNumber
        Verdict  = if ($exit -eq 0) { 'PASS' } else { 'FAIL' }
        Results  = $script:Results
    } | ConvertTo-Json -Depth 4 | Set-Content -Path $JsonPath -Encoding UTF8
    Write-Host "Evidence written to $JsonPath"
}

exit $exit
