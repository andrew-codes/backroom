# Packer's shutdown_command. Packer sends it over WinRM, so WinRM and the build
# account must still work when it arrives. This script therefore only schedules
# the lockdown (Lock-BuildAccess.ps1, as a SYSTEM task that outlives this WinRM
# shell) and starts it, then returns so Packer gets its exit code. It does not
# shut down itself: Lock-BuildAccess.ps1 does that only after the lockdown
# succeeded. Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'

$lock = 'C:\backroom\Lock-BuildAccess.ps1'
$action = New-ScheduledTaskAction -Execute 'powershell.exe' `
    -Argument "-NoProfile -ExecutionPolicy Bypass -File $lock -DelaySeconds 15"
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
Register-ScheduledTask -TaskName 'BackroomLockBuildAccess' -Action $action -Principal $principal -Force | Out-Null
Start-ScheduledTask -TaskName 'BackroomLockBuildAccess'
