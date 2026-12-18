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
     first-run setup and runs Finish-Image.ps1 at first logon.
  5. Boots the disk once in a temporary Hyper-V VM with no network. Inside it
     Disable-AutomaticUpdates.ps1 and Install-Agent.ps1 -Channel com1 run, the
     build account is locked and the VM shuts down.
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
$script:MsrTypeGuid = '{e3c9e316-0b5c-4db8-817d-f92df00215ae}'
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

function Test-UnsafeOutputDirectory {
    # A drive root, or a folder Windows owns, is never a place to write a build.
    param([string]$Path)
    $full = [IO.Path]::GetFullPath($Path).TrimEnd('\')
    if ($full -match '^[A-Za-z]:$' -or $full.StartsWith('\\')) { return "is a drive root or a network share: $Path" }
    foreach ($var in 'SystemRoot', 'ProgramFiles', 'ProgramFiles(x86)', 'ProgramData') {
        $dir = [Environment]::GetEnvironmentVariable($var)
        if ($dir -and ($full -ieq $dir.TrimEnd('\') -or $full.StartsWith($dir.TrimEnd('\') + '\', [StringComparison]::OrdinalIgnoreCase))) {
            return "is inside $dir"
        }
    }
    return $null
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
    if ($Edition -eq '') { $problems.Add('-Edition is empty') }

    if (-not $IsoPath) { $problems.Add('missing -IsoPath: the Windows 11 x64 ISO you downloaded') }
    elseif (-not (Test-Path -LiteralPath $IsoPath -PathType Leaf)) { $problems.Add("-IsoPath is not a file: $IsoPath") }
    elseif ($IsoPath -notlike '*.iso') { $problems.Add("-IsoPath is not an .iso file: $IsoPath") }
    elseif (([IO.Path]::GetFullPath($IsoPath)).StartsWith('\\')) { $problems.Add("-IsoPath is on a network share; copy the ISO to a local disk: $IsoPath") }

    if (-not $AgentPath) { $problems.Add('missing -AgentPath: bin/backroom-agent-amd64.exe from make agent-windows-amd64') }
    elseif (-not (Test-Path -LiteralPath $AgentPath -PathType Leaf)) { $problems.Add("-AgentPath is not a file: $AgentPath") }
    else {
        $machine = Get-PeMachine -Path $AgentPath
        if ($null -eq $machine) { $problems.Add("-AgentPath is not a Windows program: $AgentPath") }
        elseif ($machine -ne 0x8664) { $problems.Add(('-AgentPath is not an x64 program (machine 0x{0:X4}); build it with make agent-windows-amd64' -f $machine)) }
    }

    foreach ($name in 'Install-Agent.ps1', 'Disable-AutomaticUpdates.ps1') {
        if (-not (Test-Path -LiteralPath (Join-Path $ArmScripts $name))) { $problems.Add("missing $name in $ArmScripts") }
    }
    if (-not (Test-Path -LiteralPath (Join-Path $ScriptRoot 'scripts\Finish-Image.ps1'))) { $problems.Add("missing scripts\Finish-Image.ps1 in $ScriptRoot") }

    if ($ArchiveName -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]*\.(tar\.gz|tgz)$') {
        $problems.Add("-ArchiveName must be a plain file name ending in .tar.gz or .tgz: $ArchiveName")
    }
    if (-not $OutputDirectory) { $problems.Add('missing -OutputDirectory: the folder that receives the archive') }
    else {
        $unsafe = Test-UnsafeOutputDirectory -Path $OutputDirectory
        if ($unsafe) { $problems.Add("-OutputDirectory $unsafe") }
        elseif (Test-Path -LiteralPath $OutputDirectory -PathType Leaf) { $problems.Add("-OutputDirectory is a file: $OutputDirectory") }
        else {
            $full = [IO.Path]::GetFullPath($OutputDirectory)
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
    # first boot: specialize and oobeSystem. A throwaway password for the
    # built-in Administrator lets Windows log it on once, to run Finish-Image.ps1.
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
      <AutoLogon>
        <Enabled>true</Enabled>
        <LogonCount>1</LogonCount>
        <Username>Administrator</Username>
        <Password>
          <Value>$Password</Value>
          <PlainText>true</PlainText>
        </Password>
      </AutoLogon>
      <FirstLogonCommands>
        <SynchronousCommand wcm:action="add">
          <Order>1</Order>
          <CommandLine>powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\backroom-setup\Finish-Image.ps1</CommandLine>
          <Description>Install the backroom agent and finish the image</Description>
        </SynchronousCommand>
      </FirstLogonCommands>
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
    param([int]$Number, [string]$VhdPath, [switch]$Blank)
    $disk = Get-Disk -Number $Number -ErrorAction Stop
    $want = [IO.Path]::GetFullPath($VhdPath)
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
    param([string]$Path)
    $before = Get-DiskImage -ImagePath $Path -ErrorAction Stop
    $image = Mount-DiskImage -ImagePath $Path -Access ReadOnly -PassThru
    $letter = ($image | Get-Volume).DriveLetter
    if (-not $letter) { throw "the ISO mounted without a drive letter: $Path" }
    return [pscustomobject]@{ Path = $Path; Root = "${letter}:\"; WasMounted = [bool]$before.Attached }
}

function Find-Edition {
    # Returns the install.wim (or install.esd) path and the index of the edition.
    param([string]$IsoRoot, [string]$Edition)
    $wim = Join-Path $IsoRoot 'sources\install.wim'
    if (-not (Test-Path -LiteralPath $wim)) { $wim = Join-Path $IsoRoot 'sources\install.esd' }
    if (-not (Test-Path -LiteralPath $wim)) { throw 'the ISO has no sources\install.wim or install.esd: it is not a Windows installation ISO' }
    $images = @(Get-WindowsImage -ImagePath $wim)
    $match = $images | Where-Object { $_.ImageName -ieq $Edition } | Select-Object -First 1
    if (-not $match) {
        throw ("the ISO has no edition named '$Edition'. It has: " + (($images | ForEach-Object { "'$($_.ImageName)'" }) -join ', '))
    }
    $detail = Get-WindowsImage -ImagePath $wim -Index $match.ImageIndex
    if ($detail.Architecture -ne 9) { throw "the ISO's '$Edition' is not x64 (architecture code $($detail.Architecture)); this build makes the Windows 11 x64 image" }
    if ($detail.Version -and ([version]$detail.Version).Build -lt 22000) { throw "the ISO's '$Edition' is Windows build $($detail.Version), older than Windows 11 (22000)" }
    return [pscustomobject]@{ Wim = $wim; Index = $match.ImageIndex; Version = [string]$detail.Version }
}

function Initialize-BuildDisk {
    # Partitions the blank VHDX: EFI 260 MB (FAT32), MSR 16 MB, Windows (NTFS) for the rest.
    param([int]$Number, [string]$VhdPath)
    $null = Assert-OwnDisk -Number $Number -VhdPath $VhdPath -Blank
    Initialize-Disk -Number $Number -PartitionStyle GPT
    $null = Assert-OwnDisk -Number $Number -VhdPath $VhdPath
    $esp = New-Partition -DiskNumber $Number -Size 260MB -GptType $script:EspTypeGuid -AssignDriveLetter
    $null = New-Partition -DiskNumber $Number -Size 16MB -GptType $script:MsrTypeGuid
    $win = New-Partition -DiskNumber $Number -UseMaximumSize -GptType $script:DataTypeGuid -AssignDriveLetter
    $null = Format-Volume -Partition $esp -FileSystem FAT32 -NewFileSystemLabel 'System' -Confirm:$false
    $null = Format-Volume -Partition $win -FileSystem NTFS -NewFileSystemLabel 'Windows' -Confirm:$false
    return [pscustomobject]@{ Esp = "$($esp.DriveLetter):\"; Windows = "$($win.DriveLetter):\" }
}

function Dismount-VhdQuietly {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return }
    try {
        if ((Get-VHD -Path $Path -ErrorAction Stop).Attached) { Dismount-VHD -Path $Path -ErrorAction Stop }
    }
    catch { Write-Warning "could not detach ${Path}: $_" }
}

function Get-WindowsPartitionRoot {
    # Mounts the finished disk read-only and returns the Windows volume's drive letter.
    param([string]$VhdPath)
    $vhd = Mount-VHD -Path $VhdPath -ReadOnly -NoDriveLetter -PassThru
    $number = (Get-VHD -Path $VhdPath).DiskNumber
    $null = Assert-OwnDisk -Number $number -VhdPath $VhdPath
    $part = Get-Partition -DiskNumber $number | Where-Object { $_.Type -eq 'Basic' } | Sort-Object Size -Descending | Select-Object -First 1
    if (-not $part) { throw 'the finished disk has no Windows partition' }
    Add-PartitionAccessPath -DiskNumber $number -PartitionNumber $part.PartitionNumber -AssignDriveLetter
    $letter = (Get-Partition -DiskNumber $number -PartitionNumber $part.PartitionNumber).DriveLetter
    if (-not $letter) { throw 'the finished disk mounted without a drive letter' }
    return [pscustomobject]@{ Root = "${letter}:\"; Vhd = $vhd }
}

function Invoke-BuildImage {
    param(
        [string]$IsoPath, [string]$AgentPath, [string]$OutputDirectory, [string]$ArchiveName,
        [string]$Edition, [string]$Locale, [string]$TimeZone, [int]$FinishTimeoutMinutes, [switch]$KeepOnFailure
    )
    $out = [IO.Path]::GetFullPath($OutputDirectory)
    $archive = Join-Path $out $ArchiveName
    $id = [Guid]::NewGuid().ToString('N').Substring(0, 8)
    $work = Join-Path $out "build-$id"
    $vhd = Join-Path $work 'windows.vhdx'
    $vmName = "backroom-build-$id"
    $iso = $null
    $vm = $null
    $succeeded = $false

    $null = New-Item -ItemType Directory -Force -Path $work
    try {
        Write-Step "mounting the ISO read-only: $IsoPath"
        $iso = Mount-IsoReadOnly -Path $IsoPath
        $src = Find-Edition -IsoRoot $iso.Root -Edition $Edition
        Write-Step "edition '$Edition' is index $($src.Index) of $($src.Wim), Windows $($src.Version)"

        Write-Step "making the 64 GiB dynamic VHDX: $vhd"
        $null = New-VHD -Path $vhd -SizeBytes $script:DiskSizeBytes -Dynamic -BlockSizeBytes 1MB
        $null = Mount-VHD -Path $vhd -NoDriveLetter -PassThru
        $number = (Get-VHD -Path $vhd).DiskNumber
        $letters = Initialize-BuildDisk -Number $number -VhdPath $vhd
        $null = Assert-OwnDisk -Number $number -VhdPath $vhd

        $scratch = Join-Path $work 'dism-scratch'
        $null = New-Item -ItemType Directory -Force -Path $scratch
        Write-Step "applying '$Edition' to $($letters.Windows) (Expand-WindowsImage)"
        $null = Expand-WindowsImage -ImagePath $src.Wim -Index $src.Index -ApplyPath $letters.Windows -ScratchDirectory $scratch -LogPath (Join-Path $work 'dism.log')

        Write-Step 'writing the UEFI boot files (bcdboot)'
        $null = Invoke-Native -File (Join-Path $env:SystemRoot 'System32\bcdboot.exe') -Arguments @((Join-Path $letters.Windows 'Windows'), '/s', $letters.Esp.Substring(0, 2), '/f', 'UEFI')
        # A new Hyper-V VM starts with no boot entry in its firmware variables, so
        # the firmware falls back to this path.
        $fallback = Join-Path $letters.Esp 'EFI\BOOT'
        $null = New-Item -ItemType Directory -Force -Path $fallback
        Copy-Item -LiteralPath (Join-Path $letters.Esp 'EFI\Microsoft\Boot\bootmgfw.efi') -Destination (Join-Path $fallback 'BOOTX64.EFI') -Force

        Write-Step 'staging the agent, the scripts and the answer file'
        $stage = Join-Path $letters.Windows 'backroom-setup'
        $null = New-Item -ItemType Directory -Force -Path $stage
        Copy-Item -LiteralPath $AgentPath -Destination (Join-Path $stage 'backroom-agent-amd64.exe')
        Copy-Item -LiteralPath (Join-Path $script:ArmScripts 'Install-Agent.ps1') -Destination $stage
        Copy-Item -LiteralPath (Join-Path $script:ArmScripts 'Disable-AutomaticUpdates.ps1') -Destination $stage
        Copy-Item -LiteralPath (Join-Path $script:ScriptRoot 'scripts\Finish-Image.ps1') -Destination $stage
        $panther = Join-Path $letters.Windows 'Windows\Panther'
        $null = New-Item -ItemType Directory -Force -Path $panther
        [IO.File]::WriteAllText((Join-Path $panther 'unattend.xml'), (Get-AnswerFileText -Password (Get-RandomPassword) -Locale $Locale -TimeZone $TimeZone), (New-Object Text.UTF8Encoding($false)))

        Write-Step 'detaching the VHDX and the ISO'
        Dismount-VHD -Path $vhd
        Dismount-DiskImage -ImagePath $IsoPath | Out-Null
        $iso = $null

        Write-Step "booting it once in the temporary VM $vmName (no network); finishing takes several minutes"
        $vm = New-VM -Name $vmName -Generation 2 -MemoryStartupBytes 4GB -VHDPath $vhd -Path (Join-Path $work 'vm')
        Set-VM -VM $vm -ProcessorCount 2 -StaticMemory -CheckpointType Disabled -AutomaticStopAction TurnOff
        Get-VMNetworkAdapter -VM $vm | Remove-VMNetworkAdapter
        # Secure Boot off, as backroom's own guests (internal/hyperv/powershell.go).
        Set-VMFirmware -VM $vm -EnableSecureBoot Off
        Start-VM -VM $vm
        $deadline = [DateTime]::UtcNow.AddMinutes($FinishTimeoutMinutes)
        $lastNote = [DateTime]::UtcNow
        while ((Get-VM -Id $vm.Id).State -ne 'Off') {
            if ([DateTime]::UtcNow -gt $deadline) { throw "the temporary VM did not shut down within $FinishTimeoutMinutes minutes (-FinishTimeoutMinutes)" }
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
            foreach ($mustNot in 'backroom-setup', 'Windows\Panther\unattend.xml', 'Windows\Panther\Unattend') {
                if (Test-Path -LiteralPath (Join-Path $root $mustNot)) { throw "the finished disk still has $mustNot" }
            }
            Write-Step 'compacting the disk'
            Optimize-VHD -Path $vhd -Mode Full
        }
        finally { Dismount-VhdQuietly -Path $vhd }

        Write-Step "writing the archive: $archive"
        [IO.File]::WriteAllText((Join-Path $work 'manifest.json'), (Get-ManifestText), (New-Object Text.UTF8Encoding($false)))
        $null = Invoke-Native -File (Join-Path $env:SystemRoot 'System32\tar.exe') -Arguments @('-C', $work, '-czf', $archive, 'manifest.json', 'windows.vhdx')
        $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash.ToLowerInvariant()
        $size = (Get-Item -LiteralPath $archive).Length
        Write-Step ('done: {0} ({1:N2} GiB), {2:mm\:ss} in all' -f $archive, ($size / 1GB), $script:Clock.Elapsed)
        $succeeded = $true
        return "sha256:$hash"
    }
    finally {
        # Detach everything this run attached, whatever happened above.
        if ($vm) {
            try {
                if ((Get-VM -Id $vm.Id -ErrorAction SilentlyContinue).State -ne 'Off') { Stop-VM -VM $vm -TurnOff -Force -ErrorAction SilentlyContinue }
                Remove-VM -VM $vm -Force -ErrorAction SilentlyContinue
            }
            catch { Write-Warning "could not remove the temporary VM ${vmName}: $_" }
        }
        Dismount-VhdQuietly -Path $vhd
        if ($iso -and -not $iso.WasMounted) {
            try { Dismount-DiskImage -ImagePath $iso.Path | Out-Null } catch { Write-Warning "could not detach the ISO: $_" }
        }
        if ($succeeded -or -not $KeepOnFailure) {
            if (-not $succeeded) {
                # Keep what the guest logged: the work folder goes, the log is the reason.
                foreach ($log in 'backroom-finish.log', 'backroom-finish.failed', 'dism.log') {
                    if (Test-Path -LiteralPath (Join-Path $work $log)) { Copy-Item -LiteralPath (Join-Path $work $log) -Destination (Join-Path $out "$id-$log") -ErrorAction SilentlyContinue }
                }
            }
            Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
        }
        else { Write-Warning "the work folder is kept for debugging: $work" }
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
            Write-Output "the build would write: $(Join-Path ([IO.Path]::GetFullPath($OutputDirectory)) $ArchiveName)"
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
    $null = New-Item -ItemType Directory -Force -Path $OutputDirectory
    Write-Output (Invoke-BuildImage -IsoPath $IsoPath -AgentPath $AgentPath -OutputDirectory $OutputDirectory `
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
