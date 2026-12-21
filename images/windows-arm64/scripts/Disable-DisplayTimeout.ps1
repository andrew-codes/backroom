# Keeps the display on while a guest is idle. Windows turns it off after a few
# minutes without keyboard or mouse input, and exec and cp are not input, so a
# screenshot of a guest that an agent only drives through them comes out black.
# Both power sources are set because a virtual machine can report a battery.
# Compatible with Windows PowerShell 5.1.
$ErrorActionPreference = 'Stop'

foreach ($setting in 'monitor-timeout-ac', 'monitor-timeout-dc') {
    powercfg.exe /change $setting 0
    if ($LASTEXITCODE -ne 0) { throw "powercfg /change $setting 0 exited with $LASTEXITCODE" }
}
Write-Output 'display timeout off'
