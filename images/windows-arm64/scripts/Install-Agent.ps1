# Installs the backroom guest agent and starts it at every boot as SYSTEM.
# The agent is a console program, not a Windows service, so a scheduled task
# runs it. Compatible with Windows PowerShell 5.1.
#
# -Channel picks how the agent reaches the host:
#   virtio (default)  the virtio-serial port org.backroom.agent.0 of the qemu
#                     driver (needs the vioserial driver from virtio-win)
#   com1              COM1, which Proxmox (serial0), libvirt and Hyper-V give a
#                     Windows amd64 guest; needs no driver
param(
    [Parameter(Mandatory = $true)][string]$AgentPath,
    [ValidateSet('virtio', 'com1')][string]$Channel = 'virtio'
)
$ErrorActionPreference = 'Stop'

$dest = 'C:\backroom'
New-Item -ItemType Directory -Force -Path $dest | Out-Null
Copy-Item -Path $AgentPath -Destination (Join-Path $dest 'backroom-agent.exe') -Force
Copy-Item -Path (Join-Path $PSScriptRoot '*.ps1') -Destination $dest -Force

# The qemu driver's agent channel is a virtio-serial port; the remote drivers use COM1.
$agentArgs = if ($Channel -eq 'com1') { '-dev \\.\COM1 -log C:\backroom\agent.log' } else { '-dev \\.\Global\org.backroom.agent.0 -log C:\backroom\agent.log' }
$action = New-ScheduledTaskAction -Execute (Join-Path $dest 'backroom-agent.exe') -Argument $agentArgs
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
Register-ScheduledTask -TaskName 'BackroomAgent' -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
