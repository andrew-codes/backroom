# Tests for Build-HyperVImage.ps1: its arguments, its refusals, the files it
# writes for the guest, and (on a Hyper-V host, elevated) that it never touches
# a disk other than its own VHDX and leaves nothing attached after a failure.
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File images\windows-amd64\Test-BuildHyperVImage.ps1
#
# Runs in Windows PowerShell 5.1. Exit code 0 when every test passed. Tests
# that need an elevated Hyper-V host say SKIP when the host is not one; they
# never pass by skipping. Origin of each intent: the task's own words (refuse
# anything but the virtual disk it made, detach on every failure, -Check changes
# nothing, write only in the folder given).
$ErrorActionPreference = 'Stop'
$script:Here = Split-Path -Parent $MyInvocation.MyCommand.Path
$script:Build = Join-Path $script:Here 'Build-HyperVImage.ps1'
$script:Failed = 0
$script:Passed = 0
$script:Skipped = 0
$script:Work = Join-Path ([IO.Path]::GetTempPath()) ("backroom-build-tests-" + [Guid]::NewGuid().ToString('N').Substring(0, 8))
$null = New-Item -ItemType Directory -Path $script:Work

function Test-Case {
    param([string]$Name, [scriptblock]$Body)
    try {
        & $Body
        $script:Passed++
        Write-Output "PASS $Name"
    }
    catch {
        $script:Failed++
        Write-Output "FAIL $Name`: $($_.Exception.Message)"
    }
}

function Skip-Case {
    param([string]$Name, [string]$Why)
    $script:Skipped++
    Write-Output "SKIP $Name`: $Why"
}

function Assert-True {
    param($Condition, [string]$Message)
    if (-not $Condition) { throw $Message }
}

function Assert-LineHas {
    param([string[]]$Lines, [string]$Fragment)
    if (-not ($Lines | Where-Object { $_ -like "*$Fragment*" })) {
        throw "expected a line containing '$Fragment', got: $($Lines -join ' | ')"
    }
}

# A host that can run the live tests: elevated, with the Hyper-V module and service.
$script:CanRunLive = $false
try {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    $elevated = ([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    $script:CanRunLive = $elevated -and (Get-Command New-VHD -ErrorAction SilentlyContinue) -and ((Get-Service vmms -ErrorAction SilentlyContinue).Status -eq 'Running')
}
catch { $script:CanRunLive = $false }

# Real inputs: whoami.exe is an x64 program on an x64 Windows host.
$realExe = Join-Path $env:SystemRoot 'System32\whoami.exe'
$fakeIso = Join-Path $script:Work 'Win11_x64.iso'
[IO.File]::WriteAllBytes($fakeIso, (New-Object byte[] 1024))
$arm64Exe = Join-Path $script:Work 'agent-arm64.exe'
$bytes = New-Object byte[] 256
$bytes[0] = 0x4D; $bytes[1] = 0x5A; $bytes[60] = 128
$bytes[128] = 0x50; $bytes[129] = 0x45; $bytes[132] = 0x64; $bytes[133] = 0xAA
[IO.File]::WriteAllBytes($arm64Exe, $bytes)
$textFile = Join-Path $script:Work 'agent.exe'
Set-Content -Path $textFile -Value 'not a program'

function Get-Problem {
    param([hashtable]$Override = @{})
    $p = @{
        IsoPath = $fakeIso; AgentPath = $realExe; OutputDirectory = (Join-Path $script:Work 'out'); ArchiveName = 'windows-amd64.tar.gz'
        Edition = 'Windows 11 Pro'; MinFreeGiB = 1; ScriptRoot = $script:Here; ArmScripts = (Join-Path (Split-Path -Parent $script:Here) 'windows-arm64\scripts')
    }
    foreach ($k in $Override.Keys) { $p[$k] = $Override[$k] }
    return @(Get-BuildProblem @p)
}

& {
    . $script:Build
    # The host-level problems (Hyper-V on a CI runner, elevation) differ per
    # machine; the input problems below are the same everywhere.
    function Test-Elevated { return $true }

    Test-Case 'an x64 program is recognised, an ARM64 one and a text file are not' {
        Assert-True ((Get-PeMachine -Path $realExe) -eq 0x8664) 'whoami.exe should read as x64'
        Assert-True ((Get-PeMachine -Path $arm64Exe) -eq 0xAA64) 'the ARM64 header should read as 0xAA64'
        Assert-True ($null -eq (Get-PeMachine -Path $textFile)) 'a text file is no program'
    }

    Test-Case 'good inputs leave no input problem' {
        $p = Get-Problem
        $inputs = $p | Where-Object { $_ -match 'Iso|Agent|Output|Archive|Edition|\.ps1|exists|free' }
        Assert-True ($inputs.Count -eq 0) "unexpected: $($inputs -join ' | ')"
    }

    Test-Case 'network paths are refused before probing them' {
        & {
            function Test-Path {
                [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidOverwritingBuiltInCmdlets', '', Justification='The stand-in refuses network probes in this test.')]
                param([string]$LiteralPath, $PathType, $Path)
                if ($LiteralPath -like '\\*') { throw 'network path was probed' }
                Microsoft.PowerShell.Management\Test-Path @PSBoundParameters
            }
            Assert-LineHas (Get-Problem @{ IsoPath = '\\server\share\windows.iso' }) 'not on a local disk'
            Assert-LineHas (Get-Problem @{ OutputDirectory = '\\server\share\out' }) 'network share'
        }
    }

    Test-Case 'unresolvable ISO and agent paths do not hide other preflight problems' {
        $p = Get-Problem @{ IsoPath = 'NoSuchDrive:\windows.iso'; AgentPath = 'NoSuchDrive:\agent.exe'; OutputDirectory = ''; Edition = '' }
        Assert-LineHas $p '-IsoPath cannot be resolved or checked'
        Assert-LineHas $p '-AgentPath cannot be resolved or checked'
        Assert-LineHas $p '-OutputDirectory is required'
        Assert-LineHas $p '-Edition is empty'
    }

    Test-Case 'relative agent paths use the PowerShell location for checking and staging' {
        & {
            $old = [Environment]::CurrentDirectory
            Push-Location $env:SystemRoot\System32
            try {
                [Environment]::CurrentDirectory = $script:Work
                $p = Get-Problem @{ AgentPath = '.\whoami.exe' }
                Assert-True (-not ($p | Where-Object { $_ -like '*-AgentPath*' })) "unexpected agent problem: $($p -join ' | ')"
                function Get-BuildProblem { return @() }
                function Invoke-BuildImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the build arguments and returns the staged agent path.')] param($IsoPath, $AgentPath, $OutputDirectory, $ArchiveName, $Edition, $Locale, $TimeZone, $FinishTimeoutMinutes, $KeepOnFailure) return $AgentPath }
                $out = Join-Path $script:Work 'relative-agent-out'
                $staged = Invoke-Main -IsoPath $fakeIso -AgentPath '.\whoami.exe' -OutputDirectory $out -ArchiveName 'x.tar.gz' -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1 -MinFreeGiB 1 -Check $false -KeepOnFailure $false
                Assert-True ($staged -ieq $realExe) "staged agent was $staged"
            }
            finally { [Environment]::CurrentDirectory = $old; Pop-Location }
        }
    }

    Test-Case 'a failed ISO mount does not detach an attachment made by another process' {
        & {
            function Get-DiskImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param($ImagePath) return [pscustomobject]@{ Attached = $script:attached } }
            function Mount-DiskImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param($ImagePath, $Access, [switch]$PassThru) $script:attached = $true; throw 'another process attached the ISO' }
            function Dismount-DiskImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param($ImagePath) $script:dismounts++ }
            $script:attached = $false
            $script:dismounts = 0
            $out = Join-Path $script:Work 'iso-mount-rejected'
            $message = $null
            try { Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'x.tar.gz' -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1 }
            catch { $message = $_.Exception.Message }
            Assert-True ($message -like '*another process attached the ISO*') "expected mount refusal, got: $message"
            Assert-True ($script:dismounts -eq 0) 'a mount this run did not acquire must not be detached'
        }
    }

    Test-Case 'an owned ISO stays tracked when volume lookup and detachment fail' {
        & {
            function Get-DiskImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param($ImagePath) return [pscustomobject]@{ Attached = $script:attached } }
            function Mount-DiskImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param($ImagePath, $Access, [switch]$PassThru) $script:attached = $true; return [pscustomobject]@{ Attached = $true } }
            function Get-Volume { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param([Parameter(ValueFromPipeline)]$InputObject) process { throw 'volume lookup failed' } }
            function Dismount-DiskImage { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='The stand-in accepts the cmdlet arguments.')] [CmdletBinding()] param($ImagePath) }
            $script:attached = $false
            $out = Join-Path $script:Work 'iso-failure'
            $message = $null
            try { Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'x.tar.gz' -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1 }
            catch { $message = $_.Exception.Message }
            Assert-True ($message -like '*volume lookup failed*' -and $message -like '*ISO is still attached*') "expected both failures, got: $message"
            Assert-True (@(Get-ChildItem -LiteralPath $out -Directory -Filter 'build-*').Count -eq 1) 'the work folder must be kept until detachment is confirmed'
        }
    }

    Test-Case 'missing arguments are each named' {
        $p = Get-Problem @{ IsoPath = ''; AgentPath = ''; OutputDirectory = '' }
        Assert-LineHas $p '-IsoPath is required'
        Assert-LineHas $p '-AgentPath is required'
        Assert-LineHas $p '-OutputDirectory is required'
    }

    Test-Case 'an ISO that is not there, or not an .iso, is refused' {
        Assert-LineHas (Get-Problem @{ IsoPath = (Join-Path $script:Work 'nope.iso') }) '-IsoPath is not a file'
        Assert-LineHas (Get-Problem @{ IsoPath = $textFile }) '-IsoPath is not an .iso file'
    }

    Test-Case 'an agent that is ARM64, or no program, is refused' {
        Assert-LineHas (Get-Problem @{ AgentPath = $arm64Exe }) 'not an x64 program (machine 0xAA64)'
        Assert-LineHas (Get-Problem @{ AgentPath = $textFile }) 'not a Windows program'
    }

    Test-Case 'an existing archive is never overwritten' {
        $dir = Join-Path $script:Work 'has-archive'
        $null = New-Item -ItemType Directory -Path $dir
        Set-Content -Path (Join-Path $dir 'windows-amd64.tar.gz') -Value 'old'
        Assert-LineHas (Get-Problem @{ OutputDirectory = $dir }) 'already exists'
    }

    Test-Case 'an output folder that is a drive root or a Windows folder is refused' {
        Assert-LineHas (Get-Problem @{ OutputDirectory = 'C:\' }) 'drive root'
        Assert-LineHas (Get-Problem @{ OutputDirectory = (Join-Path $env:SystemRoot 'Temp\x') }) 'is inside'
        Assert-LineHas (Get-Problem @{ OutputDirectory = $textFile }) 'is a file'
    }

    Test-Case 'an archive name that climbs out of the folder is refused' {
        Assert-LineHas (Get-Problem @{ ArchiveName = '..\evil.tar.gz' }) '-ArchiveName must be a plain file name'
        Assert-LineHas (Get-Problem @{ ArchiveName = 'image.zip' }) '-ArchiveName must be a plain file name'
    }

    Test-Case 'too little free space is refused with the numbers' {
        Assert-LineHas (Get-Problem @{ MinFreeGiB = 4000000 }) 'GiB free; the build needs 4000000 GiB'
    }

    Test-Case 'not elevated is refused' {
        function Test-Elevated { return $false }
        Assert-LineHas (Get-Problem) 'not elevated'
    }

    # Rule (the task's safety rule): the build writes to a disk only when it is
    # the file-backed virtual disk of the VHDX this run made, of that size and,
    # for the first write, still blank. Every case below is typed by hand from
    # that sentence; the stand-in Get-Disk only supplies the facts the gate reads.
    # Sizes: 68719476736 is 64 GiB, the size the guide promises.
    Test-Case 'the disk gate accepts the disk this run made and refuses each other disk' {
        $mine = Join-Path $script:Work 'mine.vhdx'
        $other = Join-Path $script:Work 'other.vhdx'
        $script:fakeDisk = $null
        function Get-Disk { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='A stand-in that accepts the real cmdlet parameters.')] [CmdletBinding()] param([int]$Number) return $script:fakeDisk }
        $cases = @(
            @{ Why = 'the disk this run made, blank';                 Bus = 'File Backed Virtual'; Loc = $mine;                 Size = 68719476736;  Style = 'RAW'; Blank = $true;  Accept = $true }
            @{ Why = 'the same disk, later steps (not blank)';        Bus = 'File Backed Virtual'; Loc = $mine;                 Size = 68719476736;  Style = 'GPT'; Blank = $false; Accept = $true }
            @{ Why = 'the same disk, raw, later steps';               Bus = 'File Backed Virtual'; Loc = $mine;                 Size = 68719476736;  Style = 'RAW'; Blank = $false; Accept = $true }
            @{ Why = 'the same file named in other letter case';      Bus = 'File Backed Virtual'; Loc = $mine.ToUpperInvariant(); Size = 68719476736; Style = 'RAW'; Blank = $true; Accept = $true }
            @{ Why = 'partitioned disk asked for as a blank target';  Bus = 'File Backed Virtual'; Loc = $mine;                 Size = 68719476736;  Style = 'GPT'; Blank = $true;  Accept = $false }
            @{ Why = 'a SATA disk';                                   Bus = 'SATA';                Loc = '';                    Size = 68719476736;  Style = 'RAW'; Blank = $true;  Accept = $false }
            @{ Why = 'an NVMe disk of the right size';                Bus = 'NVMe';                Loc = '';                    Size = 68719476736;  Style = 'RAW'; Blank = $false; Accept = $false }
            @{ Why = 'a USB disk';                                    Bus = 'USB';                 Loc = '';                    Size = 549755813888; Style = 'GPT'; Blank = $false; Accept = $false }
            @{ Why = 'a SAS disk claiming this file';                 Bus = 'SAS';                 Loc = $mine;                 Size = 68719476736;  Style = 'RAW'; Blank = $true;  Accept = $false }
            @{ Why = 'a virtual disk backed by another file';         Bus = 'File Backed Virtual'; Loc = $other;                Size = 68719476736;  Style = 'RAW'; Blank = $true;  Accept = $false }
            @{ Why = 'a virtual disk with no location';               Bus = 'File Backed Virtual'; Loc = '';                    Size = 68719476736;  Style = 'RAW'; Blank = $false; Accept = $false }
            @{ Why = 'this file at another size (512 GiB)';           Bus = 'File Backed Virtual'; Loc = $mine;                 Size = 549755813888; Style = 'RAW'; Blank = $true;  Accept = $false }
            @{ Why = 'this file one byte short of 64 GiB';            Bus = 'File Backed Virtual'; Loc = $mine;                 Size = 68719476735;  Style = 'RAW'; Blank = $false; Accept = $false }
        )
        foreach ($c in $cases) {
            $script:fakeDisk = [pscustomobject]@{ BusType = $c.Bus; Location = $c.Loc; Size = [uint64]$c.Size; PartitionStyle = $c.Style; UniqueId = 'd1' }
            $accepted = $true
            try { $null = Assert-OwnDisk -Number 7 -VhdPath $mine -Blank:$c.Blank } catch { $accepted = $false }
            Assert-True ($accepted -eq $c.Accept) "$($c.Why): accepted=$accepted, expected $($c.Accept)"
        }
        $script:fakeDisk = [pscustomobject]@{ BusType = 'File Backed Virtual'; Location = $mine; Size = [uint64]68719476736; PartitionStyle = 'GPT'; UniqueId = 'd2' }
        $accepted = $true
        try { $null = Assert-OwnDisk -Number 7 -VhdPath $mine -UniqueId 'd1' } catch { $accepted = $false }
        Assert-True (-not $accepted) 'a disk number that now holds a disk with another identity is refused'
    }

    Test-Case 'the answer file is valid XML, escapes its inputs and names no account' {
        $xml = [xml](Get-AnswerFileText -Password 'p4ss+/=' -Locale 'en-US' -TimeZone 'A & B')
        $ns = New-Object Xml.XmlNamespaceManager($xml.NameTable)
        $ns.AddNamespace('u', 'urn:schemas-microsoft-com:unattend')
        Assert-True ($xml.SelectSingleNode('//u:TimeZone', $ns).InnerText -eq 'A & B') 'the time zone should round-trip through XML escaping'
        Assert-True ($xml.SelectSingleNode('//u:UserAccounts/u:AdministratorPassword/u:Value', $ns).InnerText -eq 'p4ss+/=') 'the password should be set once for the built-in administrator'
        # The built-in account's name is localized; the finisher finds it by SID.
        Assert-True ($null -eq $xml.SelectSingleNode('//u:Username', $ns)) 'the answer file must not name an account'
        Assert-True ($null -eq $xml.SelectSingleNode('//u:AutoLogon', $ns)) 'no autologon: SetupComplete.cmd runs the finisher'
    }

    Test-Case 'a DISM older than Windows 11 is refused with its build' {
        function Get-DismBuild { return 19041 }
        Assert-LineHas (Get-Problem) 'the DISM on this PC is build 19041'
    }

    Test-Case 'one path decides the check and the write: a relative output folder resolves against the PowerShell folder' {
        $parent = Join-Path $script:Work 'rel'
        $null = New-Item -ItemType Directory -Path $parent
        Push-Location $parent
        try {
            $resolved = Resolve-LocalPath -Path '.\img'
            Assert-True ($resolved -eq (Join-Path $parent 'img')) "resolved to $resolved"
            Assert-True ([IO.Directory]::GetCurrentDirectory() -ne $parent) 'the .NET folder must differ from the PowerShell folder for this test to mean anything'
        }
        finally { Pop-Location }
    }

    Test-Case 'an output folder whose long name cannot be confirmed is refused' {
        function Get-LongPath { throw 'cannot confirm the long name of X' }
        Assert-LineHas (Get-Problem @{ OutputDirectory = (Join-Path $script:Work 'out') }) 'cannot be confirmed as a safe folder'
    }

    Test-Case 'an 8.3 short name of a protected folder is refused as the output folder' {
        $short = (New-Object -ComObject Scripting.FileSystemObject).GetFolder($env:ProgramFiles).ShortPath
        if ($short -eq $env:ProgramFiles) { Write-Output 'note: this volume has no 8.3 names, so the alias is the real name'; return }
        Assert-True ($short -like '*~*') "expected an 8.3 alias, got $short"
        Assert-LineHas (Get-Problem @{ OutputDirectory = (Join-Path $short 'backroom\out') }) 'is inside'
    }

    Test-Case 'an output folder behind a link is refused' {
        $real = Join-Path $script:Work 'real-out'
        $link = Join-Path $script:Work 'link-out'
        $null = New-Item -ItemType Directory -Path $real
        $null = New-Item -ItemType Junction -Path $link -Target $real
        Assert-LineHas (Get-Problem @{ OutputDirectory = (Join-Path $link 'sub') }) 'reparse point'
    }

    Test-Case 'the manifest is what backroom image import reads for a Hyper-V Windows image' {
        $m = Get-ManifestText | ConvertFrom-Json
        Assert-True ($m.schema -eq 1 -and $m.arch -eq 'amd64' -and $m.os -eq 'windows') 'schema, arch and os'
        Assert-True ($m.disk -eq 'windows.vhdx' -and $m.disk_format -eq 'vhdx') 'disk and disk_format'
        Assert-True (-not (Get-ManifestText).Contains("`r")) 'manifest.json uses LF line ends'
    }
}

# The CLI as a person runs it: a child Windows PowerShell, so a real exit code and real streams.
function Invoke-Cli {
    param([string[]]$Arguments)
    $stdout = Join-Path $script:Work ('o-' + [Guid]::NewGuid().ToString('N') + '.txt')
    $stderr = Join-Path $script:Work ('e-' + [Guid]::NewGuid().ToString('N') + '.txt')
    $p = Start-Process -FilePath powershell.exe -Wait -PassThru -NoNewWindow -RedirectStandardOutput $stdout -RedirectStandardError $stderr `
        -ArgumentList (@('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', "`"$script:Build`"") + $Arguments)
    return [pscustomobject]@{ Code = $p.ExitCode; Out = @(Get-Content $stdout); Err = @(Get-Content $stderr) }
}

Test-Case '-Check names what is missing, exits 1 and creates nothing' {
    $out = Join-Path $script:Work 'check-out'
    $r = Invoke-Cli @('-Check', '-OutputDirectory', "`"$out`"")
    Assert-True ($r.Code -eq 1) "exit code $($r.Code)"
    Assert-LineHas $r.Out 'missing: -IsoPath is required'
    Assert-LineHas $r.Out 'missing: -AgentPath is required'
    Assert-True (-not (Test-Path $out)) '-Check must not create the output folder'
}

Test-Case 'a build with bad inputs is refused before anything is made' {
    $out = Join-Path $script:Work 'refused-out'
    $r = Invoke-Cli @('-IsoPath', "`"$textFile`"", '-AgentPath', "`"$arm64Exe`"", '-OutputDirectory', "`"$out`"")
    Assert-True ($r.Code -eq 1) "exit code $($r.Code)"
    Assert-LineHas $r.Err 'refused: -IsoPath is not an .iso file'
    Assert-LineHas $r.Err 'refused: -AgentPath is not an x64 program'
    Assert-True (-not (Test-Path $out)) 'a refused build must not create the output folder'
}

if (-not $script:CanRunLive) {
    foreach ($n in 'the leftover check names a VM and a disk this run left, and no other guest or disk', '-Check with good inputs changes no disk, VM or mount', 'only the disk it made passes the disk gate', 'a failure after the VHDX is attached detaches it and leaves only the folder given', 'an unreadable ISO fails cleanly', 'a disk whose identity changes after it is initialized gets no partition', 'a drive letter that is not the partition this build made is refused', 'a boot volume that changes after bcdboot gets no fallback loader') {
        Skip-Case $n 'needs an elevated Windows PowerShell on a host with Hyper-V'
    }
}
else {
    # A build in this file writes only under $script:Work: the output folders,
    # the VHDX and the temporary VM's files are there, and so is $fakeIso, the
    # one ISO it can mount. The leftover checks read only those: other guests
    # and other programs' disks on the PC come and go during a run, and
    # comparing them would fail a test for something no build here did.
    # A path is matched by the work folder's name, which is random per run,
    # because TEMP can be an 8.3 path (C:\Users\RUNNER~1 on hosted runners) and
    # a reported path can use either form.
    $script:WorkSegment = '\' + (Split-Path -Leaf $script:Work) + '\'
    function Test-InWork {
        param([string]$Path)
        return [bool]$Path -and $Path.IndexOf($script:WorkSegment, [StringComparison]::OrdinalIgnoreCase) -ge 0
    }

    function Read-HostList {
        # Hyper-V fails a whole Get-VM listing with ObjectNotFound when another
        # VM is deleted while it reads. Read again; only five failures in a row
        # are an error, never an empty list.
        param([scriptblock]$Read)
        for ($attempt = 1; ; $attempt++) {
            try { return @(& $Read) }
            catch {
                if ($attempt -ge 5) { throw }
                Start-Sleep -Milliseconds 500
            }
        }
    }

    function Get-OwnHostState {
        $own = @(Read-HostList { Get-Disk -ErrorAction Stop | Where-Object { Test-InWork $_.Location } | ForEach-Object { "attached disk $($_.Location)" } })
        $own += @(Read-HostList { Get-VM -ErrorAction Stop | Where-Object { (Test-InWork $_.Path) -or (Test-InWork $_.ConfigurationLocation) } | ForEach-Object { "VM $($_.Name) at $($_.Path)" } })
        if ((Get-DiskImage -ImagePath $fakeIso -ErrorAction SilentlyContinue).Attached) { $own += "mounted ISO $fakeIso" }
        return @($own | Sort-Object)
    }

    function Assert-NothingLeftBehind {
        param([string[]]$Before, [string]$Message)
        $after = @(Get-OwnHostState)
        $added = @($after | Where-Object { $Before -notcontains $_ })
        $removed = @($Before | Where-Object { $after -notcontains $_ })
        if ($added.Count -gt 0 -or $removed.Count -gt 0) {
            $what = @($added) + @($removed | ForEach-Object { "no longer there: $_" })
            throw "${Message}: $($what -join '; ')"
        }
    }

    function Get-OtherDiskLayout {
        # The partition style and count of every disk but the one given. A disk
        # keeps its number and identity while attached, so one another program
        # attaches or detaches meanwhile has another key in the other reading
        # and is not compared.
        param([string]$Except)
        $layout = @{}
        foreach ($d in (Read-HostList { Get-Disk -ErrorAction Stop })) {
            if ($d.UniqueId -ne $Except) { $layout["disk $($d.Number) ($($d.UniqueId))"] = "$($d.PartitionStyle) with $(@($d | Get-Partition -ErrorAction SilentlyContinue).Count) partitions" }
        }
        return $layout
    }

    Test-Case 'the leftover check names a VM and a disk this run left, and no other guest or disk' {
        $before = @(Get-OwnHostState)
        $tag = [Guid]::NewGuid().ToString('N').Substring(0, 8)
        $elsewhere = Join-Path ([IO.Path]::GetTempPath()) "backroom-other-$tag"
        $ownVhd = Join-Path $script:Work "left-$tag.vhdx"
        $otherVhd = Join-Path $elsewhere 'other.vhdx'
        $made = @()
        try {
            $null = New-Item -ItemType Directory -Path $elsewhere
            $made += New-VM -Name "backroom-left-$tag" -Generation 2 -NoVHD -Path (Join-Path $script:Work 'left-vm')
            $made += New-VM -Name "backroom-other-$tag" -Generation 2 -NoVHD -Path $elsewhere
            foreach ($p in $ownVhd, $otherVhd) {
                $null = New-VHD -Path $p -SizeBytes 64MB -Dynamic
                $null = Mount-VHD -Path $p -NoDriveLetter
            }
            $message = $null
            try { Assert-NothingLeftBehind -Before $before -Message 'left behind' } catch { $message = $_.Exception.Message }
            Assert-True ($message -like "*VM backroom-left-$tag *") "this run's VM must be named: $message"
            Assert-True ($message -like "*attached disk *left-$tag.vhdx*") "this run's attached disk must be named: $message"
            Assert-True ($message -notlike "*other-$tag*") "another guest or disk must not count: $message"
        }
        finally {
            foreach ($vm in $made) { Remove-VM -VM $vm -Force }
            foreach ($p in $ownVhd, $otherVhd) {
                if (Test-Path -LiteralPath $p) {
                    if ((Get-VHD -Path $p).Attached) { Dismount-VHD -Path $p }
                    Remove-Item -LiteralPath $p -Force
                }
            }
            Remove-Item -LiteralPath $elsewhere -Recurse -Force -ErrorAction SilentlyContinue
        }
        Assert-NothingLeftBehind -Before $before -Message 'this test left something behind'
    }

    Test-Case '-Check with good inputs changes no disk, VM or mount' {
        $out = Join-Path $script:Work 'check-ok'
        $before = @(Get-OwnHostState)
        $r = Invoke-Cli @('-Check', '-IsoPath', "`"$fakeIso`"", '-AgentPath', "`"$realExe`"", '-OutputDirectory', "`"$out`"", '-MinFreeGiB', '1')
        Assert-True ($r.Code -eq 0) "exit code $($r.Code): $($r.Out -join ' | ') $($r.Err -join ' | ')"
        Assert-LineHas $r.Out 'ok: the host and the inputs are ready'
        Assert-NothingLeftBehind -Before $before -Message 'the host changed during -Check'
        Assert-True (-not (Test-Path $out)) '-Check must not create the output folder'
    }

    Test-Case 'only the disk it made passes the disk gate' {
        & {
            . $script:Build
            $vhd = Join-Path $script:Work 'gate.vhdx'
            $null = New-VHD -Path $vhd -SizeBytes $script:DiskSizeBytes -Dynamic
            try {
                $null = Mount-VHD -Path $vhd -NoDriveLetter -PassThru
                $number = (Get-VHD -Path $vhd).DiskNumber
                $null = Assert-OwnDisk -Number $number -VhdPath $vhd -Blank
                $threw = $false
                try { $null = Assert-OwnDisk -Number $number -VhdPath (Join-Path $script:Work 'other.vhdx') } catch { $threw = $_.Exception.Message -like '*not by*' }
                Assert-True $threw 'a disk backed by another file must be refused'
                $systemDisk = (Get-Partition -DriveLetter ($env:SystemDrive.Substring(0, 1))).DiskNumber
                $threw = $false
                try { $null = Assert-OwnDisk -Number $systemDisk -VhdPath $vhd } catch { $threw = $_.Exception.Message -like 'refusing disk*' }
                Assert-True $threw 'the system disk must be refused'
                $disk = Assert-OwnDisk -Number $number -VhdPath $vhd -Blank
                $disk | Initialize-Disk -PartitionStyle GPT
                $threw = $false
                try { $null = Assert-OwnDisk -Number $number -VhdPath $vhd -Blank } catch { $threw = $_.Exception.Message -like '*already has*' }
                Assert-True $threw 'a disk that is already partitioned must be refused as a blank target'
            }
            finally {
                Dismount-VhdQuietly -Path $vhd
                Remove-Item -LiteralPath $vhd -Force -ErrorAction SilentlyContinue
            }
        }
    }

    Test-Case 'partitioning writes only to the disk it made and refuses a disk whose identity changed' {
        & {
            . $script:Build
            $vhd = Join-Path $script:Work 'caller.vhdx'
            $null = New-VHD -Path $vhd -SizeBytes $script:DiskSizeBytes -Dynamic
            try {
                $null = Mount-VHD -Path $vhd -NoDriveLetter -PassThru
                $number = (Get-VHD -Path $vhd).DiskNumber
                $systemDisk = Read-HostList { Get-Disk -ErrorAction Stop | Where-Object { $_.IsSystem } } | Select-Object -First 1
                $disk = Assert-OwnDisk -Number $number -VhdPath $vhd -Blank
                $others = Get-OtherDiskLayout -Except $disk.UniqueId
                $threw = $false
                try { $null = Assert-OwnDisk -Number $number -VhdPath $vhd -UniqueId 'not-this-disk' } catch { $threw = $_.Exception.Message -like '*identity changed*' }
                Assert-True $threw 'a disk whose identity differs from the one the gate returned must be refused'
                $letters = Initialize-BuildDisk -Number $number -VhdPath $vhd
                Assert-True ($letters.UniqueId -eq $disk.UniqueId) 'the partitioned disk is the disk the gate returned'
                $parts = @(Get-Disk -Number $number | Get-Partition)
                Assert-True ((@($parts | Where-Object { $_.Type -eq 'System' }).Count -eq 1) -and (@($parts | Where-Object { $_.Type -eq 'Basic' }).Count -eq 1)) "expected an EFI and a Windows partition on the VHDX's disk, got: $($parts.Type -join ',')"
                Assert-True ($letters.Esp -ne $letters.Windows) 'the two partitions get different drive letters'
                foreach ($letter in $letters.Esp, $letters.Windows) {
                    $diskOfLetter = (Get-Partition -DriveLetter $letter.Substring(0, 1)).DiskNumber
                    Assert-True ($diskOfLetter -eq $number) "drive $letter is on disk $diskOfLetter, not the VHDX's disk $number"
                }
                $after = Get-OtherDiskLayout -Except $disk.UniqueId
                $changed = @($others.Keys | Where-Object { $after.ContainsKey($_) -and $after[$_] -ne $others[$_] } | ForEach-Object { "$_ went from $($others[$_]) to $($after[$_])" })
                Assert-True ($changed.Count -eq 0) "another disk changed: $($changed -join '; ')"
                Assert-True ($null -ne $systemDisk) 'this host has a system disk to compare against'
            }
            finally {
                Dismount-VhdQuietly -Path $vhd
                Remove-Item -LiteralPath $vhd -Force -ErrorAction SilentlyContinue
            }
        }
    }

    Test-Case 'a disk whose identity changes after it is initialized gets no partition' {
        & {
            . $script:Build
            $vhd = Join-Path $script:Work 'swap.vhdx'
            $null = New-VHD -Path $vhd -SizeBytes $script:DiskSizeBytes -Dynamic
            try {
                $null = Mount-VHD -Path $vhd -NoDriveLetter -PassThru
                $number = (Get-VHD -Path $vhd).DiskNumber
                $script:getDiskCalls = 0
                $script:newPartitionCalls = 0
                # The first reading is the real disk; every later one is the same disk number
                # answering as a disk with another identity, as a number that was reused would.
                function Get-Disk {
                    [CmdletBinding()] param([int]$Number)
                    $script:getDiskCalls++
                    $real = Storage\Get-Disk -Number $Number
                    if ($script:getDiskCalls -le 1) { return $real }
                    return [pscustomobject]@{ BusType = $real.BusType; Location = $real.Location; Size = $real.Size; PartitionStyle = $real.PartitionStyle; UniqueId = 'another-disk' }
                }
                function New-Partition {
                    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='A stand-in that accepts the real cmdlet parameters.')]
                    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification='A stand-in for the Storage cmdlet of the same name.')]
                    [CmdletBinding()] param([Parameter(ValueFromPipeline)]$InputObject, $Size, [switch]$UseMaximumSize, $GptType, [switch]$AssignDriveLetter)
                    process { $script:newPartitionCalls++ }
                }
                $message = $null
                try { $null = Initialize-BuildDisk -Number $number -VhdPath $vhd } catch { $message = $_.Exception.Message }
                Assert-True ($message -like '*identity changed*') "expected the identity refusal, got: $message"
                Assert-True ($script:newPartitionCalls -eq 0) "New-Partition ran $($script:newPartitionCalls) time(s) on a disk that was no longer the one made"
            }
            finally {
                Dismount-VhdQuietly -Path $vhd
                Remove-Item -LiteralPath $vhd -Force -ErrorAction SilentlyContinue
            }
        }
    }

    Test-Case 'a drive letter that is not the partition this build made is refused before DISM, bcdboot or staging write through it' {
        & {
            . $script:Build
            $vhd = Join-Path $script:Work 'letters.vhdx'
            $null = New-VHD -Path $vhd -SizeBytes $script:DiskSizeBytes -Dynamic
            try {
                $null = Mount-VHD -Path $vhd -NoDriveLetter -PassThru
                $number = (Get-VHD -Path $vhd).DiskNumber
                $l = Initialize-BuildDisk -Number $number -VhdPath $vhd
                $target = @{ Number = $number; VhdPath = $vhd; DiskId = $l.UniqueId }
                Assert-DriveIsBuildPartition -Drive $l.Windows -PartitionId $l.WindowsPartitionId @target
                Assert-DriveIsBuildPartition -Drive $l.Esp -PartitionId $l.EspPartitionId @target
                $refusals = @{
                    'the system drive'                 = @{ Drive = $env:SystemDrive + '\'; PartitionId = $l.WindowsPartitionId }
                    'the other partition of this disk' = @{ Drive = $l.Esp; PartitionId = $l.WindowsPartitionId }
                    'a partition that is not on the disk' = @{ Drive = $l.Windows; PartitionId = 'not-a-partition' }
                }
                foreach ($name in $refusals.Keys) {
                    $r = $refusals[$name]
                    $threw = $false
                    try { Assert-DriveIsBuildPartition -Drive $r.Drive -PartitionId $r.PartitionId @target } catch { $threw = $_.Exception.Message -like 'refusing drive*' }
                    Assert-True $threw "$name must be refused"
                }
            }
            finally {
                Dismount-VhdQuietly -Path $vhd
                Remove-Item -LiteralPath $vhd -Force -ErrorAction SilentlyContinue
            }
        }
    }

    # Both tests below run the real build up to the temporary VM, with only the
    # ISO, bcdboot and the guest's first boot replaced (they need a real
    # Windows ISO and minutes of guest time).
    function Initialize-VmStage {
        function Mount-IsoReadOnly { param([string]$Path, [ref]$Mount) $Mount.Value = [pscustomobject]@{ Path = $Path; Root = 'X:\'; WasMounted = $true } }
        function Find-Edition { return [pscustomobject]@{ Wim = 'X:\sources\install.wim'; Index = 1; Version = '10.0.26200' } }
        function Expand-WindowsImage { }
        function Invoke-Native {
            param([string]$File, [string[]]$Arguments)
            if ($File -like '*bcdboot.exe') {
                $null = New-Item -ItemType File -Force -Path (Join-Path $Arguments[2] 'EFI\Microsoft\Boot\bootmgfw.efi')
            }
            else { & $File @Arguments }
        }
    }

    Test-Case 'a failure after the temporary VM exists removes the VM and the disk, and stages the finisher apart from the shared scripts' {
        & {
            . $script:Build
            . Initialize-VmStage
            $script:layout = $null
            function Start-VM {
                [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification='A stand-in for the Hyper-V cmdlet of the same name.')]
                param($VM)
                $vhd = (Get-VMHardDiskDrive -VM $VM).Path
                $mounted = Get-WindowsPartitionRoot -VhdPath $vhd
                try {
                    $root = $mounted.Root
                    $script:layout = [pscustomobject]@{
                        FinishInOwnFolder = Test-Path -LiteralPath (Join-Path $root 'backroom-finish\Finish-Image.ps1')
                        FinishBesideInstaller = Test-Path -LiteralPath (Join-Path $root 'backroom-setup\Finish-Image.ps1')
                        Installer = Test-Path -LiteralPath (Join-Path $root 'backroom-setup\Install-Agent.ps1')
                        Updates = Test-Path -LiteralPath (Join-Path $root 'backroom-setup\Disable-AutomaticUpdates.ps1')
                        Display = Test-Path -LiteralPath (Join-Path $root 'backroom-setup\Disable-DisplayTimeout.ps1')
                        SetupComplete = Get-Content -LiteralPath (Join-Path $root 'Windows\Setup\Scripts\SetupComplete.cmd') -Raw
                    }
                }
                finally { Dismount-VhdQuietly -Path $vhd }
                throw 'injected failure after the VM exists'
            }
            $out = Join-Path $script:Work 'vm-fail-out'
            $before = @(Get-OwnHostState)
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1
            }
            catch { $message = $_.Exception.Message }
            Assert-True ($message -like '*injected failure after the VM exists*') "expected the injected failure, got: $message"
            Assert-True ($message -notlike '*cleanup is incomplete*') "cleanup should have completed: $message"
            Assert-NothingLeftBehind -Before $before -Message 'a disk, VM or mount was left behind'
            Assert-True ($script:layout.FinishInOwnFolder -and -not $script:layout.FinishBesideInstaller) 'the finisher must be staged apart from the scripts Install-Agent.ps1 copies into the guest'
            Assert-True ($script:layout.Installer -and $script:layout.Updates -and $script:layout.Display) 'the shared installer, update and display scripts are staged'
            Assert-True ($script:layout.SetupComplete -like '*C:\backroom-finish\Finish-Image.ps1*') 'SetupComplete.cmd starts the finisher'
            Assert-True (-not (Get-ChildItem -LiteralPath $out -Directory -Filter 'build-*')) 'the work folder should be removed after a failure'
        }
    }

    Test-Case 'a boot volume that changes after bcdboot gets no fallback loader' {
        & {
            . $script:Build
            . Initialize-VmStage
            # bcdboot is a separate program, so the ESP's letter can move while it runs.
            function Invoke-Native {
                param([string]$File, [string[]]$Arguments)
                if ($File -like '*bcdboot.exe') {
                    $esp = $Arguments[2]
                    $null = New-Item -ItemType File -Force -Path (Join-Path $esp 'EFI\Microsoft\Boot\bootmgfw.efi')
                    Get-Partition -DriveLetter $esp.Substring(0, 1) | Remove-PartitionAccessPath -AccessPath "$esp\"
                }
                else { & $File @Arguments }
            }
            $out = Join-Path $script:Work 'esp-moved-out'
            $before = @(Get-OwnHostState)
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1
            }
            catch { $message = $_.Exception.Message }
            Assert-True ($message -like 'refusing drive*no longer the partition this build made*') "expected the drive refusal, got: $message"
            Assert-NothingLeftBehind -Before $before -Message 'a disk, VM or mount was left behind'
        }
    }

    Test-Case 'a VM that cannot be removed is reported, and its work folder is kept' {
        & {
            . $script:Build
            . Initialize-VmStage
            $script:ownVmId = $null
            function Start-VM { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification='A stand-in for the Hyper-V cmdlet of the same name.')] param($VM) $script:ownVmId = $VM.Id; throw 'injected failure after the VM exists' }
            function Remove-VM { [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification='A stand-in that accepts the real cmdlet parameters.')] [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification='A stand-in for the Hyper-V cmdlet of the same name.')] param($VM, [switch]$Force) throw 'injected: the VM is stuck' }
            $out = Join-Path $script:Work 'stuck-out'
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1 3>$null
            }
            catch { $message = $_.Exception.Message }
            try {
                Assert-True ($message -like '*injected failure after the VM exists*cleanup is incomplete*') "expected the failure and the incomplete cleanup, got: $message"
                Assert-True ($message -like '*still exists*') "the leftover VM should be named: $message"
                Assert-True ($null -ne (Get-ChildItem -LiteralPath $out -Directory -Filter 'build-*')) 'the work folder holds the VM files and must be kept'
            }
            finally {
                # Only the VM this test's build made: another build's VM on the host is none of its business.
                if ($script:ownVmId) { Get-VM -Id $script:ownVmId -ErrorAction SilentlyContinue | ForEach-Object { Stop-VM -VM $_ -TurnOff -Force -ErrorAction SilentlyContinue; Hyper-V\Remove-VM -VM $_ -Force } }
                Get-ChildItem -LiteralPath $out -Recurse -Filter '*.vhdx' | ForEach-Object { Dismount-VhdQuietly -Path $_.FullName }
            }
        }
    }

    Test-Case 'a failure after the VHDX is attached detaches it and leaves only the folder given' {
        & {
            . $script:Build
            # Stand-ins for the two steps that need a real Windows ISO; everything
            # after them, the VHDX, its partitions and the cleanup, is the real thing.
            function Mount-IsoReadOnly { param([string]$Path, [ref]$Mount) $Mount.Value = [pscustomobject]@{ Path = $Path; Root = 'X:\'; WasMounted = $true } }
            function Find-Edition { return [pscustomobject]@{ Wim = 'X:\sources\install.wim'; Index = 1; Version = '10.0.26200' } }
            function Expand-WindowsImage { throw 'injected failure while applying the image' }
            $out = Join-Path $script:Work 'fail-out'
            $before = @(Get-OwnHostState)
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1
            }
            catch { $message = $_.Exception.Message }
            Assert-True ($message -like '*injected failure*') "expected the injected failure, got: $message"
            Assert-NothingLeftBehind -Before $before -Message 'a disk, VM or mount was left behind'
            $left = @(Get-ChildItem -LiteralPath $out -Force -Recurse | Where-Object { $_.Name -like '*.vhdx' })
            Assert-True ($left.Count -eq 0) "a VHDX was left behind: $($left.FullName -join ', ')"
            Assert-True (-not (Get-ChildItem -LiteralPath $out -Directory -Filter 'build-*')) 'the work folder should be removed after a failure'
        }
    }

    Test-Case 'an unreadable ISO fails cleanly and creates no disk' {
        & {
            . $script:Build
            $out = Join-Path $script:Work 'bad-iso-out'
            $before = @(Get-OwnHostState)
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1
            }
            catch { $message = $_.Exception.Message }
            Assert-True ($null -ne $message) 'a 1 KiB file is no ISO; the build must fail'
            Assert-NothingLeftBehind -Before $before -Message 'a disk, VM or mount was left behind'
            Assert-True (-not (Get-ChildItem -LiteralPath $out -Force -Recurse | Where-Object { $_.Name -like '*.vhdx' })) 'no VHDX may exist'
        }
    }
}

Remove-Item -LiteralPath $script:Work -Recurse -Force -ErrorAction SilentlyContinue
Write-Output ("{0} passed, {1} failed, {2} skipped" -f $script:Passed, $script:Failed, $script:Skipped)
if ($script:Failed -gt 0) { exit 1 }
