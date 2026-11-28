# Shared helpers, dot-sourced by the other scripts in this folder.

Set-StrictMode -Version Latest

function Initialize-TlsProtocol {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 -bor [Net.SecurityProtocolType]::Tls13
    $ProgressPreference = 'SilentlyContinue'
}

function Get-GitHubReleaseAsset {
    <#
    .SYNOPSIS
    Returns the download URL and SHA-256 of a release asset, from the GitHub API.
    #>
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)][string]$Repository,
        [Parameter(Mandatory)][string]$Tag,
        [Parameter(Mandatory)][string]$AssetName
    )

    Initialize-TlsProtocol
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repository/releases/tags/$Tag" -Headers @{ 'User-Agent' = 'backroom-image-build' }
    $asset = $release.assets | Where-Object { $_.name -eq $AssetName } | Select-Object -First 1
    if (-not $asset) {
        throw "Release $Repository $Tag has no asset named $AssetName."
    }
    if (-not $asset.digest -or $asset.digest -notmatch '^sha256:(?<hash>[0-9a-fA-F]{64})$') {
        throw "Release asset $AssetName has no sha256 digest in the GitHub API. Refusing to install an unverified download."
    }
    [pscustomobject]@{
        Url    = $asset.browser_download_url
        Sha256 = $Matches['hash']
    }
}

function Save-VerifiedFile {
    <#
    .SYNOPSIS
    Downloads a file and fails unless its SHA-256 matches.
    #>
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)][string]$Url,
        [Parameter(Mandatory)][string]$Path,
        [Parameter(Mandatory)][string]$Sha256
    )

    Initialize-TlsProtocol
    Invoke-WebRequest -Uri $Url -OutFile $Path -UseBasicParsing
    $actual = (Get-FileHash -Path $Path -Algorithm SHA256).Hash
    if ($actual -ne $Sha256.ToUpperInvariant()) {
        Remove-Item -Path $Path -Force -ErrorAction SilentlyContinue
        throw "SHA-256 mismatch for $Url. Expected $Sha256, got $actual."
    }
}

function Add-MachinePath {
    [CmdletBinding()]
    param([Parameter(Mandatory)][string]$Directory)

    $current = [Environment]::GetEnvironmentVariable('Path', 'Machine')
    if (($current -split ';') -notcontains $Directory) {
        [Environment]::SetEnvironmentVariable('Path', "$current;$Directory", 'Machine')
    }
}
