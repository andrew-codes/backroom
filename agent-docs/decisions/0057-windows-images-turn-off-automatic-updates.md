# 0057 - Windows images turn off automatic updates

Status: accepted. Applies to both scripted Windows builds (`images/windows-amd64`, `images/windows-arm64`) and to the steps for a disk you prepare yourself.

- Symptom: a Hyper-V guest from the Windows amd64 image installed the month's cumulative update by itself about 20 minutes after boot. TrustedInstaller then restarted it twice in four minutes ("Operating System: Upgrade (Planned)", System log event 1074). Each restart closed the COM1 pipe in the middle of an `exec` (`guest agent: No process is on the other end of the pipe.`). One shutdown took 471 s and the next boot 545 s.
- Cause: nothing in the build touched Windows Update, so every guest started from an image a few weeks old and caught up on its own.
- Fix: `images/windows-arm64/scripts/Disable-AutomaticUpdates.ps1` sets four group policies. Both builds run it as the first PowerShell provisioner, before the agent is installed, so the rest of the build runs with automatic updates off too. `Test-ImageContents.ps1` fails the build when any of the four values is missing or different.
  - Configure Automatic Updates: Disabled, `NoAutoUpdate` = 1 under `HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU` (documented in "Manage additional Windows Update settings", learn.microsoft.com/windows/deployment/update/waas-wu-settings).
  - Do not include drivers with Windows Updates, `ExcludeWUDriversInQualityUpdate` = 1 under `...\Windows\WindowsUpdate`.
  - Specify search order for device driver source locations: Do not search Windows Update, `SearchOrderConfig` = 0 under `...\Windows\DriverSearching`.
  - Turn off Automatic Download and Install of updates (Microsoft Store), `AutoDownload` = 2 under `HKLM\SOFTWARE\Policies\Microsoft\WindowsStore`.
- Measured on Windows 11 Pro 25H2 (build 26200.6584) guests on Hyper-V. Each guest with policies got the script on a first boot without a network, then booted with one, the state a guest from a rebuilt image starts in:
  - As built: about 1 GB downloaded and a restart pending by minute 17. During the install `exec` answers took up to 173 s, against 8 to 17 s before it.
  - `NoAutoUpdate` alone: no cumulative update and nothing pending in 63 minutes. The guest still installed a Microsoft audio processing driver within two minutes, and the Store started about 250 app downloads.
  - With the driver and Store policies too: download events fell from 260 to 11. The audio driver still installed, from an update service other than Windows Update's own.
  - With `SearchOrderConfig` too: in 54 minutes only Defender's signatures and platform installed, with no driver and nothing pending. `Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0` then installed on request in 821 s and asked for no restart.
- Why policies and nothing more: they are the documented switches and leave the Windows Update service running, so an update asked for still works: Check for updates in Settings, and `Add-WindowsCapability`, which downloads features on demand from Windows Update.
- Rejected:
  - Disabling the `wuauserv`, `UsoSvc` and `WaaSMedicSvc` services. It also blocks every update asked for, including `Add-WindowsCapability`, a common provision step, and the medic service exists to turn the other two back on.
  - Pointing Windows Update at an unreachable update server (`UseWUServer`). The same cost: features on demand fail unless another policy sends them to Windows Update directly.
  - Restart policies alone (active hours, no auto-restart with logged-on users). The download and install still slow the guest for minutes, active hours cover at most 18 hours, no user is logged on while the agent drives a guest, and Microsoft lists the logged-on-user policy among those to avoid on Windows 11.
  - `NoAutoUpdate` alone. It stops the cumulative update, but a driver still installs on its own, and a driver install can reset a device or ask for a restart.
  - Sysprep or a rebuild for every patch Tuesday. Guests are ephemeral copies; the image is the place to take updates, by building it again from a newer ISO.
- Limits: Microsoft Defender keeps updating its signatures and platform on its own. Those updates never restart the guest, and turning them off would leave every guest on stale signatures. An update a provision step or a person installs can still restart the guest; that is a choice, not something the guest does on its own.
- Existing images keep automatic updates on until they are built again.
