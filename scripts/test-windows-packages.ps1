<#
.SYNOPSIS
  Install, run, update and remove backroom through Chocolatey or winget from local files.

.DESCRIPTION
  Builds the store packages for two released versions with scripts/new-store-packages.ps1
  from their real checksums.txt and zips, then drives the real package manager:

    1. install the old version with no prompt
    2. run `backroom version` in a new terminal (a fresh process with PATH read from the registry)
    3. update to the new version; one copy must remain and the command must find it
    4. remove it; no command, PATH entry or app entry may remain, and %AppData%\backroom is kept

  Chocolatey: an administrator terminal installs it for the machine. In a normal terminal,
  -PortableChocolatey installs a private copy of Chocolatey into a folder of your choice
  (no administrator rights) and the package is tested with that.
  winget: needs the LocalManifestFiles setting. -EnableLocalManifests switches it on
  (administrator) and the script switches it off again at the end.

  The script records what it found before and after, so the PC can be shown to be as it was.
  Pass -Tool chocolatey or winget once per terminal.

.PARAMETER ArchiveRoot
  Folder with one subfolder per version tag (v1.2.0, v1.2.1), each holding checksums.txt and
  the two Windows zips of that release.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory)][ValidateSet('chocolatey', 'winget')][string]$Tool,
  [Parameter(Mandatory)][string]$ArchiveRoot,
  [Parameter(Mandatory)][string]$Work,
  [string]$Old = 'v1.2.0',
  [string]$New = 'v1.2.1',
  # Chocolatey for the whole machine, installed by this script if missing and removed again at the end.
  [switch]$InstallChocolatey,
  # Chocolatey for this test only, in this folder; needs no administrator rights.
  [string]$PortableChocolatey,
  # Switch winget's LocalManifestFiles on for the run and off again afterwards (administrator).
  [switch]$EnableLocalManifests
)
# Every check is an Assert, which throws. Native tools write progress to stderr, which Windows
# PowerShell 5.1 would otherwise turn into a stop.
$ErrorActionPreference = 'Continue'
$gen = Join-Path $PSScriptRoot 'new-store-packages.ps1'
$oldVer = $Old.Substring(1)
$newVer = $New.Substring(1)
New-Item -ItemType Directory -Force -Path $Work | Out-Null
$Work = (Resolve-Path $Work).Path
$ArchiveRoot = (Resolve-Path $ArchiveRoot).Path
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$real = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment').PROCESSOR_ARCHITECTURE
$goArch = if ($real -eq 'ARM64') { 'arm64' } else { 'amd64' }
$results = New-Object System.Collections.Generic.List[object]
$appData = Join-Path $env:APPDATA 'backroom'
$restore = New-Object System.Collections.Generic.List[scriptblock]
$knownPathLeft = $null
$hasSymlinkRight = [bool](whoami /priv | Select-String 'SeCreateSymbolicLinkPrivilege')

function Step([string]$Name, [scriptblock]$Body) {
  Write-Host "`n== $Name"
  try { & $Body; $results.Add([pscustomobject]@{ Step = $Name; Result = 'pass' }); Write-Host "pass: $Name" }
  catch { $results.Add([pscustomobject]@{ Step = $Name; Result = "FAIL: $($_.Exception.Message)" }); Write-Host "FAIL: $Name - $($_.Exception.Message)" }
}
function Assert([bool]$Condition, [string]$Message) { if (-not $Condition) { throw $Message } }

# A new terminal reads PATH from the registry, not from this process.
function Invoke-NewTerminal([string]$Command) {
  $line = '$env:Path = [Environment]::GetEnvironmentVariable(''Path'',''Machine'') + '';'' + [Environment]::GetEnvironmentVariable(''Path'',''User''); ' + $Command
  & powershell.exe -NoProfile -NonInteractive -Command $line 2>&1 | ForEach-Object { "$_" }
}
function Get-FreshPathEntries {
  ([Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')) -split ';' | Where-Object { $_ }
}
function Get-AppEntries {
  $keys = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\*', 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\*', 'HKCU:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\*'
  Get-ItemProperty $keys -ErrorAction SilentlyContinue | Where-Object { $_.DisplayName -like '*backroom*' -or $_.PSChildName -like '*backroom*' } | ForEach-Object { $_.PSChildName }
}
function Get-State {
  $setting = $null
  if (Get-Command winget -ErrorAction SilentlyContinue) { $setting = (winget settings export | ConvertFrom-Json).adminSettings.LocalManifestFiles }
  [ordered]@{
    administrator            = $isAdmin
    chocolateyCommand        = [bool](Get-Command choco -ErrorAction SilentlyContinue)
    chocolateyMachineFolder  = Test-Path 'C:\ProgramData\chocolatey'
    chocolateyInstallVar     = @([Environment]::GetEnvironmentVariable('ChocolateyInstall', 'User'), [Environment]::GetEnvironmentVariable('ChocolateyInstall', 'Machine') | Where-Object { $_ })
    wingetLocalManifestFiles = $setting
    backroomCommandFound     = [bool](@(Invoke-NewTerminal 'where.exe backroom') -match 'backroom')
    backroomPathEntries      = @(Get-FreshPathEntries | Where-Object { $_ -like '*backroom*' })
    backroomAppEntries       = @(Get-AppEntries)
    wingetBackroomListed     = if (Get-Command winget -ErrorAction SilentlyContinue) { [bool](winget list --id andrew-codes.backroom --accept-source-agreements 2>&1 | Select-String 'andrew-codes.backroom') } else { $null }
    appDataBackroomFolder    = Test-Path $appData
  }
}
function Test-Running([string]$Version) {
  $out = (Invoke-NewTerminal 'backroom version') -join "`n"
  Write-Host $out
  Assert ($out -match "^backroom $([regex]::Escape($Version)) ") "backroom version did not print $Version"
  Assert ($out -match "windows/$goArch") "backroom is not the $goArch build"
}
function Assert-OneCommand([string]$Version) {
  Test-Running $Version
  $where = @((Invoke-NewTerminal 'where.exe backroom') | Where-Object { $_ -match 'backroom' })
  Assert ($where.Count -ge 1) 'the command is not found'
  Assert ((($where | ForEach-Object { (Get-Item $_).Length } | Select-Object -Unique).Count) -eq 1 -or $where.Count -eq 1) "the command resolves to different copies: $($where -join ', ')"
  Write-Host "command: $($where -join ', ')"
}
function Assert-Gone {
  $where = (Invoke-NewTerminal 'where.exe backroom') -join ' '
  Assert ($where -notmatch 'backroom\.exe') "a backroom command is still found: $where"
  $left = @(Get-FreshPathEntries | Where-Object { $_ -like '*backroom*' })
  if ($left) {
    # Without the right to make symbolic links (a standard user, Developer Mode off) winget cannot
    # link the command, adds the package folder to PATH instead and does not take it out again.
    # That is winget's own behavior with any portable zip, so it is reported, not hidden.
    if ($Tool -eq 'winget' -and -not $hasSymlinkRight) {
      $script:knownPathLeft = "KNOWN: winget left $($left.Count) PATH entries after removal; this account cannot make symbolic links"
      Write-Host $script:knownPathLeft
    } else { throw "a backroom PATH entry is left: $($left -join ', ')" }
  }
  Assert (-not (Get-AppEntries)) "an app entry is left: $(Get-AppEntries)"
}
function Get-Copies([string]$Root) {
  if (Test-Path $Root) { @(Get-ChildItem $Root -Recurse -Filter 'backroom.exe' -ErrorAction SilentlyContinue | ForEach-Object FullName) } else { @() }
}

$stamp = if ($isAdmin) { 'admin' } else { 'normal' }
$before = Get-State
$before | ConvertTo-Json | Set-Content (Join-Path $Work "state-before-$Tool-$stamp.json")
Write-Host "Terminal: administrator=$isAdmin, processor=$real, tool=$Tool"
Write-Host ($before | ConvertTo-Json)

# A file the package manager must never remove.
$sentinelFolderMade = $false
if (-not (Test-Path $appData)) { New-Item -ItemType Directory -Path $appData | Out-Null; $sentinelFolderMade = $true }
$sentinel = Join-Path $appData 'keep-me.txt'
Set-Content $sentinel 'must survive removal'
$restore.Add({ Remove-Item $sentinel -Force -ErrorAction SilentlyContinue; if ($sentinelFolderMade) { Remove-Item $appData -Force -ErrorAction SilentlyContinue } })
$sentinelCheck = { Assert (Test-Path $sentinel) '%AppData%\backroom was removed' }

try {
  if ($Tool -eq 'chocolatey') {
    $chocoRoot = 'C:\ProgramData\chocolatey'
    $saved = @{ User = [Environment]::GetEnvironmentVariable('ChocolateyInstall', 'User'); Path = [Environment]::GetEnvironmentVariable('Path', 'User'); Process = $env:Path }
    if (-not (Get-Command choco -ErrorAction SilentlyContinue)) {
      if ($PortableChocolatey) {
        $chocoRoot = $PortableChocolatey
        $env:ChocolateyInstall = $chocoRoot
        Set-ExecutionPolicy Bypass -Scope Process -Force
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
        Invoke-Expression ((New-Object Net.WebClient).DownloadString('https://community.chocolatey.org/install.ps1')) | Out-Null
        $restore.Add({
          Remove-Item $chocoRoot -Recurse -Force -ErrorAction SilentlyContinue
          [Environment]::SetEnvironmentVariable('ChocolateyInstall', $saved.User, 'User')
          [Environment]::SetEnvironmentVariable('Path', $saved.Path, 'User')
          $env:Path = $saved.Process; Remove-Item Env:\ChocolateyInstall -ErrorAction SilentlyContinue
        })
      } elseif ($InstallChocolatey) {
        Assert $isAdmin 'installing Chocolatey for the machine needs an administrator terminal'
        $savedMachine = [Environment]::GetEnvironmentVariable('Path', 'Machine')
        Set-ExecutionPolicy Bypass -Scope Process -Force
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
        Invoke-Expression ((New-Object Net.WebClient).DownloadString('https://community.chocolatey.org/install.ps1')) | Out-Null
        $restore.Add({
          Remove-Item 'C:\ProgramData\chocolatey' -Recurse -Force -ErrorAction SilentlyContinue
          [Environment]::SetEnvironmentVariable('ChocolateyInstall', $null, 'Machine')
          [Environment]::SetEnvironmentVariable('ChocolateyInstall', $saved.User, 'User')
          [Environment]::SetEnvironmentVariable('Path', $savedMachine, 'Machine')
          [Environment]::SetEnvironmentVariable('Path', $saved.Path, 'User')
          $env:Path = $saved.Process; Remove-Item Env:\ChocolateyInstall -ErrorAction SilentlyContinue
        })
      } else {
        throw 'choco is not installed; pass -InstallChocolatey (administrator) or -PortableChocolatey <folder>'
      }
    } else {
      $chocoRoot = Split-Path (Split-Path (Get-Command choco).Source)
    }
    $env:Path = "$chocoRoot\bin;$env:Path"
    Assert ([bool](Get-Command choco -ErrorAction SilentlyContinue)) 'choco is still not found'
    Write-Host (choco --version)
    foreach ($t in $Old, $New) {
      $v = $t.Substring(1)
      & $gen -Store chocolatey -Tag $t -Checksums "$ArchiveRoot/$t/checksums.txt" -ArchiveDir "$ArchiveRoot/$t" -OutDir "$Work/choco-$v" | Out-Null
      & choco pack "$Work/choco-$v/backroom.nuspec" --outputdirectory "$Work/nupkg-$v" --limit-output
      Assert ($LASTEXITCODE -eq 0) "choco pack $v failed"
    }
    $lib = "$chocoRoot\lib\backroom"
    # A portable Chocolatey keeps its own PATH entry for the shims; a new terminal gets it from the registry.
    Step "install $oldVer with no prompt" {
      & choco install backroom --version $oldVer --source "$Work\nupkg-$oldVer" --yes --no-progress
      Assert ($LASTEXITCODE -eq 0) "choco install exited $LASTEXITCODE"
      $env:Path = "$chocoRoot\bin;" + [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
    }
    Step "backroom version works in a new terminal ($oldVer)" { Test-Running $oldVer }
    Step "update to $newVer leaves one copy that the command finds" {
      & choco upgrade backroom --version $newVer --source "$Work\nupkg-$newVer" --yes --no-progress
      Assert ($LASTEXITCODE -eq 0) "choco upgrade exited $LASTEXITCODE"
      $copies = Get-Copies $lib
      Write-Host ($copies -join "`n")
      Assert ($copies.Count -eq 1) "expected one backroom.exe under the package, found $($copies.Count)"
      Assert-OneCommand $newVer
    }
    Step 'remove leaves no command, PATH entry or app entry' {
      & choco uninstall backroom --yes --no-progress
      Assert ($LASTEXITCODE -eq 0) "choco uninstall exited $LASTEXITCODE"
      Assert (-not (Test-Path $lib)) 'the package folder is left'
      Assert (-not (Test-Path "$chocoRoot\bin\backroom.exe")) 'the shim is left'
      Assert-Gone
    }
    Step '%AppData%\backroom is kept' $sentinelCheck
  } else {
    Assert ([bool](Get-Command winget -ErrorAction SilentlyContinue)) 'winget is not installed'
    $enabled = (winget settings export | ConvertFrom-Json).adminSettings.LocalManifestFiles
    if (-not $enabled) {
      Assert ($EnableLocalManifests -and $isAdmin) 'winget LocalManifestFiles is off; run in an administrator terminal with -EnableLocalManifests'
      winget settings --enable LocalManifestFiles | Out-Null
      $restore.Add({ winget settings --disable LocalManifestFiles | Out-Null })
    }
    # winget downloads each zip from the manifest's URL; serve the real zips from this PC.
    $port = 18000 + (Get-Random -Maximum 1000)
    $server = Start-Job -ArgumentList $ArchiveRoot, $port -ScriptBlock {
      param($root, $port)
      $l = New-Object Net.HttpListener
      $l.Prefixes.Add("http://localhost:$port/")
      $l.Start()
      while ($l.IsListening) {
        $c = $l.GetContext()
        $path = Join-Path $root ($c.Request.Url.AbsolutePath.TrimStart('/') -replace '/', '\')
        if (Test-Path -LiteralPath $path -PathType Leaf) {
          $bytes = [IO.File]::ReadAllBytes($path)
          $c.Response.ContentLength64 = $bytes.Length
          $c.Response.OutputStream.Write($bytes, 0, $bytes.Length)
        } else { $c.Response.StatusCode = 404 }
        $c.Response.Close()
      }
    }
    $restore.Add({ Stop-Job $server -ErrorAction SilentlyContinue; Remove-Job $server -Force -ErrorAction SilentlyContinue })
    Start-Sleep -Seconds 2
    foreach ($t in $Old, $New) {
      $v = $t.Substring(1)
      & $gen -Store winget -Tag $t -Checksums "$ArchiveRoot/$t/checksums.txt" -OutDir "$Work/winget-$v" -BaseUrl "http://localhost:$port/$t" | Out-Null
    }
    $flags = '--silent', '--accept-package-agreements', '--accept-source-agreements', '--disable-interactivity'
    Step 'winget validate passes for both manifests' {
      foreach ($v in $oldVer, $newVer) {
        winget validate --manifest "$Work\winget-$v"
        Assert ($LASTEXITCODE -eq 0) "winget validate $v exited $LASTEXITCODE"
      }
    }
    Step "install $oldVer with no prompt" {
      winget install --manifest "$Work\winget-$oldVer" @flags
      Assert ($LASTEXITCODE -eq 0) "winget install exited $LASTEXITCODE"
    }
    Step "backroom version works in a new terminal ($oldVer)" { Test-Running $oldVer }
    Step "update to $newVer leaves one copy that the command finds" {
      winget upgrade --manifest "$Work\winget-$newVer" @flags
      Assert ($LASTEXITCODE -eq 0) "winget upgrade exited $LASTEXITCODE"
      $copies = @(Get-Copies "$env:LOCALAPPDATA\Microsoft\WinGet\Packages") + @(Get-Copies "$env:ProgramFiles\WinGet\Packages") | Where-Object { $_ -like '*andrew-codes.backroom*' }
      Write-Host ($copies -join "`n")
      Assert (@($copies).Count -eq 1) "expected one backroom.exe under winget's packages, found $(@($copies).Count)"
      Assert-OneCommand $newVer
    }
    Step 'remove leaves no command, PATH entry or app entry' {
      winget uninstall --manifest "$Work\winget-$newVer" --silent --disable-interactivity
      Assert ($LASTEXITCODE -eq 0) "winget uninstall exited $LASTEXITCODE"
      Assert-Gone
      Assert (-not (@(Get-Copies "$env:LOCALAPPDATA\Microsoft\WinGet\Packages") | Where-Object { $_ -like '*andrew-codes.backroom*' })) 'the package folder is left'
    }
    Step '%AppData%\backroom is kept' $sentinelCheck
  }
} finally {
  # Best effort cleanup of a failed run, then put everything back.
  if ($Tool -eq 'chocolatey' -and (Get-Command choco -ErrorAction SilentlyContinue)) { & choco uninstall backroom --yes --no-progress 2>&1 | Out-Null }
  if ($Tool -eq 'winget') { winget uninstall --manifest "$Work\winget-$newVer" --silent --disable-interactivity 2>&1 | Out-Null }
  if ($Tool -eq 'winget') {
    # Put back what winget left on the user PATH, so the PC is as it was found.
    $keep = [Environment]::GetEnvironmentVariable('Path', 'User') -split ';' | Where-Object { $_ -and $_ -notlike '*andrew-codes.backroom*' }
    [Environment]::SetEnvironmentVariable('Path', ($keep -join ';'), 'User')
    Remove-Item "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\andrew-codes.backroom*" -Recurse -Force -ErrorAction SilentlyContinue
  }
  foreach ($r in $restore) { try { & $r } catch { Write-Host "restore step failed: $($_.Exception.Message)" } }
  $after = Get-State
  $after | ConvertTo-Json | Set-Content (Join-Path $Work "state-after-$Tool-$stamp.json")
  Write-Host "`nState after:"
  Write-Host ($after | ConvertTo-Json)
  $same = (($before | ConvertTo-Json) -eq ($after | ConvertTo-Json))
  $results.Add([pscustomobject]@{ Step = 'the PC is as it was found'; Result = $(if ($same) { 'pass' } else { 'FAIL: state differs; compare the two state files' }) })
}
if ($knownPathLeft) { $results.Add([pscustomobject]@{ Step = 'remove leaves no PATH entry'; Result = $knownPathLeft }) }
Write-Host "`nSummary ($Tool, administrator=$isAdmin, $real):"
$results | Format-Table -AutoSize -Wrap | Out-String | Write-Host
if ($results | Where-Object { $_.Result -ne 'pass' -and $_.Result -notlike 'KNOWN:*' }) { exit 1 }
