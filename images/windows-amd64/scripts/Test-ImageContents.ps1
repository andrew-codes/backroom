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
# The values Disable-AutomaticUpdates.ps1 sets.
foreach ($policy in @(
        @('HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU', 'NoAutoUpdate', 1),
        @('HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate', 'ExcludeWUDriversInQualityUpdate', 1),
        @('HKLM:\SOFTWARE\Policies\Microsoft\Windows\DriverSearching', 'SearchOrderConfig', 0),
        @('HKLM:\SOFTWARE\Policies\Microsoft\WindowsStore', 'AutoDownload', 2))) {
    $key, $name, $want = $policy
    $value = (Get-ItemProperty -Path $key -Name $name -ErrorAction SilentlyContinue).$name
    if ($value -ne $want) { $failures += "automatic updates are on: $name under $key is not $want" }
}
# powercfg prints the plugged-in and the battery timeout last, in hex. Its text
# is localized, so only the numbers are read.
$timeouts = @([regex]::Matches((powercfg.exe /query SCHEME_CURRENT SUB_VIDEO VIDEOIDLE | Out-String), '0x[0-9a-fA-F]{8}').Value | Select-Object -Last 2)
if (($timeouts -join ' ') -ne '0x00000000 0x00000000') { $failures += "the display turns off when idle: its timeouts are $timeouts, not 0" }

if ($failures.Count -gt 0) {
    $failures | ForEach-Object { Write-Error $_ -ErrorAction Continue }
    exit 1
}
Write-Output 'image contents OK'
