<#
.SYNOPSIS
  Send one .nupkg to a Chocolatey source, reading the key from the environment.

.DESCRIPTION
  `choco push` takes the key as a command-line argument, where any process
  listing can read it. This sends the same request the tool does - a PUT of the
  package as multipart form data with the key in the X-NuGet-ApiKey header -
  and keeps the key in this process's environment only.

  Needs PowerShell 7 (pwsh) or Windows PowerShell with .NET 4.5 or later.
  The key is CHOCOLATEY_API_KEY.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory)][string]$Package,
  [string]$Source = 'https://push.chocolatey.org/'
)
$ErrorActionPreference = 'Stop'
$key = $env:CHOCOLATEY_API_KEY
if (-not $key) { throw 'CHOCOLATEY_API_KEY is not set' }
if (-not (Test-Path -LiteralPath $Package)) { throw "missing $Package" }

Add-Type -AssemblyName System.Net.Http
$client = New-Object System.Net.Http.HttpClient
$stream = [IO.File]::OpenRead((Resolve-Path -LiteralPath $Package).Path)
try {
  $form = New-Object System.Net.Http.MultipartFormDataContent
  $file = New-Object System.Net.Http.StreamContent($stream)
  $file.Headers.ContentType = New-Object System.Net.Http.Headers.MediaTypeHeaderValue('application/octet-stream')
  $form.Add($file, 'package', 'package.nupkg')
  $request = New-Object System.Net.Http.HttpRequestMessage([System.Net.Http.HttpMethod]::Put, ($Source.TrimEnd('/') + '/api/v2/package/'))
  $request.Headers.Add('X-NuGet-ApiKey', $key)
  $request.Content = $form
  $response = $client.SendAsync($request).GetAwaiter().GetResult()
  $body = $response.Content.ReadAsStringAsync().GetAwaiter().GetResult()
  if (-not $response.IsSuccessStatusCode) {
    # The body can name the rule that refused the package, never the key.
    throw "Chocolatey answered $([int]$response.StatusCode) $($response.ReasonPhrase): $body"
  }
  Write-Host "Chocolatey accepted $(Split-Path -Leaf $Package) ($([int]$response.StatusCode))."
} finally {
  $stream.Dispose()
  $client.Dispose()
}
