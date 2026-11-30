@echo -off
# Fallback for when UEFI skips the Windows ISO and drops to this shell: the
# "Press any key to boot from CD or DVD" prompt was missed, so no boot entry
# was started. Launch the Windows boot manager from whichever file system
# carries it (the Windows ISO, usually fs0:). Windows asks for a key again, and
# Packer keeps pressing the spacebar.
for %n in 1 2 3 4 5
  for %i in fs0: fs1: fs2: fs3: fs4: fs5: fs6: fs7:
    if exist %i\efi\boot\bootaa64.efi then
      echo Starting Windows Setup from %i
      %i\efi\boot\bootaa64.efi
    endif
  endfor
endfor
