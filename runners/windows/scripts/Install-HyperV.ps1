<#
.SYNOPSIS
Installs the Hyper-V role and lets the runner account manage VMs.

.DESCRIPTION
The role needs a restart. Packer runs a windows-restart provisioner after this
script. If the guest does not expose virtualization extensions, the install
fails here with Microsoft's own message, which is a useful first signal that
Proxmox nested virtualization is not enabled yet.
#>
[CmdletBinding()]
param(
    [bool]$Enable = $true,
    [string]$RunnerUser = 'runner'
)

$ErrorActionPreference = 'Stop'

if (-not $Enable) {
    Write-Output 'Hyper-V role skipped (enable_hyperv = false).'
    return
}

$result = Install-WindowsFeature -Name Hyper-V -IncludeManagementTools
Write-Output ("Install-WindowsFeature: Success={0} RestartNeeded={1} ExitCode={2}" -f $result.Success, $result.RestartNeeded, $result.ExitCode)
if (-not $result.Success) {
    throw 'Hyper-V role installation failed. Check that Proxmox exposes virtualization extensions to this VM (docs/runners/windows.md).'
}

# Local admin rights are not needed to run Hyper-V VMs when the account is in this group.
# The group is created by the role; its well-known SID is S-1-5-32-578.
$sid = [Security.Principal.SecurityIdentifier]'S-1-5-32-578'
$group = (New-Object Security.Principal.NTAccount(($sid.Translate([Security.Principal.NTAccount])).Value)).Value
$groupName = $group.Split('\')[-1]
try {
    Add-LocalGroupMember -Group $groupName -Member $RunnerUser
    Write-Output "Added $RunnerUser to '$groupName'."
} catch [Microsoft.PowerShell.Commands.MemberExistsException] {
    Write-Output "$RunnerUser is already in '$groupName'."
}
