@echo -off
# UEFI shell fallback. It lives on a small FAT disk that QEMU builds from this
# directory (the "BKSTARTUP" disk, see windows-arm64.pkr.hcl). Firmware runs it
# on its own whenever it drops to the shell instead of booting something. Plain
# ISO9660 answer discs are not readable from the shell, a FAT disk is.
#
# This is a safety net. Windows Setup writes a "Windows Boot Manager" entry
# and firmware keeps it (the template sets no QEMU bootindex, which would make
# edk2 delete it), so no restart should reach the shell. If one does, this
# script gets the VM going again and the console log says why it was needed.
#
# 1. Windows is installed (a file system has \EFI\Microsoft\Boot\bootmgfw.efi
#    and no \sources directory, which only the Windows ISO has). Make sure the
#    ESP holds the fallback loader \EFI\BOOT\BOOTAA64.EFI (a copy of
#    bootmgfw.efi, the path firmware tries with no boot entry and no startup
#    disk) and add a "Windows Boot Manager" boot entry, then start the installed
#    boot manager. It never starts the installer: the Windows ISO stays attached
#    for the whole build.
#    The loader is the primary fix: it needs neither NVRAM nor this disk on later
#    restarts. The entry is a second chance. The copy is checked and reported
#    every time, and the entry is added every time the shell is reached: a
#    working entry or loader would have booted Windows without this script, so
#    arriving here means neither works.
# 2. Nothing is installed yet and the "Press any key to boot from CD or DVD"
#    prompt was missed. Start Windows Setup from the Windows ISO.
#
# Every step prints a "[backroom]" line. With packer's -on-error=abort the whole
# console is also in output/windows-arm64/uefi-serial.log.

echo [backroom] startup.nsh started from the BKSTARTUP disk
echo [backroom] file system mappings:
map -r
echo [backroom] firmware boot entries:
bcfg boot dump
echo [backroom] looking for an installed Windows on fs0: to fs31:

for %n run (0 31)
  if exist fs%n:\EFI\Microsoft\Boot\bootmgfw.efi then
    if not exist fs%n:\sources then
      echo [backroom] installed Windows found on fs%n:
      if not exist fs%n:\EFI\BOOT\BOOTAA64.EFI then
        echo [backroom] creating fs%n:\EFI\BOOT\BOOTAA64.EFI
        mkdir fs%n:\EFI\BOOT
        cp fs%n:\EFI\Microsoft\Boot\bootmgfw.efi fs%n:\EFI\BOOT\BOOTAA64.EFI
      endif
      if exist fs%n:\EFI\BOOT\BOOTAA64.EFI then
        echo [backroom] fallback loader fs%n:\EFI\BOOT\BOOTAA64.EFI is present
      else
        echo [backroom] WARNING: fs%n:\EFI\BOOT\BOOTAA64.EFI could not be created
      endif
      echo [backroom] adding the Windows Boot Manager boot entry as the first one
      bcfg boot add 0 fs%n:\EFI\Microsoft\Boot\bootmgfw.efi "Windows Boot Manager"
      echo [backroom] firmware boot entries now:
      bcfg boot dump
      echo [backroom] starting fs%n:\EFI\Microsoft\Boot\bootmgfw.efi
      stall 2000000
      fs%n:\EFI\Microsoft\Boot\bootmgfw.efi
      echo [backroom] the Windows boot manager returned, not starting Windows Setup again
      goto done
    else
      echo [backroom] fs%n: is the Windows ISO, skipping it
    endif
  endif
endfor

echo [backroom] no installed Windows found, looking for Windows Setup on the ISO
for %r in 1 2 3 4 5
  for %n run (0 31)
    if exist fs%n:\efi\boot\bootaa64.efi then
      if exist fs%n:\sources then
        echo [backroom] starting Windows Setup from fs%n:
        fs%n:\efi\boot\bootaa64.efi
      endif
    endif
  endfor
endfor
echo [backroom] nothing to start

:done
echo [backroom] startup.nsh finished
