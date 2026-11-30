# Closes the build-only access: WinRM Basic and unencrypted, the build firewall
# rule, PowerShell remoting, and the build account, then shuts the VM down. Runs
# as SYSTEM from the one-shot scheduled task BackroomLockBuildAccess that
# Shutdown-Image.ps1 starts, after a delay that lets Packer's shutdown WinRM
# call return. The shutdown is issued only after the lockdown succeeded, so a
# failed or never-run lockdown leaves the VM running and Packer times out at
# stepShutdown instead of writing an image with open build access. Never
# run it as a Packer provisioner: once Basic auth is off and the account is
# disabled, Packer's next WinRM request is rejected with HTTP 401 and the build
# fails at stepShutdown. Compatible with Windows PowerShell 5.1.
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingConvertToSecureStringWithPlainText', '', Justification='A throwaway random value is set only to lock the account; it is never stored or used.')]
param([int]$DelaySeconds = 0)
$ErrorActionPreference = 'Stop'
try {
    Start-Transcript -Path 'C:\Windows\Temp\backroom-lock.log' -Force | Out-Null
    if ($DelaySeconds -gt 0) { Start-Sleep -Seconds $DelaySeconds }

    Remove-NetFirewallRule -DisplayName 'backroom-build-winrm' -ErrorAction SilentlyContinue
    Disable-PSRemoting -Force
    Set-Item WSMan:\localhost\Service\AllowUnencrypted -Value $false
    Set-Item WSMan:\localhost\Service\Auth\Basic -Value $false

    # The build password is known to whoever ran the build; randomize it and keep
    # the account disabled. The agent runs as SYSTEM and needs no logon.
    $bytes = New-Object byte[] 24
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    $random = ConvertTo-SecureString ([Convert]::ToBase64String($bytes)) -AsPlainText -Force
    Set-LocalUser -Name 'Administrator' -Password $random
    Disable-LocalUser -Name 'Administrator'

    Unregister-ScheduledTask -TaskName 'BackroomLockBuildAccess' -Confirm:$false -ErrorAction SilentlyContinue
    Write-Host 'backroom build access closed'
    shutdown.exe /s /t 5 /f /d p:4:1 /c 'Packer shutdown'
    if ($LASTEXITCODE -ne 0) { throw "shutdown.exe exited with $LASTEXITCODE" }
}
catch {
    Write-Host "lockdown failed: $_"
    exit 1
}
finally {
    Stop-Transcript -ErrorAction SilentlyContinue | Out-Null
}
