# Closes the build-only access: WinRM Basic and unencrypted, the build firewall
# rule, PowerShell remoting, and the build account. Runs as SYSTEM from the
# one-shot scheduled task BackroomLockBuildAccess that Shutdown-Image.ps1
# registers, after a delay that lets Packer's shutdown WinRM call return. Never
# run it as a Packer provisioner: once Basic auth is off and the account is
# disabled, Packer's next WinRM request is rejected with HTTP 401 and the build
# fails at stepShutdown. Compatible with Windows PowerShell 5.1.
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingConvertToSecureStringWithPlainText', '', Justification='A throwaway random value is set only to lock the account; it is never stored or used.')]
param([int]$DelaySeconds = 0)
$ErrorActionPreference = 'Stop'
Start-Transcript -Path 'C:\Windows\Temp\backroom-lock.log' -Force | Out-Null
try {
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
}
catch {
    # Do not let an image with open build access be written: cancel the pending
    # shutdown so Packer fails at stepShutdown instead of producing it.
    Write-Host "lockdown failed: $_"
    shutdown.exe /a | Out-Null
    exit 1
}
finally {
    Stop-Transcript | Out-Null
}
