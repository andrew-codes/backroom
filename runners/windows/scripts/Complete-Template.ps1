<#
.SYNOPSIS
Last provisioner of the Packer build: arm the first-boot lockdown and clean up.

.DESCRIPTION
Packer cannot close its own WinRM connection while it is still using it, so the
lockdown is deferred. This script registers a startup task (SYSTEM) that runs
Lock-Clone.ps1 on the first boot after the template is cloned, then removes
itself. Packer stops the template VM through the Proxmox API afterwards.

-KeepAdministrator is for the single long-lived probe VM, where you want to keep
logging in as Administrator.
#>
[CmdletBinding()]
param(
    [switch]$KeepAdministrator
)

$ErrorActionPreference = 'Stop'

$arguments = '-NoProfile -ExecutionPolicy Bypass -File C:\backroom\Lock-Clone.ps1'
if ($KeepAdministrator) {
    $arguments += ' -KeepAdministrator'
}

$action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument $arguments
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
Register-ScheduledTask -TaskName 'backroom-first-boot-lockdown' -Action $action -Trigger $trigger -Principal $principal -Force | Out-Null

Remove-Item -Path 'C:\Windows\Temp\bootstrap.log' -Force -ErrorAction SilentlyContinue
Write-Output 'Complete-Template done: first-boot lockdown task registered.'
