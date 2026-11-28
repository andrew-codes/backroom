# First-logon bootstrap for the Packer build. Runs once from the answer ISO.
#
# 1. Installs the VirtIO drivers and the QEMU guest agent from the virtio-win ISO.
# 2. Opens WinRM (HTTP, basic auth) so Packer can provision. This is for the
#    build only; Complete-Template.ps1 closes it again before the template is
#    created.
$ErrorActionPreference = 'Stop'

$log = 'C:\Windows\Temp\bootstrap.log'
Start-Transcript -Path $log -Append | Out-Null

# The virtio-win ISO has no fixed drive letter. Find the installer by name.
$guestTools = Get-PSDrive -PSProvider FileSystem |
    ForEach-Object { Join-Path $_.Root 'virtio-win-guest-tools.exe' } |
    Where-Object { Test-Path $_ } |
    Select-Object -First 1

if (-not $guestTools) {
    throw 'virtio-win-guest-tools.exe not found on any attached drive. Check virtio_iso_file.'
}

Write-Output "Installing VirtIO drivers and guest agent from $guestTools"
$p = Start-Process -FilePath $guestTools -ArgumentList '/install', '/quiet', '/norestart' -Wait -PassThru
# 3010 means success, reboot pending.
if ($p.ExitCode -notin 0, 3010) {
    throw "virtio-win-guest-tools.exe exited with $($p.ExitCode)"
}

# Keep the build VM awake and reachable.
powercfg /change standby-timeout-ac 0 | Out-Null
powercfg /change monitor-timeout-ac 0 | Out-Null

Get-NetConnectionProfile | Set-NetConnectionProfile -NetworkCategory Private
Enable-PSRemoting -Force -SkipNetworkProfileCheck
Set-Item -Path WSMan:\localhost\Service\AllowUnencrypted -Value $true
Set-Item -Path WSMan:\localhost\Service\Auth\Basic -Value $true
Set-Item -Path WSMan:\localhost\MaxTimeoutms -Value 1800000
New-NetFirewallRule -DisplayName 'backroom-build-winrm' -Direction Inbound -Protocol TCP -LocalPort 5985 -Action Allow -Profile Any | Out-Null

Set-Service -Name QEMU-GA -StartupType Automatic -ErrorAction SilentlyContinue
Start-Service -Name QEMU-GA -ErrorAction SilentlyContinue

Stop-Transcript | Out-Null
