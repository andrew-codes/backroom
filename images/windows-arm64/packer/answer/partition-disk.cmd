@echo off
rem Partitions the system disk for the Windows 11 ARM64 build. Runs in WinPE
rem from the windowsPE-pass RunSynchronous step of Autounattend.xml, before
rem Setup reads the disk layout.
rem
rem Why a script and not DiskConfiguration with DiskID 0: Windows numbers disks
rem in the order WinPE discovers them, and the small BKSTARTUP disk (USB, for
rem the UEFI shell) is found before the virtio system disk. A fixed DiskID
rem then points at BKSTARTUP. This script picks the largest disk instead, so the
rem result does not depend on how many other disks exist or in what order they
rem enumerate. It never selects, cleans or writes any other disk.
rem
rem Layout (GPT): 260 MB EFI system partition (FAT32), 16 MB MSR, the rest as
rem one NTFS partition that Setup installs to (InstallToAvailablePartition).
setlocal EnableDelayedExpansion
set "LOG=%TEMP%\backroom-partition.log"
set "MIN_MB=20480"

> "%TEMP%\bk-list.txt" echo list disk
diskpart /s "%TEMP%\bk-list.txt" > "%TEMP%\bk-list.out"
type "%TEMP%\bk-list.out" > "%LOG%"

set "BEST=" & set "BESTMB=0"
rem Lines look like "  Disk 1    Online          64 GB    64 GB". Skip "No Media"
rem rows (card readers), they have a two word status.
for /f "tokens=2,4,5" %%a in ('findstr /R /C:"^ *Disk [0-9]" "%TEMP%\bk-list.out" ^| findstr /V /C:"No Media"') do (
  set "MB=0"
  if /i "%%c"=="MB" set /a MB=%%b
  if /i "%%c"=="GB" set /a MB=%%b*1024
  if /i "%%c"=="TB" set /a MB=%%b*1048576
  if !MB! GTR !BESTMB! (set "BEST=%%a" & set "BESTMB=!MB!")
)

if not defined BEST (
  echo backroom: no disk found, leaving the disk page to Setup >> "%LOG%"
  exit /b 1
)
if !BESTMB! LSS %MIN_MB% (
  echo backroom: largest disk %BEST% is only !BESTMB! MB, refusing to wipe it >> "%LOG%"
  exit /b 1
)
echo backroom: partitioning disk %BEST% (!BESTMB! MB) >> "%LOG%"

> "%TEMP%\bk-part.txt" (
  echo select disk %BEST%
  echo clean
  echo convert gpt
  echo create partition efi size=260
  echo format quick fs=fat32 label=System
  echo create partition msr size=16
  echo create partition primary
  echo format quick fs=ntfs label=Windows
)
diskpart /s "%TEMP%\bk-part.txt" >> "%LOG%"
exit /b %ERRORLEVEL%
