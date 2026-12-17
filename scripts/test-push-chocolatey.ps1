<#
.SYNOPSIS
  Check scripts/push-chocolatey.ps1 against a local stand-in for the Chocolatey push endpoint.

.DESCRIPTION
  Sends a small file as the package to http://localhost and checks what the stand-in received:
  a PUT to /api/v2/package/ with the key in the X-NuGet-ApiKey header and the file's bytes in
  a multipart body, and that a refusal from the server fails the script without printing the key.
  Nothing is sent to Chocolatey.
#>
$ErrorActionPreference = 'Stop'
$push = Join-Path $PSScriptRoot 'push-chocolatey.ps1'
$work = Join-Path ([IO.Path]::GetTempPath()) ("push-test-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $work | Out-Null
$pkg = Join-Path $work 'backroom.1.0.0.nupkg'
$payload = [byte[]](1..200 | ForEach-Object { $_ % 251 })
[IO.File]::WriteAllBytes($pkg, $payload)
$key = 'test-key-' + [guid]::NewGuid()
$failures = 0

function Start-Standin([int]$Status) {
  $port = 19000 + (Get-Random -Maximum 900)
  $listener = New-Object Net.HttpListener
  $listener.Prefixes.Add("http://localhost:$port/")
  $listener.Start()
  $task = $listener.GetContextAsync()
  [pscustomobject]@{ Listener = $listener; Task = $task; Url = "http://localhost:$port/"; Status = $Status }
}
function Complete-Standin($s) {
  if (-not $s.Task.Wait(20000)) { throw 'the push script sent nothing' }
  $ctx = $s.Task.Result
  $ms = New-Object IO.MemoryStream
  $ctx.Request.InputStream.CopyTo($ms)
  $seen = [pscustomobject]@{
    Method = $ctx.Request.HttpMethod
    Path   = $ctx.Request.Url.AbsolutePath
    Key    = $ctx.Request.Headers['X-NuGet-ApiKey']
    Type   = $ctx.Request.ContentType
    Body   = $ms.ToArray()
  }
  $ctx.Response.StatusCode = $s.Status
  $ctx.Response.Close()
  $s.Listener.Stop()
  $seen
}
function Find-Bytes([byte[]]$Haystack, [byte[]]$Needle) {
  $text = [Text.Encoding]::GetEncoding(28591)
  $text.GetString($Haystack).Contains($text.GetString($Needle))
}
function Check([bool]$Ok, [string]$Name) {
  if ($Ok) { Write-Host "ok   $Name" } else { Write-Host "FAIL $Name"; $script:failures++ }
}

# A source that accepts.
$s = Start-Standin 201
$env:CHOCOLATEY_API_KEY = $key
$ran = Start-Job -ScriptBlock { param($p, $pkg, $url, $key) $env:CHOCOLATEY_API_KEY = $key; & $p -Package $pkg -Source $url 2>&1 6>&1 } -ArgumentList $push, $pkg, $s.Url, $key
$seen = Complete-Standin $s
$out = Receive-Job $ran -Wait | Out-String
Remove-Job $ran
Check ($seen.Method -eq 'PUT') 'it sends a PUT'
Check ($seen.Path -eq '/api/v2/package/') 'it sends to /api/v2/package/'
Check ($seen.Key -eq $key) 'the key travels in the X-NuGet-ApiKey header'
Check ($seen.Type -like 'multipart/form-data*') 'the package is sent as multipart form data'
Check (Find-Bytes $seen.Body $payload) 'the body holds the package bytes'
Check ($out -match 'accepted') 'it reports the package as accepted'

# A source that refuses: the script must fail and must not print the key.
$s = Start-Standin 409
$ran = Start-Job -ScriptBlock { param($p, $pkg, $url, $key) $env:CHOCOLATEY_API_KEY = $key; try { & $p -Package $pkg -Source $url 2>&1; 'EXIT-OK' } catch { "EXIT-FAIL $($_.Exception.Message)" } } -ArgumentList $push, $pkg, $s.Url, $key
$null = Complete-Standin $s
$out = Receive-Job $ran -Wait | Out-String
Remove-Job $ran
Check ($out -match 'EXIT-FAIL') 'a refusal fails the script'
Check ($out -notlike "*$key*") 'a refusal does not print the key'

# No key: fail before any request.
$ran = Start-Job -ScriptBlock { param($p, $pkg) Remove-Item Env:\CHOCOLATEY_API_KEY -ErrorAction SilentlyContinue; try { & $p -Package $pkg -Source 'http://localhost:1/'; 'EXIT-OK' } catch { "EXIT-FAIL $($_.Exception.Message)" } } -ArgumentList $push, $pkg
$out = Receive-Job $ran -Wait | Out-String
Remove-Job $ran
Check ($out -match 'EXIT-FAIL.*CHOCOLATEY_API_KEY') 'without a key the script fails and names the variable'

Remove-Item $work -Recurse -Force
Remove-Item Env:\CHOCOLATEY_API_KEY -ErrorAction SilentlyContinue
if ($failures) { exit 1 }
