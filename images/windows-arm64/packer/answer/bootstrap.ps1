# First-logon step of the Windows 11 ARM64 build: install the virtio-win drivers
# and open WinRM so Packer can provision. WinRM is closed again by
# Complete-Image.ps1. Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'

# The virtio-win ISO is a CD-ROM or USB volume whose label starts with virtio-win.
$virtio = Get-Volume | Where-Object { $_.FileSystemLabel -like 'virtio-win*' } | Select-Object -First 1
if (-not $virtio) { throw 'virtio-win volume not found' }
$root = '{0}:\' -f $virtio.DriveLetter

foreach ($drv in 'viostor', 'NetKVM', 'vioserial', 'viogpudo', 'Balloon', 'vioinput') {
    $dir = Join-Path $root "$drv\w11\ARM64"
    if (Test-Path $dir) {
        pnputil.exe /add-driver "$dir\*.inf" /subdirs /install | Out-Null
    }
}

# Build-only WinRM, unencrypted, over the build network.
Set-NetConnectionProfile -NetworkCategory Private -ErrorAction SilentlyContinue
Enable-PSRemoting -Force -SkipNetworkProfileCheck
Set-Item WSMan:\localhost\Service\AllowUnencrypted -Value $true
Set-Item WSMan:\localhost\Service\Auth\Basic -Value $true
New-NetFirewallRule -DisplayName 'backroom-build-winrm' -Direction Inbound -Protocol TCP -LocalPort 5985 -Action Allow | Out-Null
