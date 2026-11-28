<#
.SYNOPSIS
Fails the Packer build if the image is missing something the runner needs.

.DESCRIPTION
This checks the image contents, not nested virtualization. Whether Hyper-V can
actually start VMs is answered by Test-NestedHyperV.ps1.
#>
[CmdletBinding()]
param(
    [bool]$ExpectHyperV = $true,
    [string]$RunnerUser = 'runner'
)

$ErrorActionPreference = 'Stop'
$failures = New-Object System.Collections.Generic.List[string]

function Assert-That {
    param([string]$Name, [bool]$Condition, [string]$Detail = '')
    if ($Condition) {
        Write-Output "ok   $Name $Detail"
    } else {
        Write-Output "FAIL $Name $Detail"
        $failures.Add($Name)
    }
}

$machinePath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
$env:Path = "$machinePath;$env:Path"

Assert-That 'git on PATH' ([bool](Get-Command git -ErrorAction SilentlyContinue)) ((& git --version 2>&1) -join ' ')
Assert-That 'go on PATH' ([bool](Get-Command go -ErrorAction SilentlyContinue)) ((& go version 2>&1) -join ' ')
Assert-That 'runner present' (Test-Path 'C:\actions-runner\run.cmd')
Assert-That 'runner not registered' (-not (Test-Path 'C:\actions-runner\.runner')) '(no registration is baked in)'
Assert-That 'runner account exists' ([bool](Get-LocalUser -Name $RunnerUser -ErrorAction SilentlyContinue))
Assert-That 'runner account not admin' (-not (Get-LocalGroupMember -Group 'Administrators' -ErrorAction SilentlyContinue | Where-Object { $_.Name -like "*\$RunnerUser" }))
Assert-That 'guest agent service' ([bool](Get-Service -Name QEMU-GA -ErrorAction SilentlyContinue))

if ($ExpectHyperV) {
    $feature = Get-WindowsFeature -Name Hyper-V
    Assert-That 'Hyper-V role installed' ($feature.InstallState -eq 'Installed') "($($feature.InstallState))"
    Assert-That 'vmms service present' ([bool](Get-Service -Name vmms -ErrorAction SilentlyContinue))
    $hvGroup = ([Security.Principal.SecurityIdentifier]'S-1-5-32-578').Translate([Security.Principal.NTAccount]).Value.Split('\')[-1]
    Assert-That 'runner in Hyper-V Administrators' ([bool](Get-LocalGroupMember -Group $hvGroup -ErrorAction SilentlyContinue | Where-Object { $_.Name -like "*\$RunnerUser" })) "($hvGroup)"
}

if ($failures.Count -gt 0) {
    throw ("Image checks failed: " + ($failures -join ', '))
}
Write-Output 'Image checks passed.'
