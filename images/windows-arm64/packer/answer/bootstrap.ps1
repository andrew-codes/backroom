# First-logon step of the Windows 11 ARM64 build: install the virtio-win drivers
# and open WinRM so Packer can provision. WinRM is closed again by
# Lock-BuildAccess.ps1 after Packer's shutdown call. Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'
# Keep a log inside the guest. If WinRM never comes up, open the VM over VNC
# (build.sh --debug) and read C:\Windows\Temp\backroom-bootstrap.log.
Start-Transcript -Path 'C:\Windows\Temp\backroom-bootstrap.log' -Force | Out-Null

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

# Build-only WinRM, unencrypted, over the build network. A Public profile would
# restrict the WinRM firewall rule, so force every connection profile to Private.
Get-NetConnectionProfile -ErrorAction SilentlyContinue |
    ForEach-Object { Set-NetConnectionProfile -InterfaceIndex $_.InterfaceIndex -NetworkCategory Private -ErrorAction SilentlyContinue }
Set-Service -Name WinRM -StartupType Automatic
Enable-PSRemoting -Force -SkipNetworkProfileCheck
Set-Item WSMan:\localhost\Service\AllowUnencrypted -Value $true
Set-Item WSMan:\localhost\Service\Auth\Basic -Value $true
New-NetFirewallRule -DisplayName 'backroom-build-winrm' -Direction Inbound -Protocol TCP -LocalPort 5985 -Action Allow | Out-Null
Restart-Service -Name WinRM
Get-NetAdapter | Format-Table -AutoSize | Out-String | Write-Host
Write-Host 'backroom bootstrap finished: WinRM listening on 5985'
Stop-Transcript | Out-Null
