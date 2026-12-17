# Turns off automatic updates, so a guest never downloads, installs or
# restarts for an update on its own. An update's restart closes COM1, and with
# it the agent channel, in the middle of exec, cp or input, and a cumulative
# update slows the guest for minutes while it installs, then keeps it from
# answering while it shuts down and boots.
#
# Four group policies, each for a path the others leave open on Windows 11:
#   Configure Automatic Updates: Disabled (NoAutoUpdate): Windows updates,
#     the cumulative update and its restart among them.
#   Do not include drivers with Windows Updates: driver updates offered with
#     Windows Update.
#   Specify search order for device driver source locations: Do not search
#     Windows Update (SearchOrderConfig): a driver Windows looks up for a
#     device on its own, which still installed with the two above.
#   Turn off Automatic Download and Install of updates (Microsoft Store): app
#     updates, a few hundred downloads in a guest's first half hour.
# The Windows Update service stays as Windows ships it, so an update asked for
# still installs, from Settings or with Add-WindowsCapability. Microsoft
# Defender keeps updating its signatures, which never restarts the guest.
# Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'

$wu = 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate'
$au = "$wu\AU"
$drivers = 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\DriverSearching'
$store = 'HKLM:\SOFTWARE\Policies\Microsoft\WindowsStore'
foreach ($key in $wu, $au, $drivers, $store) {
    # New-Item -Force on a key that exists replaces it and drops its values.
    if (-not (Test-Path $key)) { New-Item -Path $key -Force | Out-Null }
}
New-ItemProperty -Path $au -Name 'NoAutoUpdate' -PropertyType DWord -Value 1 -Force | Out-Null
New-ItemProperty -Path $wu -Name 'ExcludeWUDriversInQualityUpdate' -PropertyType DWord -Value 1 -Force | Out-Null
New-ItemProperty -Path $drivers -Name 'SearchOrderConfig' -PropertyType DWord -Value 0 -Force | Out-Null
New-ItemProperty -Path $store -Name 'AutoDownload' -PropertyType DWord -Value 2 -Force | Out-Null
Write-Output 'automatic updates off'
