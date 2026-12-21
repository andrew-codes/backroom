<#
.SYNOPSIS
Builds the Windows 11 x64 backroom image on a Windows PC with Hyper-V, from an ISO you downloaded.

.DESCRIPTION
One command, run in an elevated Windows PowerShell 5.1, and no Packer, QEMU or
bash. The result is <OutputDirectory>\windows-amd64.tar.gz, an archive that
`backroom image import` accepts, and its sha256 digest on the last line.

What it does, in order:
  1. Checks the host and the inputs and refuses with a named reason (-Check stops here).
  2. Makes a new 64 GiB dynamic VHDX inside the work folder, mounts it, and
     checks that the disk it got is that file before touching it.
  3. Partitions it (GPT: EFI, MSR, Windows), applies the edition from the ISO's
     install.wim with Expand-WindowsImage and writes the boot files with bcdboot.
  4. Stages the agent and the scripts, and writes an answer file that skips
     first-run setup and runs Finish-Image.ps1 from SetupComplete.cmd when first-boot setup ends.
  5. Boots the disk once in a temporary Hyper-V VM with no network. Inside it
     Disable-AutomaticUpdates.ps1, Disable-DisplayTimeout.ps1 and
     Install-Agent.ps1 -Channel com1 run, the build account is locked and the
     VM shuts down.
  6. Mounts the disk read-only to confirm that finished, compacts it and writes
     manifest.json and the tar.gz.

Safety: the only disk it changes is the VHDX it made in step 2. It refuses any
other disk, detaches the VHDX and the ISO and removes the temporary VM on every
failure, and writes only inside -OutputDirectory (the work folder is a
subfolder there and is deleted at the end; DISM's scratch space and log are
kept inside it too).

.PARAMETER IsoPath
A Windows 11 x64 ISO you are licensed to use, on a local disk.

.PARAMETER AgentPath
The Windows amd64 guest agent: `make agent-windows-amd64` writes bin/backroom-agent-amd64.exe.

.PARAMETER OutputDirectory
The folder that receives the archive. It is created when missing. Everything
the build writes goes under it.

.PARAMETER Edition
The image name inside install.wim. Windows 11 Pro by default.

.PARAMETER Check
Name what is missing and change nothing: no disk, VM, mount or file is made.

.PARAMETER KeepOnFailure
Keep the work folder (VHDX, VM files and logs) after a failure, for debugging.
It is still detached and the temporary VM is still removed.

.EXAMPLE
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 -IsoPath D:\Win11_x64.iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory D:\backroom-image -Check
#>
#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$IsoPath,
    [string]$AgentPath,
    [string]$OutputDirectory,
    [string]$Edition = 'Windows 11 Pro',
    [string]$ArchiveName = 'windows-amd64.tar.gz',
    [string]$Locale = 'en-US',
    [string]$TimeZone = 'UTC',
    [ValidateRange(1, 1440)][int]$FinishTimeoutMinutes = 60,
    [ValidateRange(1, 4096)][int]$MinFreeGiB = 40,
    [switch]$Check,
    [switch]$KeepOnFailure
)

$ErrorActionPreference = 'Stop'

# The disk size is part of the contract: Hyper-V differencing disks cannot grow,
# so a guest's resources.disk may not exceed it (docs/images/windows-amd64.md).
$script:DiskSizeBytes = [uint64]64GB
$script:EspTypeGuid = '{c12a7328-f81f-11d2-ba4b-00a0c93ec93b}'
$script:DataTypeGuid = '{ebd0a0a2-b9e5-4433-87c0-68b6b72699c7}'
$script:ScriptRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
$script:ArmScripts = Join-Path (Split-Path -Parent $script:ScriptRoot) 'windows-arm64\scripts'
$script:Clock = [Diagnostics.Stopwatch]::StartNew()

function Write-Step {
    param([string]$Message)
    Write-Information ('[{0:mm\:ss}] {1}' -f $script:Clock.Elapsed, $Message) -InformationAction Continue
}

function Test-Elevated {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    return ([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-PeMachine {
    # The IMAGE_FILE_HEADER Machine field: 0x8664 is x64, 0xAA64 is ARM64.
    param([string]$Path)
    $fs = [IO.File]::OpenRead($Path)
    try {
        $buf = New-Object byte[] 64
        if ($fs.Read($buf, 0, 64) -lt 64 -or $buf[0] -ne 0x4D -or $buf[1] -ne 0x5A) { return $null }
        $peOffset = [BitConverter]::ToInt32($buf, 60)
        if ($peOffset -lt 64 -or $peOffset -gt 4096) { return $null }
        $null = $fs.Seek($peOffset, [IO.SeekOrigin]::Begin)
        $hdr = New-Object byte[] 6
        if ($fs.Read($hdr, 0, 6) -lt 6 -or $hdr[0] -ne 0x50 -or $hdr[1] -ne 0x45 -or $hdr[2] -ne 0 -or $hdr[3] -ne 0) { return $null }
        return [int][BitConverter]::ToUInt16($hdr, 4)
    }
    finally { $fs.Dispose() }
}

function Resolve-LocalPath {
    # The one absolute path the checks and every write use. PowerShell's current
    # folder and .NET's can differ, so a path is never resolved by both.
    param([string]$Path)
    return $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Path)
}

function Get-LongPath {
    # 8.3 short names (C:\PROGRA~1) would slip past a prefix check against the
    # protected folders, so each existing part of the path is replaced by the
    # name the directory listing reports for it. This compiles nothing: a
    # compiler would write temporary files outside the output folder, even in -Check.
    # A part that exists but cannot be expanded throws, so the caller refuses the
    # path instead of comparing an alias it cannot see through.
    param([string]$Path)
    $root = [IO.Path]::GetPathRoot($Path)
    $current = $root
    $rest = $Path.Substring($root.Length).Split('\', [StringSplitOptions]::RemoveEmptyEntries)
    for ($i = 0; $i -lt $rest.Count; $i++) {
        $candidate = Join-Path $current $rest[$i]
        if (-not (Test-Path -LiteralPath $candidate)) {
            # Nothing below a part that does not exist yet has an alias.
            return (Join-Path $current (($rest[$i..($rest.Count - 1)]) -join '\'))
        }
        $found = @(([IO.DirectoryInfo]$current).GetFileSystemInfos($rest[$i]))
        if ($found.Count -ne 1) { throw "cannot confirm the long name of ${candidate}" }
        if ($found[0].Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "path goes through a reparse point: $candidate" }
        $current = Join-Path $current $found[0].Name
    }
    return $current
}

function Test-UnsafeOutputDirectory {
    # A drive root, a network or removable drive, a link, or a folder Windows owns, is never a place to write a build.
    param([string]$Path)
    try { $full = (Resolve-LocalPath -Path $Path).TrimEnd('\') }
    catch { return "cannot be confirmed as a safe folder: $_" }
    if ($full -match '^[A-Za-z]:$' -or $full.StartsWith('\\')) { return "is a drive root or a network share: $Path" }
    if ($full -notmatch '^[A-Za-z]:\\') { return "is not a path on a local drive: $Path" }
    $driveType = [string][IO.DriveInfo]::new($full.Substring(0, 2)).DriveType
    if ($driveType -ne 'Fixed') { return "is on a $driveType drive; use a local fixed disk: $Path" }
    try { $full = (Get-LongPath -Path $full).TrimEnd('\') }
    catch { return "cannot be confirmed as a safe folder: $_" }
    # LinkType names symlinks and junctions; the attribute also catches the other
    # reparse points (mount points, cloud folders), which a build must not write through.
    for ($p = $full; $p; $p = Split-Path -Parent $p) {
        if (Test-Path -LiteralPath $p) {
            $item = Get-Item -LiteralPath $p -Force
            if ($item.LinkType -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { return "goes through the link ${p}: $Path" }
        }
    }
    foreach ($var in 'SystemRoot', 'ProgramFiles', 'ProgramFiles(x86)', 'ProgramData') {
        $dir = [Environment]::GetEnvironmentVariable($var)
        if ($dir) {
            try { $dir = (Get-LongPath -Path $dir).TrimEnd('\') }
            catch { return "cannot be confirmed as a safe folder: $_" }
        }
        if ($dir -and ($full -ieq $dir -or $full.StartsWith($dir + '\',[StringComparison]::OrdinalIgnoreCase))) {
            return "is inside $dir"
        }
    }
    return $null
}

function Get-DismBuild {
    # Microsoft supports applying an image only with a DISM at least as new as the
    # image's Windows, and this script uses the one Windows ships; it selects no newer one.
    $dism = Join-Path $env:SystemRoot 'System32\dism.exe'
    if (-not (Test-Path -LiteralPath $dism)) { return $null }
    return [int](Get-Item -LiteralPath $dism).VersionInfo.FileBuildPart
}

function Get-BuildProblem {
    # Every reason the build cannot start, as sentences. Empty means go.
    param(
        [string]$IsoPath, [string]$AgentPath, [string]$OutputDirectory, [string]$ArchiveName,
        [string]$Edition, [int]$MinFreeGiB, [string]$ScriptRoot, [string]$ArmScripts
    )
    $problems = New-Object Collections.Generic.List[string]

    if ($env:OS -ne 'Windows_NT') {
        $problems.Add('this runs on Windows only')
        return , $problems.ToArray()
    }
    if ($PSVersionTable.PSEdition -eq 'Core') { $problems.Add('run it in Windows PowerShell 5.1 (powershell.exe), not PowerShell 7: the Hyper-V and storage cmdlets are native there') }
    $arch = try { [string][Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch { $env:PROCESSOR_ARCHITECTURE }
    if ($arch -notin 'X64', 'AMD64') { $problems.Add("this Windows PC is $arch; only x64 Windows hosts are supported") }
    if (-not (Test-Elevated)) { $problems.Add('not elevated: start PowerShell with Run as administrator') }
    foreach ($cmd in 'New-VHD', 'Mount-VHD', 'New-VM', 'Expand-WindowsImage', 'Mount-DiskImage', 'Get-Disk') {
        if (-not (Get-Command $cmd -ErrorAction SilentlyContinue)) {
            $problems.Add("missing cmdlet ${cmd}: enable the Hyper-V role and its PowerShell module (Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All)")
            break
        }
    }
    $vmms = Get-Service -Name vmms -ErrorAction SilentlyContinue
    if (-not $vmms) { $problems.Add('the Hyper-V Virtual Machine Management service (vmms) is not installed: enable the Hyper-V role') }
    elseif ($vmms.Status -ne 'Running') { $problems.Add('the Hyper-V Virtual Machine Management service (vmms) is not running') }
    if (-not (Test-Path (Join-Path $env:SystemRoot 'System32\tar.exe'))) { $problems.Add('missing tar.exe in System32 (Windows 10 build 17063 or later has it)') }
    $dismBuild = Get-DismBuild
    if ($dismBuild -and $dismBuild -lt 22000) {
        $problems.Add("the DISM on this PC is build $dismBuild; applying a Windows 11 image needs the DISM of Windows 11 (build 22000) or later: update Windows to a build that has it")
    }
    if ($Edition -eq '') { $problems.Add('-Edition is empty') }

    if (-not $IsoPath) { $problems.Add('-IsoPath is required: the Windows 11 x64 ISO you downloaded') }
    else {
        try {
            $isoFull = Resolve-LocalPath -Path $IsoPath
            if ($isoFull -notmatch '^[A-Za-z]:\\' -or [string][IO.DriveInfo]::new($isoFull.Substring(0, 2)).DriveType -eq 'Network') {
                $problems.Add("-IsoPath is not on a local disk: $IsoPath")
            }
            elseif (-not (Test-Path -LiteralPath $isoFull -PathType Leaf)) { $problems.Add("-IsoPath is not a file: $IsoPath") }
            elseif ($isoFull -notlike '*.iso') { $problems.Add("-IsoPath is not an .iso file: $IsoPath") }
        }
        catch { $problems.Add("-IsoPath cannot be resolved or checked: $IsoPath ($_)" ) }
    }

    if (-not $AgentPath) { $problems.Add('-AgentPath is required: bin/backroom-agent-amd64.exe from make agent-windows-amd64') }
    else {
        try {
            $agentFull = Resolve-LocalPath -Path $AgentPath
            if (-not (Test-Path -LiteralPath $agentFull -PathType Leaf)) { $problems.Add("-AgentPath is not a file: $AgentPath") }
            else {
                $machine = Get-PeMachine -Path $agentFull
                if ($null -eq $machine) { $problems.Add("-AgentPath is not a Windows program: $AgentPath") }
                elseif ($machine -ne 0x8664) { $problems.Add(('-AgentPath is not an x64 program (machine 0x{0:X4}); build it with make agent-windows-amd64' -f $machine)) }
            }
        }
        catch { $problems.Add("-AgentPath cannot be resolved or checked: $AgentPath ($_)" ) }
    }

    foreach ($name in 'Install-Agent.ps1', 'Disable-AutomaticUpdates.ps1', 'Disable-DisplayTimeout.ps1') {
        if (-not (Test-Path -LiteralPath (Join-Path $ArmScripts $name))) { $problems.Add("missing $name in $ArmScripts") }
    }
    if (-not (Test-Path -LiteralPath (Join-Path $ScriptRoot 'scripts\Finish-Image.ps1'))) { $problems.Add("missing scripts\Finish-Image.ps1 in $ScriptRoot") }

    if ($ArchiveName -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]*\.(tar\.gz|tgz)$') {
        $problems.Add("-ArchiveName must be a plain file name ending in .tar.gz or .tgz: $ArchiveName")
    }
    if (-not $OutputDirectory) { $problems.Add('-OutputDirectory is required: the folder that receives the archive') }
    else {
        $unsafe = Test-UnsafeOutputDirectory -Path $OutputDirectory
        if ($unsafe) { $problems.Add("-OutputDirectory $unsafe") }
        elseif (Test-Path -LiteralPath $OutputDirectory -PathType Leaf) { $problems.Add("-OutputDirectory is a file: $OutputDirectory") }
        else {
            $full = Resolve-LocalPath -Path $OutputDirectory
            $archive = Join-Path $full $ArchiveName
            if (Test-Path -LiteralPath $archive) { $problems.Add("$archive already exists; it is never overwritten, remove it or pick another -ArchiveName") }
            $probe = $full
            while ($probe -and -not (Test-Path -LiteralPath $probe)) { $probe = Split-Path -Parent $probe }
            if (-not $probe) { $problems.Add("-OutputDirectory is on a drive that does not exist: $OutputDirectory") }
            else {
                $letter = [IO.Path]::GetPathRoot($probe).Substring(0, 1)
                $drive = Get-PSDrive -Name $letter -PSProvider FileSystem -ErrorAction SilentlyContinue
                if (-not $drive) { $problems.Add("cannot read the free space of drive ${letter}:") }
                elseif ($drive.Free -lt ([uint64]$MinFreeGiB * 1GB)) {
                    $problems.Add(('drive {0}: has {1:N1} GiB free; the build needs {2} GiB (-MinFreeGiB)' -f $letter, ($drive.Free / 1GB), $MinFreeGiB))
                }
            }
        }
    }
    return , $problems.ToArray()
}

function Get-AnswerFileText {
    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingPlainTextForPassword', '', Justification='The answer file holds this throwaway value in clear text by design; the guest deletes the file and the account is locked afterwards.')]
    # Answers the two passes an applied (already generalized) image runs on
    # first boot: specialize and oobeSystem. It names no account: the built-in
    # administrator's name depends on the ISO's language, so Finish-Image.ps1
    # (started by SetupComplete.cmd as SYSTEM) finds it by its well-known SID.
    param([string]$Password, [string]$Locale, [string]$TimeZone)
    $ns = 'processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS"'
    $xml = @"
<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State">
  <settings pass="specialize">
    <component name="Microsoft-Windows-Shell-Setup" $ns>
      <ComputerName>backroom-win</ComputerName>
      <TimeZone>$([Security.SecurityElement]::Escape($TimeZone))</TimeZone>
    </component>
    <component name="Microsoft-Windows-Deployment" $ns>
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add">
          <Order>1</Order>
          <Path>reg add HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\OOBE /v BypassNRO /t REG_DWORD /d 1 /f</Path>
        </RunSynchronousCommand>
      </RunSynchronous>
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-International-Core" $ns>
      <InputLocale>$([Security.SecurityElement]::Escape($Locale))</InputLocale>
      <SystemLocale>$([Security.SecurityElement]::Escape($Locale))</SystemLocale>
      <UILanguage>$([Security.SecurityElement]::Escape($Locale))</UILanguage>
      <UserLocale>$([Security.SecurityElement]::Escape($Locale))</UserLocale>
    </component>
    <component name="Microsoft-Windows-Shell-Setup" $ns>
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideLocalAccountScreen>true</HideLocalAccountScreen>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <ProtectYourPC>3</ProtectYourPC>
        <SkipMachineOOBE>true</SkipMachineOOBE>
        <SkipUserOOBE>true</SkipUserOOBE>
      </OOBE>
      <UserAccounts>
        <AdministratorPassword>
          <Value>$Password</Value>
          <PlainText>true</PlainText>
        </AdministratorPassword>
      </UserAccounts>
    </component>
  </settings>
</unattend>
"@
    return $xml
}

function Get-ManifestText {
    # The same four fields make-hyperv-bundle.sh writes; keep the disk name in step.
    return "{`n  `"schema`": 1,`n  `"arch`": `"amd64`",`n  `"os`": `"windows`",`n  `"disk`": `"windows.vhdx`",`n  `"disk_format`": `"vhdx`"`n}`n"
}

function Get-RandomPassword {
    $bytes = New-Object byte[] 24
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    return [Convert]::ToBase64String($bytes)
}

function Assert-OwnDisk {
    # The one gate before any write to a disk: it must be the file-backed
    # virtual disk of the VHDX this run made, of the size it made, and (for a
    # build) still blank. Any other disk number is refused.
    # -UniqueId is the identity the first call returned: later calls pass it so a
    # disk number that moved to another disk is refused, and the caller writes
    # through the returned disk object, never through the number alone.
    param([int]$Number, [string]$VhdPath, [string]$UniqueId, [switch]$Blank)
    $disk = Get-Disk -Number $Number -ErrorAction Stop
    $want = [IO.Path]::GetFullPath($VhdPath)
    if ($UniqueId -and $disk.UniqueId -ne $UniqueId) { throw "refusing disk ${Number}: it is no longer the disk this build made (its identity changed)" }
    if ($disk.BusType -ne 'File Backed Virtual') { throw "refusing disk ${Number}: its bus is $($disk.BusType), not a file-backed virtual disk" }
    if ($disk.Location -ine $want) { throw "refusing disk ${Number}: it is backed by '$($disk.Location)', not by $want" }
    if ($disk.Size -ne $script:DiskSizeBytes) { throw "refusing disk ${Number}: its size is $($disk.Size) bytes, not the $($script:DiskSizeBytes) of the VHDX made for this build" }
    if ($Blank -and $disk.PartitionStyle -ne 'RAW') { throw "refusing disk ${Number}: it already has a $($disk.PartitionStyle) partition table" }
    return $disk
}

function Invoke-Native {
    param([string]$File, [string[]]$Arguments)
    $out = & $File @Arguments 2>&1
    if ($LASTEXITCODE -ne 0) { throw "$File exited with $LASTEXITCODE`: $($out | Out-String)" }
    return $out
}

function Mount-IsoReadOnly {
    # Retain ownership after a successful mount, before volume lookup can fail.
    param([string]$Path, [ref]$Mount)
    $image = Get-DiskImage -ImagePath $Path -ErrorAction Stop
    $wasMounted = [bool]$image.Attached
    if (-not $wasMounted) { $image = Mount-DiskImage -ImagePath $Path -Access ReadOnly -PassThru -ErrorAction Stop }
    $Mount.Value = [pscustomobject]@{ Path = $Path; Root = $null; WasMounted = $wasMounted }
    $letter = ($image | Get-Volume -ErrorAction Stop).DriveLetter
    if (-not $letter) { throw "the ISO mounted without a drive letter: $Path" }
    $Mount.Value.Root = "${letter}:\"
}

function Find-Edition {
    # Returns the install.wim (or install.esd) path and the index of the edition.
    # DISM's log and scratch space stay in -WorkDirectory, as for Expand-WindowsImage.
    param([string]$IsoRoot, [string]$Edition, [string]$WorkDirectory)
    $dismArguments = @{ ScratchDirectory = (Join-Path $WorkDirectory 'dism-scratch'); LogPath = (Join-Path $WorkDirectory 'dism.log') }
    $wim = Join-Path $IsoRoot 'sources\install.wim'
    if (-not (Test-Path -LiteralPath $wim)) { $wim = Join-Path $IsoRoot 'sources\install.esd' }
    if (-not (Test-Path -LiteralPath $wim)) { throw 'the ISO has no sources\install.wim or install.esd: it is not a Windows installation ISO' }
    $null = New-Item -ItemType Directory -Force -Path $dismArguments.ScratchDirectory
    $images = @(Get-WindowsImage -ImagePath $wim @dismArguments)
    $match = $images | Where-Object { $_.ImageName -ieq $Edition } | Select-Object -First 1
    if (-not $match) {
        throw ("the ISO has no edition named '$Edition'. It has: " + (($images | ForEach-Object { "'$($_.ImageName)'" }) -join ', '))
    }
    $detail = Get-WindowsImage -ImagePath $wim -Index $match.ImageIndex @dismArguments
    if ($detail.Architecture -ne 9) { throw "the ISO's '$Edition' is not x64 (architecture code $($detail.Architecture)); this build makes the Windows 11 x64 image" }
    if ($detail.Version -and ([version]$detail.Version).Build -lt 22000) { throw "the ISO's '$Edition' is Windows build $($detail.Version), older than Windows 11 (22000)" }
    $dismBuild = Get-DismBuild
    if ($detail.Version -and $dismBuild -and ([version]$detail.Version).Build -gt $dismBuild) {
        Write-Warning "this ISO's Windows is build $(([version]$detail.Version).Build) but this PC's DISM is build ${dismBuild}; Microsoft supports only a DISM at least as new as the image. Update Windows if applying it fails."
    }
    return [pscustomobject]@{ Wim = $wim; Index = $match.ImageIndex; Version = [string]$detail.Version }
}

function Initialize-BuildDisk {
    # Partitions the blank VHDX: Initialize-Disk adds the 16 MB MSR itself, then EFI 260 MB (FAT32) and Windows (NTFS) for the rest.
    param([int]$Number, [string]$VhdPath)
    # Every write goes through the disk object the gate returned, and the gate
    # runs again with that disk's identity before each one, so a disk number
    # that now means another disk is never written to.
    $disk = Assert-OwnDisk -Number $Number -VhdPath $VhdPath -Blank
    $id = $disk.UniqueId
    $disk | Initialize-Disk -PartitionStyle GPT
    $disk = Assert-OwnDisk -Number $Number -VhdPath $VhdPath -UniqueId $id
    $esp = $disk | New-Partition -Size 260MB -GptType $script:EspTypeGuid -AssignDriveLetter
    $disk = Assert-OwnDisk -Number $Number -VhdPath $VhdPath -UniqueId $id
    $win = $disk | New-Partition -UseMaximumSize -GptType $script:DataTypeGuid -AssignDriveLetter
    $disk = Assert-OwnDisk -Number $Number -VhdPath $VhdPath -UniqueId $id
    foreach ($part in $esp, $win) { Assert-PartitionOnDisk -Disk $disk -Partition $part }
    $null = Format-Volume -Partition $esp -FileSystem FAT32 -NewFileSystemLabel 'System' -Confirm:$false
    $null = Format-Volume -Partition $win -FileSystem NTFS -NewFileSystemLabel 'Windows' -Confirm:$false
    return [pscustomobject]@{
        Esp = "$($esp.DriveLetter):\"; Windows = "$($win.DriveLetter):\"; UniqueId = $id
        EspPartitionId = $esp.UniqueId; WindowsPartitionId = $win.UniqueId
    }
}

function Assert-DriveIsBuildPartition {
    # A drive letter is a name that can move: before DISM, bcdboot or the staging
    # copy writes through one, it must still be the partition this run made on
    # this run's disk.
    param([string]$Drive, [int]$Number, [string]$VhdPath, [string]$DiskId, [string]$PartitionId)
    $disk = Assert-OwnDisk -Number $Number -VhdPath $VhdPath -UniqueId $DiskId
    $part = @($disk | Get-Partition | Where-Object { $_.UniqueId -eq $PartitionId })
    if ($part.Count -ne 1) { throw "refusing drive ${Drive}: the partition this build made is no longer on its disk" }
    if ("$($part[0].DriveLetter):" -ne $Drive.Substring(0, 2)) { throw "refusing drive ${Drive}: it is no longer the partition this build made (its letter moved)" }
}

function Assert-PartitionOnDisk {
    # A drive letter or a format is only applied to a partition that is on the disk the gate passed.
    param($Disk, $Partition)
    $found = @($Disk | Get-Partition | Where-Object { $_.UniqueId -eq $Partition.UniqueId })
    if ($found.Count -ne 1) { throw "refusing partition $($Partition.PartitionNumber): it is not on the disk this build made" }
}

function Dismount-VhdQuietly {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return }
    try {
        if ((Get-VHD -Path $Path -ErrorAction Stop).Attached) { Dismount-VHD -Path $Path -ErrorAction Stop }
    }
    catch { Write-Warning "could not detach ${Path}: $_" }
}

function Get-VMList {
    # Every VM on the host, from one clean read. Hyper-V fails the whole listing
    # (ObjectNotFound) when another VM is deleted while it reads, which other
    # guests on the PC do at any time, so a failed read is tried again; only five
    # failures in a row are the error.
    for ($attempt = 1; ; $attempt++) {
        try { return @(Get-VM -ErrorAction Stop) }
        catch {
            if ($attempt -ge 5) { throw }
            Start-Sleep -Milliseconds 500
        }
    }
}

function Get-WindowsPartitionRoot {
    # Mounts the finished disk read-only and returns the Windows volume's drive letter.
    param([string]$VhdPath)
    $vhd = Mount-VHD -Path $VhdPath -ReadOnly -NoDriveLetter -PassThru
    $number = (Get-VHD -Path $VhdPath).DiskNumber
    $disk = Assert-OwnDisk -Number $number -VhdPath $VhdPath
    $id = $disk.UniqueId
    $part = $disk | Get-Partition | Where-Object { $_.Type -eq 'Basic' } | Sort-Object Size -Descending | Select-Object -First 1
    if (-not $part) { throw 'the finished disk has no Windows partition' }
    $disk = Assert-OwnDisk -Number $number -VhdPath $VhdPath -UniqueId $id
    Assert-PartitionOnDisk -Disk $disk -Partition $part
    $part | Add-PartitionAccessPath -AssignDriveLetter
    $letter = ($disk | Get-Partition | Where-Object { $_.UniqueId -eq $part.UniqueId }).DriveLetter
    if (-not $letter) { throw 'the finished disk mounted without a drive letter' }
    return [pscustomobject]@{ Root = "${letter}:\"; Vhd = $vhd }
}

function Invoke-BuildImage {
    param(
        [string]$IsoPath, [string]$AgentPath, [string]$OutputDirectory, [string]$ArchiveName,
        [string]$Edition, [string]$Locale, [string]$TimeZone, [int]$FinishTimeoutMinutes, [switch]$KeepOnFailure
    )
    $out = Resolve-LocalPath -Path $OutputDirectory
    $archive = Join-Path $out $ArchiveName
    $id = [Guid]::NewGuid().ToString('N').Substring(0, 8)
    $work = Join-Path $out "build-$id"
    $vhd = Join-Path $work 'windows.vhdx'
    $vmName = "backroom-build-$id"
    $iso = $null
    $vm = $null
    $succeeded = $false
    $failure = $null

    $null = New-Item -ItemType Directory -Force -Path $work
    try {
        Write-Step "mounting the ISO read-only: $IsoPath"
        Mount-IsoReadOnly -Path $IsoPath -Mount ([ref]$iso)
        $src = Find-Edition -IsoRoot $iso.Root -Edition $Edition -WorkDirectory $work
        Write-Step "edition '$Edition' is index $($src.Index) of $($src.Wim), Windows $($src.Version)"

        Write-Step "making the 64 GiB dynamic VHDX: $vhd"
        $null = New-VHD -Path $vhd -SizeBytes $script:DiskSizeBytes -Dynamic -BlockSizeBytes 1MB
        $null = Mount-VHD -Path $vhd -NoDriveLetter -PassThru
        $number = (Get-VHD -Path $vhd).DiskNumber
        $letters = Initialize-BuildDisk -Number $number -VhdPath $vhd
        $null = Assert-OwnDisk -Number $number -VhdPath $vhd -UniqueId $letters.UniqueId
        $checkWindows = { Assert-DriveIsBuildPartition -Drive $letters.Windows -Number $number -VhdPath $vhd -DiskId $letters.UniqueId -PartitionId $letters.WindowsPartitionId }
        $checkEsp = { Assert-DriveIsBuildPartition -Drive $letters.Esp -Number $number -VhdPath $vhd -DiskId $letters.UniqueId -PartitionId $letters.EspPartitionId }

        $scratch = Join-Path $work 'dism-scratch'
        $null = New-Item -ItemType Directory -Force -Path $scratch
        & $checkWindows
        Write-Step "applying '$Edition' to $($letters.Windows) (Expand-WindowsImage)"
        $null = Expand-WindowsImage -ImagePath $src.Wim -Index $src.Index -ApplyPath $letters.Windows -ScratchDirectory $scratch -LogPath (Join-Path $work 'dism.log')

        Write-Step 'writing the UEFI boot files (bcdboot)'
        & $checkWindows
        & $checkEsp
        $null = Invoke-Native -File (Join-Path $env:SystemRoot 'System32\bcdboot.exe') -Arguments @((Join-Path $letters.Windows 'Windows'), '/s', $letters.Esp.Substring(0, 2), '/f', 'UEFI')
        # bcdboot is a separate program: the letter is checked again before this script writes through it.
        & $checkEsp
        # A new Hyper-V VM starts with no boot entry in its firmware variables, so
        # the firmware falls back to this path.
        $fallback = Join-Path $letters.Esp 'EFI\BOOT'
        $null = New-Item -ItemType Directory -Force -Path $fallback
        Copy-Item -LiteralPath (Join-Path $letters.Esp 'EFI\Microsoft\Boot\bootmgfw.efi') -Destination (Join-Path $fallback 'BOOTX64.EFI') -Force

        Write-Step 'staging the agent, the scripts and the answer file'
        & $checkWindows
        # Install-Agent.ps1 copies every *.ps1 beside it into C:\backroom, so the
        # build-only finisher lives in a folder of its own and never ships.
        $stage = Join-Path $letters.Windows 'backroom-setup'
        $null = New-Item -ItemType Directory -Force -Path $stage
        Copy-Item -LiteralPath $AgentPath -Destination (Join-Path $stage 'backroom-agent-amd64.exe')
        Copy-Item -LiteralPath (Join-Path $script:ArmScripts 'Install-Agent.ps1') -Destination $stage
        Copy-Item -LiteralPath (Join-Path $script:ArmScripts 'Disable-AutomaticUpdates.ps1') -Destination $stage
        Copy-Item -LiteralPath (Join-Path $script:ArmScripts 'Disable-DisplayTimeout.ps1') -Destination $stage
        $finish = Join-Path $letters.Windows 'backroom-finish'
        $null = New-Item -ItemType Directory -Force -Path $finish
        Copy-Item -LiteralPath (Join-Path $script:ScriptRoot 'scripts\Finish-Image.ps1') -Destination $finish
        # Windows runs SetupComplete.cmd as SYSTEM when first-boot setup ends, before any logon.
        $setupScripts = Join-Path $letters.Windows 'Windows\Setup\Scripts'
        $null = New-Item -ItemType Directory -Force -Path $setupScripts
        [IO.File]::WriteAllText((Join-Path $setupScripts 'SetupComplete.cmd'), "@echo off`r`npowershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\backroom-finish\Finish-Image.ps1`r`n", (New-Object Text.ASCIIEncoding))
        $panther = Join-Path $letters.Windows 'Windows\Panther'
        $null = New-Item -ItemType Directory -Force -Path $panther
        [IO.File]::WriteAllText((Join-Path $panther 'unattend.xml'), (Get-AnswerFileText -Password (Get-RandomPassword) -Locale $Locale -TimeZone $TimeZone), (New-Object Text.UTF8Encoding($false)))

        Write-Step 'detaching the VHDX and the ISO'
        Dismount-VHD -Path $vhd
        if (-not $iso.WasMounted) {
            Dismount-DiskImage -ImagePath $iso.Path -ErrorAction Stop | Out-Null
            if ((Get-DiskImage -ImagePath $iso.Path -ErrorAction Stop).Attached) { throw "the ISO is still attached: $($iso.Path)" }
        }
        $iso = $null

        Write-Step "booting it once in the temporary VM $vmName (no network); finishing takes several minutes"
        $vmDir = Join-Path $work 'vm'
        $vm = New-VM -Name $vmName -Generation 2 -MemoryStartupBytes 4GB -VHDPath $vhd -Path $vmDir
        Set-VM -VM $vm -ProcessorCount 2 -StaticMemory -CheckpointType Disabled -AutomaticStopAction TurnOff
        Get-VMNetworkAdapter -VM $vm | Remove-VMNetworkAdapter
        # Secure Boot off, as backroom's own guests (internal/hyperv/powershell.go).
        Set-VMFirmware -VM $vm -EnableSecureBoot Off
        Start-VM -VM $vm
        $deadline = [DateTime]::UtcNow.AddMinutes($FinishTimeoutMinutes)
        $lastNote = [DateTime]::UtcNow
        while ((Get-VM -Id $vm.Id).State -ne 'Off') {
            if ([DateTime]::UtcNow -gt $deadline) { throw "the temporary VM did not shut down within $FinishTimeoutMinutes minutes (-FinishTimeoutMinutes); the finishing script runs from SetupComplete.cmd, which Windows skips on a non-Enterprise edition installed with an OEM key" }
            if (([DateTime]::UtcNow - $lastNote).TotalMinutes -ge 2) {
                Write-Step "still finishing (VM state $((Get-VM -Id $vm.Id).State))"
                $lastNote = [DateTime]::UtcNow
            }
            Start-Sleep -Seconds 10
        }
        Write-Step 'the VM shut itself down'
        Remove-VM -VM $vm -Force
        $vm = $null

        Write-Step 'checking the finished disk read-only'
        $mounted = Get-WindowsPartitionRoot -VhdPath $vhd
        try {
            $root = $mounted.Root
            foreach ($log in 'Windows\Temp\backroom-finish.log', 'Windows\Temp\backroom-finish.failed') {
                if (Test-Path -LiteralPath (Join-Path $root $log)) { Copy-Item -LiteralPath (Join-Path $root $log) -Destination (Join-Path $work (Split-Path -Leaf $log)) }
            }
            if (Test-Path -LiteralPath (Join-Path $root 'Windows\Temp\backroom-finish.failed')) {
                throw ('the guest reported: ' + (Get-Content -LiteralPath (Join-Path $root 'Windows\Temp\backroom-finish.failed') -Raw))
            }
            foreach ($must in 'backroom\finish.ok', 'backroom\backroom-agent.exe') {
                if (-not (Test-Path -LiteralPath (Join-Path $root $must))) { throw "the finished disk lacks $must; read backroom-finish.log in the work folder with -KeepOnFailure" }
            }
            foreach ($mustNot in 'backroom-setup', 'backroom-finish', 'backroom\Finish-Image.ps1', 'Windows\Setup\Scripts\SetupComplete.cmd', 'Windows\Panther\unattend.xml', 'Windows\Panther\Unattend') {
                if (Test-Path -LiteralPath (Join-Path $root $mustNot)) { throw "the finished disk still has $mustNot" }
            }
            Write-Step 'compacting the disk'
            Optimize-VHD -Path $vhd -Mode Full
        }
        finally { Dismount-VhdQuietly -Path $vhd }

        Write-Step "writing the archive: $archive"
        [IO.File]::WriteAllText((Join-Path $work 'manifest.json'), (Get-ManifestText), (New-Object Text.UTF8Encoding($false)))
        # Written beside its final name and moved with no replacement: a failure
        # leaves no partial archive, and one that appeared meanwhile is never overwritten.
        $partial = Join-Path $work 'archive.partial'
        $null = Invoke-Native -File (Join-Path $env:SystemRoot 'System32\tar.exe') -Arguments @('-C', $work, '-czf', $partial, 'manifest.json', 'windows.vhdx')
        $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $partial).Hash.ToLowerInvariant()
        $size = (Get-Item -LiteralPath $partial).Length
        [IO.File]::Move($partial, $archive)
        Write-Step ('done: {0} ({1:N2} GiB), {2:mm\:ss} in all' -f $archive, ($size / 1GB), $script:Clock.Elapsed)
        $succeeded = $true
        return "sha256:$hash"
    }
    catch {
        $failure = $_
        throw
    }
    finally {
        # Detach everything this run attached, whatever happened above, then
        # check it is gone: a leftover VM or attached disk is reported, with the
        # work folder kept because the VM's files live in it.
        $leftovers = New-Object Collections.Generic.List[string]
        if ($vm) {
            try {
                if ((Get-VM -Id $vm.Id -ErrorAction Stop).State -ne 'Off') { Stop-VM -VM $vm -TurnOff -Force }
                Remove-VM -VM $vm -Force
            }
            catch { $leftovers.Add("the temporary VM ${vmName} could not be removed: $_") }
            # An unreadable list is not an empty one: only a clean read that lacks the VM proves it gone.
            try {
                if (@(Get-VMList | Where-Object { $_.Id -eq $vm.Id }).Count -gt 0) { $leftovers.Add("the temporary VM ${vmName} still exists") }
            }
            catch { $leftovers.Add("could not check that the temporary VM ${vmName} is gone: $_") }
        }
        Dismount-VhdQuietly -Path $vhd
        if (Test-Path -LiteralPath $vhd) {
            try {
                if ((Get-VHD -Path $vhd -ErrorAction Stop).Attached) { $leftovers.Add("the VHDX is still attached: $vhd") }
            }
            catch { $leftovers.Add("could not check that the VHDX is detached: $vhd ($_)") }
        }
        if ($iso -and -not $iso.WasMounted) {
            try {
                if ((Get-DiskImage -ImagePath $iso.Path -ErrorAction Stop).Attached) { Dismount-DiskImage -ImagePath $iso.Path -ErrorAction Stop | Out-Null }
                if ((Get-DiskImage -ImagePath $iso.Path -ErrorAction Stop).Attached) { $leftovers.Add("the ISO is still attached: $($iso.Path)") }
            }
            catch { $leftovers.Add("could not detach or check the ISO: $_") }
        }
        if ($leftovers.Count -eq 0 -and ($succeeded -or -not $KeepOnFailure)) {
            if (-not $succeeded) {
                # Keep what the guest logged: the work folder goes, the log is the reason.
                foreach ($log in 'backroom-finish.log', 'backroom-finish.failed', 'dism.log') {
                    if (Test-Path -LiteralPath (Join-Path $work $log)) { Copy-Item -LiteralPath (Join-Path $work $log) -Destination (Join-Path $out "$id-$log") -ErrorAction SilentlyContinue }
                }
            }
            try { Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction Stop }
            catch { $leftovers.Add("the work folder could not be removed: $work ($_)") }
            if (Test-Path -LiteralPath $work) { $leftovers.Add("the work folder is still there: $work") }
        }
        if ($leftovers.Count -gt 0) { Write-Warning "the work folder is kept, with the temporary VM's files: $work" }
        elseif (-not $succeeded -and $KeepOnFailure) { Write-Warning "the work folder is kept for debugging: $work" }
        if ($leftovers.Count -gt 0) {
            $first = if ($failure) { "$($failure.Exception.Message); " } else { '' }
            throw ("${first}cleanup is incomplete: " + ($leftovers -join '; '))
        }
    }
}
function Invoke-Main {
    param(
        [string]$IsoPath, [string]$AgentPath, [string]$OutputDirectory, [string]$ArchiveName, [string]$Edition,
        [string]$Locale, [string]$TimeZone, [int]$FinishTimeoutMinutes, [int]$MinFreeGiB, [bool]$Check, [bool]$KeepOnFailure
    )
    $problems = Get-BuildProblem -IsoPath $IsoPath -AgentPath $AgentPath -OutputDirectory $OutputDirectory `
        -ArchiveName $ArchiveName -Edition $Edition -MinFreeGiB $MinFreeGiB -ScriptRoot $script:ScriptRoot -ArmScripts $script:ArmScripts
    if ($Check) {
        if ($problems.Count -eq 0) {
            Write-Output 'ok: the host and the inputs are ready; nothing was created or changed'
            Write-Output "the build would write: $(Join-Path (Resolve-LocalPath -Path $OutputDirectory) $ArchiveName)"
            return
        }
        foreach ($p in $problems) { Write-Output "missing: $p" }
        $script:ExitCode = 1
        return
    }
    if ($problems.Count -gt 0) {
        foreach ($p in $problems) { [Console]::Error.WriteLine("refused: $p") }
        $script:ExitCode = 1
        return
    }
    $resolvedOutput = Resolve-LocalPath -Path $OutputDirectory
    $null = New-Item -ItemType Directory -Force -Path $resolvedOutput
    Write-Output (Invoke-BuildImage -IsoPath (Resolve-LocalPath -Path $IsoPath) -AgentPath (Resolve-LocalPath -Path $AgentPath) -OutputDirectory $resolvedOutput `
            -ArchiveName $ArchiveName -Edition $Edition -Locale $Locale -TimeZone $TimeZone `
            -FinishTimeoutMinutes $FinishTimeoutMinutes -KeepOnFailure:$KeepOnFailure)
}

# Dot-sourcing the file (the tests do) loads the functions and runs nothing.
if ($MyInvocation.InvocationName -ne '.') {
    $script:ExitCode = 0
    try {
        Invoke-Main -IsoPath $IsoPath -AgentPath $AgentPath -OutputDirectory $OutputDirectory -ArchiveName $ArchiveName -Edition $Edition `
            -Locale $Locale -TimeZone $TimeZone -FinishTimeoutMinutes $FinishTimeoutMinutes -MinFreeGiB $MinFreeGiB -Check $Check.IsPresent -KeepOnFailure $KeepOnFailure.IsPresent
        exit $script:ExitCode
    }
    catch {
        [Console]::Error.WriteLine("failed: $($_.Exception.Message)")
        exit 1
    }
}
