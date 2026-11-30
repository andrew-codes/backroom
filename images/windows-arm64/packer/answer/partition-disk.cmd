@echo off
rem Partitions the system disk for the Windows 11 ARM64 build. Runs in WinPE
rem from the windowsPE-pass RunSynchronous step of Autounattend.xml, before
rem Setup reads the disk layout.
rem
rem Why a script and not DiskConfiguration with a fixed DiskID: Windows numbers
rem disks in the order WinPE discovers them, and the small BKSTARTUP disk (USB,
rem for the UEFI shell) is found before the virtio system disk. This script picks
rem the largest disk instead, so the result does not depend on how many other
rem disks exist or in what order they enumerate. It never selects, cleans or
rem writes any other disk, and it refuses a disk that holds a BKSTARTUP volume.
rem
rem Plain cmd and diskpart only: WinPE has no PowerShell and no wmic.
rem
rem Everything is logged to X:\bk-disk.log (X: is the WinPE RAM disk). In the
rem Setup window press Shift+F10 and type: type X:\bk-disk.log
rem
rem Layout (GPT): 260 MB EFI system partition (FAT32), 16 MB MSR, the rest as
rem one NTFS partition that Setup installs to (InstallToAvailablePartition).
setlocal EnableDelayedExpansion
set "LOG=X:\bk-disk.log"
set "MIN_MB=20480"

echo backroom: partition-disk.cmd started, script is %~f0 >> "%LOG%"

> X:\bk-list.txt (
  echo list disk
  echo list volume
)
diskpart /s X:\bk-list.txt > X:\bk-list.out 2>&1
type X:\bk-list.out >> "%LOG%"

set "BEST=" & set "BESTMB=0"
rem Rows look like "  Disk 1    Online          64 GB    64 GB": token 2 is the
rem number, token 4 the size and token 5 its unit. A "No Media" row has "Media"
rem and "0" there, the header row has "Size" and "Free", so neither matches.
for /f "tokens=1-5" %%a in (X:\bk-list.out) do (
  if /i "%%a"=="Disk" (
    set "MB=0"
    if /i "%%e"=="MB" set /a MB=%%d
    if /i "%%e"=="GB" set /a MB=%%d*1024
    if /i "%%e"=="TB" set /a MB=%%d*1048576
    if !MB! GTR !BESTMB! (set "BEST=%%b" & set "BESTMB=!MB!")
  )
)

if not defined BEST (
  echo backroom: ERROR no disk found, nothing was changed >> "%LOG%"
  echo backroom: ERROR no disk found, nothing was changed
  exit /b 1
)
if !BESTMB! LSS %MIN_MB% (
  echo backroom: ERROR largest disk %BEST% is only !BESTMB! MB, refusing to wipe it >> "%LOG%"
  echo backroom: ERROR largest disk %BEST% is only !BESTMB! MB, refusing to wipe it
  exit /b 1
)

rem Never touch the startup disk, whatever its size.
> X:\bk-detail.txt (
  echo select disk %BEST%
  echo detail disk
)
diskpart /s X:\bk-detail.txt > X:\bk-detail.out 2>&1
type X:\bk-detail.out >> "%LOG%"
findstr /I /C:"BKSTARTUP" X:\bk-detail.out > nul
if not errorlevel 1 (
  echo backroom: ERROR disk %BEST% holds BKSTARTUP, refusing to wipe it >> "%LOG%"
  echo backroom: ERROR disk %BEST% holds BKSTARTUP, refusing to wipe it
  exit /b 1
)

echo backroom: partitioning disk %BEST% (!BESTMB! MB) >> "%LOG%"
> X:\bk-part.txt (
  echo select disk %BEST%
  echo online disk noerr
  echo attributes disk clear readonly noerr
  echo clean
  echo convert gpt
  echo create partition efi size=260
  echo format quick fs=fat32 label=System
  echo create partition msr size=16
  echo create partition primary
  echo format quick fs=ntfs label=Windows
  echo list partition
)
diskpart /s X:\bk-part.txt >> "%LOG%" 2>&1
if errorlevel 1 (
  echo backroom: ERROR diskpart failed on disk %BEST%, see above >> "%LOG%"
  echo backroom: ERROR diskpart failed on disk %BEST%, see X:\bk-disk.log
  exit /b 1
)
echo backroom: disk %BEST% partitioned >> "%LOG%"
exit /b 0
