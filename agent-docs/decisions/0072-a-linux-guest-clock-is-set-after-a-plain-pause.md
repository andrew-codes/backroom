# 0072 - A Linux guest's clock is set after a plain pause, to the nearest second

Status: accepted (a Linux guest on qemu was 20.4 seconds behind after a 20 second `pause` and `resume`, and stayed there). Extends the plain pause step of 0066 to Linux guests, on qemu and vz. Changes the Linux command of "Guest clock after a restore" in 0038 to round the host's time.

- Cause: QEMU holds the guest's clock still from `stop` to `cont`, so the guest does not count the pause. The Virtualization framework does the same on vz. 0066 set the clock after a plain pause only for a Windows guest on qemu.
- Fix: `stepPausedGuestClock` moves to `internal/backend/guestclock.go` and runs for every guest that `clockCommand` knows, so Linux and Windows. It waits `pausedAgentWait` (5 s) for the agent, then runs `stepGuestClock`. A macOS guest has no clock command and is skipped before the wait.
  - qemu: `Resume` calls it for every guest that was `paused`.
  - vz: `Resume` calls it when the host process said the guest was paused. A macOS guest is skipped.
  - hyperv: no step. Hyper-V's time synchronization service (`hv_utils` in a Linux guest) sets the clock of a Linux guest on resume, as 0066 found for a Windows guest. A `date -s` step left a Linux guest further behind than Hyper-V did, see below.
  - firecracker: no step. Firecracker does not hold the guest's clock: a Linux guest was 0.14 s behind the host before and after pauses of 20 and 60 s on main, the same offset it had at boot.
- Rounding: `date -s @<seconds>` takes whole seconds, in GNU coreutils and in busybox. Truncated, the guest was 0.08, 0.95, 0.77, 0.62 and 0.09 s behind after five rounds. `guestClockCommand` now rounds the host's time to the nearest second, so the offset stays within half a second plus the exec's latency. The restore step uses the same command.
- A command that runs through a plain pause holds an agent channel that serves one client at a time (the serial port or the virtio-serial port on qemu). `resume` then warns after 5 s and leaves the clock, as for a Windows guest in 0066. vz reaches the agent over vsock, which takes more than one client.
- Measured on qemu 11.1.2 with KVM, amd64 Linux disk image, 2 vCPUs, on a host with a load of 10 to 23. Each reading is the tightest of 5 `exec date +%s.%N` exchanges. A negative number means the guest is ahead:

  | Seconds behind after `resume` on qemu | Before | After, truncated | After, rounded |
  | --- | --- | --- | --- |
  | `pause`, 20 s | 20.1, 20.8 | 0.08, 0.77, 0.09 | -0.27 to 0.27, in 5 rounds |
  | `pause`, 60 s | 80.8, from 20.8 before it | 0.95 | 0.40 to 0.44 |
  | `pause`, 5 s | not run | 0.62 | -0.31 to -0.28 |
  | `pause` with a command that runs through it, 10 s | not run | the warning, clock left | not run |

  `resume` took 39 to 356 ms with the step, and 16 to 31 ms before. After the warning, the command finished, and a second `pause` and `resume` left the guest -0.03 to 0.02 s off. Every reading 30 s after `resume` matched the one right after it.

- Measured on vz on an Apple silicon Mac, arm64 Linux image (Debian kernel, busybox), 2 vCPUs, the same way:

  | Seconds behind after `resume` on vz | Before | After, rounded |
  | --- | --- | --- |
  | `pause`, 20 s | 19.62 | -0.25 to -0.24 |
  | `pause`, 60 s | 79.66, from 19.62 before it | 0.00 to 0.01 |

  `resume` took 20 to 48 ms before and with the step. The guest stayed behind 30 s later before the step.

- Measured on hyperv on a Windows 11 PC with Hyper-V, amd64 Linux image for Hyper-V, 2 vCPUs. The agent channel took 0.4 to 0.64 s for a round trip there, so each reading spans about half a second. One `exec` read `date +%s.%N` 12 times, and the shortest round trip counts:

  | Seconds behind after `resume` on hyperv | Without a step | With the `date -s` step |
  | --- | --- | --- |
  | `pause`, 20 s, first time | -0.18 to 0.35 | -0.05 to 0.48 |
  | `pause`, 20 s, second time | -0.16 to 0.36 | 0.35 to 0.88 |

  A coarser run with pauses of 20 and 60 s put the guest at most 0.66 s behind without a step, so the lag does not grow with the pause. The step makes it worse: the guest gets the host's time rounded to a whole second, and late by the channel's latency. `resume` took 15 to 24 s on that PC with either binary.

- Rejected:
  - A fraction of a second on the command line (`date -s @<seconds>.<fraction>`). GNU `date` takes it, but busybox `date` in the minimal images refuses it.
  - Waiting on the host for the next whole second before the step. It is exact to the exec's latency, but it adds up to a second to every `resume` and restore.
  - A time service in the image, such as chrony. Config and image stay separate, and the guest has no time server without a network.
- Tests: `TestQEMUResumeSetsTheClockOfAPausedLinuxGuest` checks the exact command once per pause. `TestVZResumeSetsTheClockOfAPausedLinuxGuest` checks that the step runs once per pause, `TestVZResumeLeavesAMacOSGuestClockAlone` that a macOS guest gets none and no wait for its agent, and `TestHyperVResumeLeavesTheGuestClockToHyperV` that neither a Linux nor a Windows guest on hyperv gets one. `TestGuestClockCommand` covers the rounding. `checkLinuxClockAfterPause` pauses a real guest for 8 s and fails if its clock is more than 2 s off after `resume`, in `TestE2EGuestLifecycle` on qemu and in `TestE2EHyperVGuestLifecycle` with a Linux guest. Without the qemu step it failed 8.34 s behind. On hyperv it checks Hyper-V's own time synchronization.

## Not done

- No automated test pauses a real Linux guest on vz: `TestVZLinuxIntegration` covers pause to disk only.
- A Linux guest on hyperv that `resume` or `up` brings back from a saved state still gets the `date -s` step of 0038. Whether Hyper-V's time synchronization sets it better there was not measured.
- A booted Linux guest on qemu reads the real-time clock in whole seconds, so it starts up to a second behind (0.78 s in the runs above). This record does not change that.
