# Fails the build if the image is missing what backroom needs to drive it.
# Compatible with Windows PowerShell 5.1. The amd64 counterpart of
# images/windows-arm64/scripts/Test-ImageContents.ps1: the agent talks over COM1
# and no virtio driver is required.
$ErrorActionPreference = 'Stop'
$failures = @()

if (-not (Test-Path 'C:\backroom\backroom-agent.exe')) { $failures += 'backroom-agent.exe is not installed' }
$task = Get-ScheduledTask -TaskName 'BackroomAgent' -ErrorAction SilentlyContinue
if (-not $task) {
    $failures += 'BackroomAgent task is not registered'
} elseif (($task.Actions | ForEach-Object { $_.Arguments }) -notmatch 'COM1') {
    $failures += 'BackroomAgent task does not use COM1'
}
foreach ($script in 'Shutdown-Image.ps1', 'Lock-BuildAccess.ps1', 'Complete-Image.ps1') {
    if (-not (Test-Path "C:\backroom\$script")) { $failures += "$script is not installed" }
}

if ($failures.Count -gt 0) {
    $failures | ForEach-Object { Write-Error $_ -ErrorAction Continue }
    exit 1
}
Write-Output 'image contents OK'
