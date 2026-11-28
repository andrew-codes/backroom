# Last build step: close the build-only access and leave the image ready to be
# copied per VM. The image is deliberately not sysprepped: backroom VMs are
# ephemeral copy-on-write copies that are never domain joined, and skipping
# generalize keeps boot fast and the first boot free of OOBE. Compatible with
# Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'

Remove-NetFirewallRule -DisplayName 'backroom-build-winrm' -ErrorAction SilentlyContinue
Disable-PSRemoting -Force
Set-Item WSMan:\localhost\Service\AllowUnencrypted -Value $false
Set-Item WSMan:\localhost\Service\Auth\Basic -Value $false

# The build password is known to whoever ran the build; randomize it and keep
# the account disabled. The agent runs as SYSTEM and needs no logon.
$bytes = New-Object byte[] 24
[Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
$random = ConvertTo-SecureString ([Convert]::ToBase64String($bytes)) -AsPlainText -Force
Set-LocalUser -Name 'Administrator' -Password $random
Disable-LocalUser -Name 'Administrator'

Remove-Item -Recurse -Force 'C:\Windows\Temp\backroom', 'C:\Windows\Temp\backroom-agent.exe' -ErrorAction SilentlyContinue
Remove-Item -Recurse -Force 'C:\Windows\Panther\unattend*.xml', 'C:\Windows\Panther\Unattend' -ErrorAction SilentlyContinue

# A fresh VM starts with an empty UEFI variable store, so there is no Windows
# boot entry. Put the boot manager at the UEFI fallback path so firmware finds it.
mountvol.exe S: /S
try {
    New-Item -ItemType Directory -Force -Path 'S:\EFI\BOOT' | Out-Null
    Copy-Item -Path 'S:\EFI\Microsoft\Boot\bootmgfw.efi' -Destination 'S:\EFI\BOOT\BOOTAA64.EFI' -Force
}
finally {
    mountvol.exe S: /D
}
