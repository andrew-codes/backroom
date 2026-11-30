# Packer's shutdown_command. Packer sends it over WinRM, so WinRM and the build
# account must still work when it arrives. This script therefore only schedules
# the lockdown (Lock-BuildAccess.ps1, as a SYSTEM task that outlives this WinRM
# shell) and starts a delayed shutdown, then returns so Packer gets its exit
# code. The lockdown runs inside the shutdown countdown. Compatible with
# Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'

$lock = 'C:\backroom\Lock-BuildAccess.ps1'
$action = New-ScheduledTaskAction -Execute 'powershell.exe' `
    -Argument "-NoProfile -ExecutionPolicy Bypass -File $lock -DelaySeconds 15"
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
Register-ScheduledTask -TaskName 'BackroomLockBuildAccess' -Action $action -Principal $principal -Force | Out-Null
Start-ScheduledTask -TaskName 'BackroomLockBuildAccess'

# 15 seconds of delay plus the lockdown must fit well inside the countdown.
shutdown.exe /s /t 90 /f /d p:4:1 /c 'Packer shutdown'
exit $LASTEXITCODE
