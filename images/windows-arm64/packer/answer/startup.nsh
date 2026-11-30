@echo -off
# UEFI shell fallback. Firmware runs this script on its own when it drops to the
# shell instead of booting something. That happens in two cases.
#
# 1. Windows is installed (the system disk has an EFI system partition holding
#    \EFI\Microsoft\Boot\bootmgfw.efi) but firmware found no usable boot entry,
#    typically after Windows Setup restarts. Start the installed boot manager.
#    The first time, also leave a fallback loader at \EFI\BOOT\BOOTAA64.EFI and
#    a firmware boot entry, so later restarts boot without the shell. This case
#    is handled first, and it never starts the installer: the Windows ISO stays
#    attached for the whole build, and "Press any key" must not reinstall.
# 2. Nothing is installed yet and the "Press any key to boot from CD or DVD"
#    prompt was missed. Start Windows Setup from the Windows ISO (usually fs0:).
#    Windows asks for a key again, and Packer keeps pressing the up arrow.
#
# The Windows ISO has \sources, the installed system does not, which tells the
# two apart. Both loops scan every file system mapping.

for %i in fs0: fs1: fs2: fs3: fs4: fs5: fs6: fs7: fs8: fs9:
  if exist %i\EFI\Microsoft\Boot\bootmgfw.efi then
    if not exist %i\sources then
      echo Installed Windows found on %i
      if not exist %i\EFI\BOOT\BOOTAA64.EFI then
        echo Creating the fallback loader %i\EFI\BOOT\BOOTAA64.EFI
        mkdir %i\EFI\BOOT
        cp %i\EFI\Microsoft\Boot\bootmgfw.efi %i\EFI\BOOT\BOOTAA64.EFI
        bcfg boot add 0 %i\EFI\Microsoft\Boot\bootmgfw.efi "Windows Boot Manager"
      endif
      echo Starting the installed Windows from %i
      %i\EFI\Microsoft\Boot\bootmgfw.efi
      echo The installed Windows boot manager returned, not starting Windows Setup again
      goto done
    endif
  endif
endfor

for %n in 1 2 3 4 5
  for %i in fs0: fs1: fs2: fs3: fs4: fs5: fs6: fs7: fs8: fs9:
    if exist %i\efi\boot\bootaa64.efi then
      if exist %i\sources then
        echo Starting Windows Setup from %i
        %i\efi\boot\bootaa64.efi
      endif
    endif
  endfor
endfor

:done
