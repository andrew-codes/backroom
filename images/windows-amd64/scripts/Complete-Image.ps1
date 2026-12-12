# Last provisioner: remove build leftovers and leave the image ready to be
# copied per VM. It must NOT close WinRM or disable the build account: Packer
# still needs both for its shutdown command, which is a WinRM call. That
# lockdown is Lock-BuildAccess.ps1, started by Shutdown-Image.ps1 after Packer
# has disconnected. The image is deliberately not sysprepped: backroom VMs are
# ephemeral copy-on-write copies that are never domain joined, and skipping
# generalize keeps boot fast and the first boot free of OOBE. Compatible with
# Windows PowerShell 5.1. This is the amd64 counterpart of
# images/windows-arm64/scripts/Complete-Image.ps1: the UEFI fallback loader is
# BOOTX64.EFI.
$ErrorActionPreference = 'Stop'

Remove-Item -Recurse -Force 'C:\Windows\Temp\backroom', 'C:\Windows\Temp\backroom-agent.exe' -ErrorAction SilentlyContinue
Remove-Item -Recurse -Force 'C:\Windows\Panther\unattend*.xml', 'C:\Windows\Panther\Unattend' -ErrorAction SilentlyContinue

# A fresh VM (Proxmox, libvirt or Hyper-V) starts with an empty UEFI variable
# store, so there is no Windows boot entry. Put the boot manager at the UEFI
# fallback path so firmware finds it.
mountvol.exe S: /S
try {
    New-Item -ItemType Directory -Force -Path 'S:\EFI\BOOT' | Out-Null
    Copy-Item -Path 'S:\EFI\Microsoft\Boot\bootmgfw.efi' -Destination 'S:\EFI\BOOT\BOOTX64.EFI' -Force
}
finally {
    mountvol.exe S: /D
}
