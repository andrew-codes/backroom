# First-logon step of the Windows 11 amd64 build: add the virtio-win drivers
# to the driver store (when that ISO is attached) and open WinRM so Packer can provision. WinRM is closed again by
# Lock-BuildAccess.ps1 after Packer's shutdown call. Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'
# Keep a log inside the guest. If WinRM never comes up, open the VM over VNC
# (build.sh --debug) and read C:\Windows\Temp\backroom-bootstrap.log.
Start-Transcript -Path 'C:\Windows\Temp\backroom-bootstrap.log' -Force | Out-Null

# The virtio-win ISO is optional. The build disk is SATA and the network card is
# an e1000e, both inbox, so nothing here is needed to boot. Adding the drivers
# lets the finished image boot from virtio-scsi and virtio-net on Proxmox and
# libvirt (BACKROOM_PROXMOX_WINDOWS_DISK=scsi, BACKROOM_PROXMOX_WINDOWS_NIC=virtio).
$virtio = Get-Volume | Where-Object { $_.FileSystemLabel -like 'virtio-win*' } | Select-Object -First 1
if ($virtio) {
    $root = '{0}:\' -f $virtio.DriveLetter
    foreach ($drv in 'viostor', 'vioscsi', 'NetKVM', 'vioserial', 'Balloon', 'vioinput') {
        $dir = Join-Path $root "$drv\w11\amd64"
        if (Test-Path $dir) {
            pnputil.exe /add-driver "$dir\*.inf" /subdirs /install | Out-Null
        }
    }
} else {
    Write-Host 'no virtio-win volume attached: skipping the virtio drivers'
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
