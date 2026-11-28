# Installs the backroom guest agent and starts it at every boot as SYSTEM.
# The agent is a console program, not a Windows service, so a scheduled task
# runs it. Compatible with Windows PowerShell 5.1.
param([Parameter(Mandatory = $true)][string]$AgentPath)
$ErrorActionPreference = 'Stop'

$dest = 'C:\backroom'
New-Item -ItemType Directory -Force -Path $dest | Out-Null
Copy-Item -Path $AgentPath -Destination (Join-Path $dest 'backroom-agent.exe') -Force
Copy-Item -Path (Join-Path $PSScriptRoot '*.ps1') -Destination $dest -Force

# The QEMU guest agent channel is a virtio-serial port, not COM1 (the default).
$action = New-ScheduledTaskAction -Execute (Join-Path $dest 'backroom-agent.exe') -Argument '-dev \\.\Global\org.backroom.agent.0'
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
Register-ScheduledTask -TaskName 'BackroomAgent' -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
