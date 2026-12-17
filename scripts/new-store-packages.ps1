<#
.SYNOPSIS
  Write a release's winget manifests or Chocolatey package folder from its checksums.txt.

.DESCRIPTION
  Nothing here is typed by hand per release: the version comes from the tag, the
  hashes from checksums.txt, and the licence text from the repository. The
  Windows archives are named in checksums.txt as backroom_<version>_windows_<amd64|arm64>.zip.

  winget:      writes the three manifest files into <OutDir>.
  chocolatey:  writes the package folder (nuspec and tools) into <OutDir> and copies both
               zips from <ArchiveDir> into tools. Each zip must match checksums.txt. Run
               `choco pack` in <OutDir> afterwards.

  Sending is not done here; see .github/workflows/winget-package.yml and chocolatey-package.yml.

.EXAMPLE
  pwsh scripts/new-store-packages.ps1 -Store winget -Tag v1.2.1 -Checksums checksums.txt -OutDir out/winget
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory)][ValidateSet('winget', 'chocolatey')][string]$Store,
  [Parameter(Mandatory)][ValidatePattern('^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$')][string]$Tag,
  [Parameter(Mandatory)][string]$Checksums,
  [Parameter(Mandatory)][string]$OutDir,
  # Folder holding the two Windows zips. Chocolatey bundles them; winget only needs their hashes.
  [string]$ArchiveDir,
  # Where winget downloads the zips from. A test serves them locally.
  [string]$BaseUrl,
  # winget's ReleaseDate, yyyy-MM-dd. Left out of the manifest when empty.
  [string]$ReleaseDate
)
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$version = $Tag.Substring(1)
if (-not $BaseUrl) { $BaseUrl = "https://github.com/andrew-codes/backroom/releases/download/$Tag" }

$sums = @{}
foreach ($line in Get-Content -LiteralPath $Checksums) {
  if ($line -match '^([0-9a-fA-F]{64})\s+\*?(\S+)$') { $sums[$Matches[2]] = $Matches[1].ToLowerInvariant() }
}
$names = @{}
foreach ($arch in 'amd64', 'arm64') {
  $name = "backroom_${version}_windows_$arch.zip"
  if (-not $sums.ContainsKey($name)) { throw "checksums.txt has no entry for $name" }
  $names[$arch] = $name
}

$copyright = (Get-Content -LiteralPath (Join-Path $repo 'LICENSE') | Where-Object { $_ -like 'Copyright*' } | Select-Object -First 1)
if (-not $copyright) { throw 'LICENSE has no Copyright line' }

$values = @{
  '@VERSION@'   = $version
  '@TAG@'       = $Tag
  '@COPYRIGHT@' = $copyright
  '@BASEURL@'   = $BaseUrl.TrimEnd('/')
  '@SHA_AMD64@' = $sums[$names['amd64']]
  '@SHA_ARM64@' = $sums[$names['arm64']]
}
if ($Store -eq 'winget') {
  # winget lists hashes in upper case; the zips match checksums.txt either way.
  $values['@SHA_AMD64@'] = $values['@SHA_AMD64@'].ToUpperInvariant()
  $values['@SHA_ARM64@'] = $values['@SHA_ARM64@'].ToUpperInvariant()
}
if ($ReleaseDate) {
  if ($ReleaseDate -notmatch '^\d{4}-\d{2}-\d{2}$') { throw "ReleaseDate must be yyyy-MM-dd, not '$ReleaseDate'" }
  $values['@RELEASEDATE@'] = "ReleaseDate: `"$ReleaseDate`"`n"
} else {
  $values['@RELEASEDATE@'] = ''
}

function Expand-Template([string]$From, [string]$To) {
  $text = [IO.File]::ReadAllText($From)
  foreach ($k in $values.Keys) { $text = $text.Replace($k, $values[$k]) }
  if ($text -match '@[A-Z0-9_]+@') { throw "$From has an unfilled value: $($Matches[0])" }
  New-Item -ItemType Directory -Force -Path (Split-Path -Parent $To) | Out-Null
  # LF line endings and no byte order mark, so the files are the same on every machine.
  [IO.File]::WriteAllText($To, ($text -replace "`r`n", "`n"), (New-Object Text.UTF8Encoding($false)))
}

if (Test-Path -LiteralPath $OutDir) { Remove-Item -LiteralPath $OutDir -Recurse -Force }
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$OutDir = (Resolve-Path -LiteralPath $OutDir).Path

if ($Store -eq 'winget') {
  $src = Join-Path $repo 'packaging/winget'
  foreach ($f in 'andrew-codes.backroom', 'andrew-codes.backroom.locale.en-US', 'andrew-codes.backroom.installer') {
    Expand-Template (Join-Path $src "$f.yaml.tmpl") (Join-Path $OutDir "$f.yaml")
  }
} else {
  if (-not $ArchiveDir) { throw 'Chocolatey needs -ArchiveDir with the two Windows zips' }
  $src = Join-Path $repo 'packaging/chocolatey'
  Expand-Template (Join-Path $src 'backroom.nuspec.tmpl') (Join-Path $OutDir 'backroom.nuspec')
  Expand-Template (Join-Path $src 'tools/chocolateyInstall.ps1.tmpl') (Join-Path $OutDir 'tools/chocolateyInstall.ps1')
  Expand-Template (Join-Path $src 'tools/VERIFICATION.txt.tmpl') (Join-Path $OutDir 'tools/VERIFICATION.txt')
  Copy-Item -LiteralPath (Join-Path $repo 'LICENSE') -Destination (Join-Path $OutDir 'tools/LICENSE.txt')
  foreach ($arch in 'amd64', 'arm64') {
    $zip = Join-Path $ArchiveDir $names[$arch]
    if (-not (Test-Path -LiteralPath $zip)) { throw "missing $zip" }
    $got = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($got -ne $sums[$names[$arch]]) { throw "$($names[$arch]) does not match checksums.txt (got $got)" }
    Copy-Item -LiteralPath $zip -Destination (Join-Path $OutDir "tools/$($names[$arch])")
  }
}
Write-Host "wrote the $Store files for $Tag to $OutDir"
