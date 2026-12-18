# Runs once, inside the temporary Hyper-V VM that Build-HyperVImage.ps1 boots,
# as the first logon command of the answer file. It turns the applied Windows
# image into the backroom image: automatic updates off, the guest agent on
# COM1, the build account locked, build leftovers removed, then shutdown. The
# host decides whether it worked by mounting the disk afterwards and looking
# for C:\backroom\finish.ok, never by the VM merely powering off.
# Compatible with Windows PowerShell 5.1.
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingConvertToSecureStringWithPlainText', '', Justification='A throwaway random value is set only to lock the account; it is never stored or used.')]
param()
$ErrorActionPreference = 'Stop'
$stage = Split-Path -Parent $MyInvocation.MyCommand.Path
$log = 'C:\Windows\Temp\backroom-finish.log'
$ok = $false
try {
    Start-Transcript -Path $log -Force | Out-Null

    & (Join-Path $stage 'Disable-AutomaticUpdates.ps1')
    & (Join-Path $stage 'Install-Agent.ps1') -AgentPath (Join-Path $stage 'backroom-agent-amd64.exe') -Channel com1

    # The same facts Test-ImageContents.ps1 checks for the Packer build. That
    # script also asks for the Packer-only lockdown scripts, so this build
    # checks the agent and the four update policies itself.
    $failures = @()
    if (-not (Test-Path 'C:\backroom\backroom-agent.exe')) { $failures += 'backroom-agent.exe is not installed' }
    $task = Get-ScheduledTask -TaskName 'BackroomAgent' -ErrorAction SilentlyContinue
    if (-not $task) {
        $failures += 'BackroomAgent task is not registered'
    } elseif (($task.Actions | ForEach-Object { $_.Arguments }) -notmatch 'COM1') {
        $failures += 'BackroomAgent task does not use COM1'
    }
    foreach ($policy in @(
            @('HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU', 'NoAutoUpdate', 1),
            @('HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate', 'ExcludeWUDriversInQualityUpdate', 1),
            @('HKLM:\SOFTWARE\Policies\Microsoft\Windows\DriverSearching', 'SearchOrderConfig', 0),
            @('HKLM:\SOFTWARE\Policies\Microsoft\WindowsStore', 'AutoDownload', 2))) {
        $key, $name, $want = $policy
        $value = (Get-ItemProperty -Path $key -Name $name -ErrorAction SilentlyContinue).$name
        if ($value -ne $want) { $failures += "automatic updates are on: $name under $key is not $want" }
    }
    if ($failures.Count -gt 0) { throw ($failures -join '; ') }

    # The build password is known to the host that ran the build. Randomize it
    # and keep the account disabled: the agent runs as SYSTEM and needs no logon.
    $bytes = New-Object byte[] 24
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    $random = ConvertTo-SecureString ([Convert]::ToBase64String($bytes)) -AsPlainText -Force
    Set-LocalUser -Name 'Administrator' -Password $random
    Disable-LocalUser -Name 'Administrator'

    # The answer file holds the build password in clear text.
    Remove-Item -Recurse -Force 'C:\Windows\Panther\unattend*.xml', 'C:\Windows\Panther\Unattend' -ErrorAction SilentlyContinue

    New-Item -ItemType File -Force -Path 'C:\backroom\finish.ok' | Out-Null
    $ok = $true
}
catch {
    Write-Output "finish failed: $_"
    Set-Content -Path 'C:\Windows\Temp\backroom-finish.failed' -Value "$_"
}
finally {
    Stop-Transcript -ErrorAction SilentlyContinue | Out-Null
}
# A failed run shuts down too, so the host reads the log at once instead of
# waiting out its timeout. The staging folder stays on failure for the same reason.
if ($ok) { Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue }
shutdown.exe /s /t 5 /f /c 'backroom image finished'
