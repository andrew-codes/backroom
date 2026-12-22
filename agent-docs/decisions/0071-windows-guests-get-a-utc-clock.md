# 0071 - Windows guests on qemu and libvirt get a UTC clock

Status: accepted (a Windows 11 guest on qemu was 18,000 seconds behind its host right after `up`, on a host 5 hours behind UTC). Replaces `-rtc base=localtime` in the machine of 0047 and `<clock offset='localtime'>` in the libvirt Windows definition of 0036.

- Cause: Windows reads the hardware clock (RTC) as the local time of its own time zone, and backroom's Windows images are set to UTC (`-TimeZone` of `Build-HyperVImage.ps1` and `windows_timezone` of the Packer builds, `UTC` by default). The qemu driver gave a Windows amd64 guest `-rtc base=localtime` and the libvirt driver `<clock offset='localtime'/>`, so the RTC held the host's local time and the guest took it for UTC. The guest was off by the host's UTC offset: behind on a host west of UTC, ahead on a host east of it.
- Fix: `qemu.Machine.argsWindowsAMD64` passes `-rtc base=utc`, and `libvirtDomainXML` writes `<clock offset='utc'/>` for a Windows guest. The guest's clock no longer depends on the host's time zone. A Windows arm64 guest on qemu and every Linux guest already had a UTC RTC, QEMU's default.
- qemu builds the command line at every start, so a VM an earlier version made gets the UTC clock at its next start, a restore included. libvirt keeps the definition from `up`, so a guest an earlier version defined keeps the local clock until `down` and `up`.
- A saved state records the digest of the qemu command line (0038), so the new `-rtc` made every Windows amd64 state an earlier version saved stale, and `pause-to-disk.md` promises that a saved VM survives an upgrade. `qemuMachineDigest` puts a Windows guest's `-rtc base=utc` into the digest as `base=localtime`, so the digest is the one an earlier version recorded. The RTC's base changes nothing the stream loads into: QEMU loads the RTC's time from the stream, and the clock step after a restore (0066) sets the guest's time, so the restored guest is right. Checking a second, earlier digest instead was rejected: it gave the restore two digests to choose between for one setting that does not matter to the stream.
- Measured on an Ubuntu 24.04 host with KVM, QEMU 11.1.2 and libvirt 12.8.0 (a `qemu:///session` connection), a Windows 11 amd64 guest with network off, seconds the guest was behind the host right after `up` (negative: ahead), the host's time zone set by `TZ`. Each range spans the middles of 20 exchanges in a row:

  | Host time zone | Driver | Before | After |
  | --- | --- | --- | --- |
  | America/New_York, UTC-5 | qemu | 18,000.1, and 18,000.7 to 18,000.8 in a second boot | 0.0 to 0.2 |
  | Asia/Tokyo, UTC+9 | qemu | -32,400.1 to -32,400.0 | 0.1 to 0.2 |
  | Asia/Kolkata, UTC+5:30 | qemu | not run | -0.5 to -0.2 |
  | America/New_York, UTC-5 | libvirt | 18,000.7 to 18,000.8 | 0.0 to 0.2 |

  With this change, `pause --save` of 20 s left the guest 0.3 to 0.5 s behind after `resume`, and a plain `pause` of 20 s 0.1 to 0.2 s.
- Upgrade, measured the same way in two runs: a guest that main's backroom booted and saved with `pause --save` resumed with this change in 7.9 s and 15.8 s, with the boot time it had before, 0.2 to 0.4 s behind. `up --fresh` then booted it with `-rtc base=utc`, 0.3 to 0.7 s behind.
- Rejected:
  - Setting the clock through the guest agent after boot, as after a restore (0066). The guest boots and runs with the wrong time until PowerShell starts, 3 to 20 seconds and more on a busy host, and `up` waits for it.
  - `RealTimeIsUniversal` in the image, which makes Windows read the RTC as UTC whatever its time zone. The images are already UTC, so the driver change alone fixes them, with no rebuild. The registry value would also change what an image does on the drivers that still give a local clock (Not done).
- Hyper-V: unchanged. Its time synchronization service sets a Windows guest's clock. On a Windows 11 PC with Hyper-V, a booted Windows 11 guest was 0.21 to 0.24 seconds from the host two minutes after `up`.
- Tests: `TestArgsWindowsAMD64` and `TestLibvirtWindowsXML` check the UTC clock, and `TestQEMURestoresAWindowsStateSavedWithALocalClock` checks that a state saved with the local clock resumes and one with another change does not.

## Not done

- `proxmox`, `virtualbox` and `vmware` were not changed or measured. Proxmox turns its `localtime` option on for a Windows `ostype`, and VirtualBox keeps the RTC on local time unless `--rtc-use-utc` is on, so a Windows guest there is expected to be off by the host's UTC offset. What VMware does was not checked.
- An image whose time zone is not UTC is off by that zone's UTC offset on `qemu` and `libvirt`. The docs say to keep the image on UTC.
