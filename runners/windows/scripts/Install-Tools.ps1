<#
.SYNOPSIS
Installs Git for Windows and the Go toolchain, verifying each download.

.DESCRIPTION
Git comes from the Git for Windows GitHub release, verified against the digest
the GitHub API reports. Go comes from go.dev, verified against the checksum in
the official go.dev download index.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$GitVersion,
    [Parameter(Mandatory)][string]$GoVersion
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Common.ps1')

$work = Join-Path $env:TEMP 'backroom-tools'
New-Item -ItemType Directory -Force -Path $work | Out-Null

# --- Git for Windows ---------------------------------------------------------
# Tag looks like v2.52.0.windows.1, asset like Git-2.52.0-64-bit.exe.
$gitTag = "v$GitVersion"
$gitNumber = ($GitVersion -split '\.windows\.')[0]
$gitAsset = Get-GitHubReleaseAsset -Repository 'git-for-windows/git' -Tag $gitTag -AssetName "Git-$gitNumber-64-bit.exe"
$gitInstaller = Join-Path $work 'git-installer.exe'
Write-Output "Installing Git $GitVersion"
Save-VerifiedFile -Url $gitAsset.Url -Path $gitInstaller -Sha256 $gitAsset.Sha256
$p = Start-Process -FilePath $gitInstaller -ArgumentList '/VERYSILENT', '/NORESTART', '/NOCANCEL', '/SP-', '/SUPPRESSMSGBOXES' -Wait -PassThru
if ($p.ExitCode -ne 0) {
    throw "Git installer exited with $($p.ExitCode)"
}
Add-MachinePath -Directory 'C:\Program Files\Git\cmd'

# --- Go ----------------------------------------------------------------------
Initialize-TlsProtocol
$index = Invoke-RestMethod -Uri 'https://go.dev/dl/?mode=json&include=all' -Headers @{ 'User-Agent' = 'backroom-image-build' }
$goRelease = $index | Where-Object { $_.version -eq "go$GoVersion" } | Select-Object -First 1
if (-not $goRelease) {
    throw "go.dev does not list go$GoVersion."
}
$goFile = $goRelease.files | Where-Object { $_.os -eq 'windows' -and $_.arch -eq 'amd64' -and $_.kind -eq 'archive' } | Select-Object -First 1
if (-not $goFile) {
    throw "go$GoVersion has no windows/amd64 archive."
}
$goZip = Join-Path $work $goFile.filename
Write-Output "Installing Go $GoVersion"
Save-VerifiedFile -Url "https://go.dev/dl/$($goFile.filename)" -Path $goZip -Sha256 $goFile.sha256
Expand-Archive -Path $goZip -DestinationPath 'C:\' -Force
[Environment]::SetEnvironmentVariable('GOROOT', 'C:\go', 'Machine')
Add-MachinePath -Directory 'C:\go\bin'

Remove-Item -Path $work -Recurse -Force -ErrorAction SilentlyContinue
Write-Output 'Install-Tools complete.'
