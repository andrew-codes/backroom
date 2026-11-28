<#
.SYNOPSIS
First-boot lockdown of a clone: close build-only access.

.DESCRIPTION
Runs once as SYSTEM on the first boot after the Packer template is cloned. It
removes the build WinRM firewall rule and listener settings, gives the built-in
Administrator account a random password and disables it (unless
-KeepAdministrator), then unregisters its own startup task. A clone is then
reachable only through the QEMU guest agent and the non-admin runner account.
#>
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingConvertToSecureStringWithPlainText', '', Justification='A throwaway random value is set only to lock the account; it is never stored or used.')]
[CmdletBinding()]
param(
    [switch]$KeepAdministrator
)

$ErrorActionPreference = 'Continue'

Get-NetFirewallRule -DisplayName 'backroom-build-winrm' -ErrorAction SilentlyContinue | Remove-NetFirewallRule
Set-Item -Path WSMan:\localhost\Service\AllowUnencrypted -Value $false -ErrorAction SilentlyContinue
Set-Item -Path WSMan:\localhost\Service\Auth\Basic -Value $false -ErrorAction SilentlyContinue
Disable-PSRemoting -Force -ErrorAction SilentlyContinue

if (-not $KeepAdministrator) {
    $bytes = New-Object byte[] 32
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    $random = ConvertTo-SecureString -String ([Convert]::ToBase64String($bytes)) -AsPlainText -Force
    Set-LocalUser -Name 'Administrator' -Password $random
    Disable-LocalUser -Name 'Administrator'
}

Unregister-ScheduledTask -TaskName 'backroom-first-boot-lockdown' -Confirm:$false -ErrorAction SilentlyContinue
