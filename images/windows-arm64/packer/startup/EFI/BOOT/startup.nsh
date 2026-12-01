@echo -off
# UEFI shell fallback. It lives on a small FAT disk that QEMU builds from this
# directory (the "BKSTARTUP" disk, see windows-arm64.pkr.hcl). Firmware runs it
# on its own whenever it drops to the shell instead of booting something. Plain
# ISO9660 answer discs are not readable from the shell, a FAT disk is.
#
# This script is on the FIRST boot path, not only a safety net. Firmware has no
# boot entry for the Windows ISO (it only makes one for the BKSTARTUP disk, which
# fails with Not Found), so the very first boot always lands in the shell and
# step 2 below starts Windows Setup. A QEMU bootindex on the ISO would give it
# an entry, but it also makes edk2 delete the "Windows Boot Manager" entry that
# Setup writes, so the template sets none. After Setup's first restart firmware
# boots that entry and no later restart should reach the shell. If one does,
# step 1 gets the VM going again and the console log says why it was needed.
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
# 2. Nothing is installed yet (the first boot, or the "Press any key to boot from
#    CD or DVD" prompt was missed). Start Windows Setup from the Windows ISO,
#    from the mapping of its El Torito boot image (the CDROM() device path, a
#    small FAT file system without \sources). The ISO's UDF file system (the
#    VenMedia() device path, the one with \sources) holds the same
#    \efi\boot\bootaa64.efi but the Windows boot manager fails to start from
#    it, so it is only the last resort.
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
# The ISO's El Torito boot image, the CDROM() mapping, is a small FAT file
# system with \efi\boot\bootaa64.efi, no \sources and no bootmgfw.efi. The
# Windows boot manager starts from it. A miss of the "Press any key to boot from
# CD or DVD" prompt returns here, so try a few times.
for %r in 1 2 3 4 5
  for %n run (0 31)
    if exist fs%n:\efi\boot\bootaa64.efi then
      if not exist fs%n:\sources then
        if not exist fs%n:\EFI\Microsoft\Boot\bootmgfw.efi then
          echo [backroom] starting Windows Setup from the ISO boot image fs%n:
          fs%n:\efi\boot\bootaa64.efi
        endif
      endif
    endif
  endfor
endfor
# Last resort: the ISO's UDF file system (VenMedia() mapping, it has \sources).
# It holds the same file, but the Windows boot manager fails to start from it
# ("ConvertPages: failed to find range" then "Invalid Parameter"), so it is only
# tried when the boot image did not start Setup.
for %n run (0 31)
  if exist fs%n:\efi\boot\bootaa64.efi then
    if exist fs%n:\sources then
      echo [backroom] starting Windows Setup from the ISO file system fs%n:
      fs%n:\efi\boot\bootaa64.efi
    endif
  endif
endfor
echo [backroom] nothing to start

:done
echo [backroom] startup.nsh finished
