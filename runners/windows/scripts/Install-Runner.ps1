<#
.SYNOPSIS
Installs the GitHub Actions runner (unregistered) and the non-admin runner account.

.DESCRIPTION
The runner is unpacked to C:\actions-runner but never configured: no token, URL
or registration is baked into the image. A job-scoped JIT config is supplied at
run time through Start-BackroomRunner.ps1.

The local account password comes from the BACKROOM_RUNNER_PASSWORD environment
variable so it never appears on a command line or in the repository.
#>
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingConvertToSecureStringWithPlainText', '', Justification='The password arrives as plain text from the build environment by design; it is converted once to create a local account.')]
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$RunnerVersion,
    [string]$RunnerUser = 'runner',
    [string]$InstallDir = 'C:\actions-runner'
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Common.ps1')

if (-not $env:BACKROOM_RUNNER_PASSWORD) {
    throw 'BACKROOM_RUNNER_PASSWORD is not set.'
}

# --- Account -----------------------------------------------------------------
$securePassword = ConvertTo-SecureString -String $env:BACKROOM_RUNNER_PASSWORD -AsPlainText -Force
if (-not (Get-LocalUser -Name $RunnerUser -ErrorAction SilentlyContinue)) {
    New-LocalUser -Name $RunnerUser -Password $securePassword -PasswordNeverExpires -AccountNeverExpires -Description 'backroom CI runner (non-admin)' | Out-Null
}
Add-LocalGroupMember -Group 'Users' -Member $RunnerUser -ErrorAction SilentlyContinue
# Allows managing Hyper-V without being a local administrator. The group exists
# once the Hyper-V role is installed, so Install-HyperV.ps1 adds the account.

# --- Runner ------------------------------------------------------------------
$assetName = "actions-runner-win-x64-$RunnerVersion.zip"
$asset = Get-GitHubReleaseAsset -Repository 'actions/runner' -Tag "v$RunnerVersion" -AssetName $assetName
$zip = Join-Path $env:TEMP $assetName
Write-Output "Installing Actions runner $RunnerVersion"
Save-VerifiedFile -Url $asset.Url -Path $zip -Sha256 $asset.Sha256

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
Expand-Archive -Path $zip -DestinationPath $InstallDir -Force
Remove-Item -Path $zip -Force

# The runner account owns the runner directory and its work area.
$workDir = 'C:\runner-work'
New-Item -ItemType Directory -Force -Path $workDir | Out-Null
foreach ($dir in $InstallDir, $workDir) {
    icacls $dir /grant "${RunnerUser}:(OI)(CI)M" /T /C | Out-Null
}

Write-Output 'Install-Runner complete.'
