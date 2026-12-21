# 0063 - Windows images keep the display on when idle

Status: accepted. Applies to the scripted Windows builds (`images/windows-amd64` with Packer and with `Build-HyperVImage.ps1`, `images/windows-arm64`) and to the steps for a disk you prepare yourself.

- Symptom: `backroom screenshot` of an idle Windows guest is all black. In a Windows 11 Pro 25H2 guest on the qemu driver, the picture was the lock screen at 270 s idle and black at 300 s. An `exec` two minutes earlier did not reset the timer.
- Cause: the Balanced plan's "Turn off display after" (`VIDEOIDLE`) is 300 s on AC and 180 s on battery, and only keyboard and mouse input resets it. The agent runs commands as SYSTEM and sends no input.
- Fix: `images/windows-arm64/scripts/Disable-DisplayTimeout.ps1` runs `powercfg /change monitor-timeout-ac 0` and `monitor-timeout-dc 0`. Both Packer builds run it right after `Disable-AutomaticUpdates.ps1`; `Finish-Image.ps1` does the same for the Hyper-V build. `Test-ImageContents.ps1` and `Finish-Image.ps1` fail the build when either timeout is not 0. They read the two last hex values of `powercfg /query`, because its text is localized.
- After: a guest from a rebuilt Packer image was still lit after 15 minutes idle, and both timeouts read 0. With the timeout set to 1 minute by hand it was black after 100 s, and `backroom input key <name> escape` lit it again on the sign-in screen.
- Battery too: Hyper-V and VMware can pass the host's battery to a guest.
- The lock screen timeout stays at its default (`VIDEOCONLOCK`, 60 s, hidden). A guest at the sign-in screen ignored it, and with `VIDEOIDLE` at 0 a signed-in session locked with Win+L was still lit after 109 s.
- Sleep needs nothing: `powercfg /a` in the guest lists no available standby state (S3 is disabled by "Graphics", the basic display driver).
- Rejected:
  - The group policy "Turn off the display (plugged in)". A policy overrides the plan, so a person or a `provision` step could no longer change the timeout with `powercfg`.
  - Sending a key or a mouse move before each screenshot. It is input the caller did not ask for, and it can dismiss the lock screen or act on the app under test.
- Existing images keep the timeout until they are built again.
