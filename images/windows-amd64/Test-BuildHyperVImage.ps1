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
    # for the first write, still blank. Bounded check: every combination of the
    # four facts the gate reads, on the real Assert-OwnDisk, with a stand-in
    # Get-Disk that only supplies those facts.
    Test-Case 'the disk gate accepts exactly the disk this run made, in every combination of its four facts' {
        $mine = Join-Path $script:Work 'mine.vhdx'
        $fakeDisk = $null
        function Get-Disk { return $fakeDisk }
        $cases = 0
        foreach ($bus in 'File Backed Virtual', 'SATA', 'NVMe', 'SAS', 'USB') {
            foreach ($location in $mine, (Join-Path $script:Work 'other.vhdx'), '') {
                foreach ($size in $script:DiskSizeBytes, ([uint64]512GB)) {
                    foreach ($style in 'RAW', 'GPT') {
                        foreach ($blank in $true, $false) {
                            $fakeDisk = [pscustomobject]@{ BusType = $bus; Location = $location; Size = $size; PartitionStyle = $style }
                            $accepted = $true
                            try { $null = Assert-OwnDisk -Number 7 -VhdPath $mine -Blank:$blank } catch { $accepted = $false }
                            $expected = ($bus -eq 'File Backed Virtual') -and ($location -eq $mine) -and ($size -eq $script:DiskSizeBytes) -and ((-not $blank) -or ($style -eq 'RAW'))
                            Assert-True ($accepted -eq $expected) "bus=$bus location=$location size=$size style=$style blank=${blank}: accepted=$accepted, expected $expected"
                            $cases++
                        }
                    }
                }
            }
        }
        Assert-True ($cases -eq 120) "ran $cases cases, expected 120"
    }

    Test-Case 'the answer file is valid XML, runs the finish script and escapes its inputs' {
        $xml = [xml](Get-AnswerFileText -Password 'p4ss+/=' -Locale 'en-US' -TimeZone 'A & B')
        $ns = New-Object Xml.XmlNamespaceManager($xml.NameTable)
        $ns.AddNamespace('u', 'urn:schemas-microsoft-com:unattend')
        Assert-True ($xml.SelectSingleNode('//u:TimeZone', $ns).InnerText -eq 'A & B') 'the time zone should round-trip through XML escaping'
        Assert-True ($xml.SelectSingleNode('//u:AutoLogon/u:LogonCount', $ns).InnerText -eq '1') 'autologon should be once only'
        Assert-True ($xml.SelectSingleNode('//u:FirstLogonCommands//u:CommandLine', $ns).InnerText -like '*C:\backroom-setup\Finish-Image.ps1') 'the first logon command should run the staged finish script'
        Assert-True ($xml.SelectSingleNode('//u:UserAccounts/u:AdministratorPassword/u:Value', $ns).InnerText -eq 'p4ss+/=') 'the password should be set once for Administrator'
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
    foreach ($n in '-Check with good inputs changes no disk, VM or mount', 'only the disk it made passes the disk gate', 'a failure after the VHDX is attached detaches it and leaves only the folder given', 'an unreadable ISO fails cleanly') {
        Skip-Case $n 'needs an elevated Windows PowerShell on a host with Hyper-V'
    }
}
else {
    function Get-HostState {
        # Everything a build could leave behind or change, as one comparable string.
        $disks = (Get-Disk | ForEach-Object { "$($_.Number):$($_.Location):$($_.PartitionStyle):$($_.Size)" }) -join ';'
        $vms = (Get-VM | ForEach-Object { $_.Name }) -join ';'
        $images = (Get-DiskImage -ImagePath $fakeIso -ErrorAction SilentlyContinue).Attached
        return "$disks|$vms|$images"
    }

    Test-Case '-Check with good inputs changes no disk, VM or mount' {
        $out = Join-Path $script:Work 'check-ok'
        $before = Get-HostState
        $r = Invoke-Cli @('-Check', '-IsoPath', "`"$fakeIso`"", '-AgentPath', "`"$realExe`"", '-OutputDirectory', "`"$out`"", '-MinFreeGiB', '1')
        Assert-True ($r.Code -eq 0) "exit code $($r.Code): $($r.Out -join ' | ') $($r.Err -join ' | ')"
        Assert-LineHas $r.Out 'ok: the host and the inputs are ready'
        Assert-True ((Get-HostState) -eq $before) 'the host changed during -Check'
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
                Initialize-Disk -Number $number -PartitionStyle GPT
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

    Test-Case 'a failure after the VHDX is attached detaches it and leaves only the folder given' {
        & {
            . $script:Build
            # Stand-ins for the two steps that need a real Windows ISO; everything
            # after them, the VHDX, its partitions and the cleanup, is the real thing.
            function Mount-IsoReadOnly { param([string]$Path) return [pscustomobject]@{ Path = $Path; Root = 'X:\'; WasMounted = $true } }
            function Find-Edition { return [pscustomobject]@{ Wim = 'X:\sources\install.wim'; Index = 1; Version = '10.0.26200' } }
            function Expand-WindowsImage { throw 'injected failure while applying the image' }
            $out = Join-Path $script:Work 'fail-out'
            $before = Get-HostState
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1
            }
            catch { $message = $_.Exception.Message }
            Assert-True ($message -like '*injected failure*') "expected the injected failure, got: $message"
            Assert-True ((Get-HostState) -eq $before) 'a disk, VM or mount was left behind'
            $left = @(Get-ChildItem -LiteralPath $out -Force -Recurse | Where-Object { $_.Name -like '*.vhdx' })
            Assert-True ($left.Count -eq 0) "a VHDX was left behind: $($left.FullName -join ', ')"
            Assert-True (-not (Get-ChildItem -LiteralPath $out -Directory -Filter 'build-*')) 'the work folder should be removed after a failure'
        }
    }

    Test-Case 'an unreadable ISO fails cleanly and creates no disk' {
        & {
            . $script:Build
            $out = Join-Path $script:Work 'bad-iso-out'
            $before = Get-HostState
            $message = $null
            try {
                $null = Invoke-BuildImage -IsoPath $fakeIso -AgentPath $realExe -OutputDirectory $out -ArchiveName 'windows-amd64.tar.gz' `
                    -Edition 'Windows 11 Pro' -Locale 'en-US' -TimeZone 'UTC' -FinishTimeoutMinutes 1
            }
            catch { $message = $_.Exception.Message }
            Assert-True ($null -ne $message) 'a 1 KiB file is no ISO; the build must fail'
            Assert-True ((Get-HostState) -eq $before) 'a disk, VM or mount was left behind'
            Assert-True (-not (Get-ChildItem -LiteralPath $out -Force -Recurse | Where-Object { $_.Name -like '*.vhdx' })) 'no VHDX may exist'
        }
    }
}

Remove-Item -LiteralPath $script:Work -Recurse -Force -ErrorAction SilentlyContinue
Write-Output ("{0} passed, {1} failed, {2} skipped" -f $script:Passed, $script:Failed, $script:Skipped)
if ($script:Failed -gt 0) { exit 1 }
