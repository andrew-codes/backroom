# Fails the build if the image is missing what backroom needs to drive it.
# Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'
$failures = @()

if (-not (Test-Path 'C:\backroom\backroom-agent.exe')) { $failures += 'backroom-agent.exe is not installed' }
if (-not (Get-ScheduledTask -TaskName 'BackroomAgent' -ErrorAction SilentlyContinue)) { $failures += 'BackroomAgent task is not registered' }
foreach ($script in 'Shutdown-Image.ps1', 'Lock-BuildAccess.ps1') {
    if (-not (Test-Path "C:\backroom\$script")) { $failures += "$script is not installed" }
}
foreach ($name in 'viostor', 'netkvm') {
    if (-not (Get-Service -Name $name -ErrorAction SilentlyContinue)) { $failures += "driver service $name is missing" }
}
if (-not (Get-WindowsDriver -Online | Where-Object { $_.OriginalFileName -like '*\vioser.inf' })) { $failures += 'driver vioser.inf is not in the driver store' }

if ($failures.Count -gt 0) {
    $failures | ForEach-Object { Write-Error $_ -ErrorAction Continue }
    exit 1
}
Write-Output 'image contents OK'
