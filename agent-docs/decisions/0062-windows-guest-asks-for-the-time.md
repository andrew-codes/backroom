# 0062 - A Windows guest asks for the time, a paused one on qemu gets its clock set too, and Hyper-V sets its own

Status: accepted (a Windows guest was 7 to 10 seconds behind after `pause --save` and `resume`, over the 5 seconds `scripts/verify-save-state.sh` allows). Replaces the Windows command and the 20 second limit in "Guest clock after a restore" of 0038, adds a step to the qemu `Resume` of 0029, and drops the Hyper-V step of 0038 for a Windows guest.

- Cause: the host's time was on the command line of `Set-Date`, so it was as old as PowerShell's start by the time it was set. PowerShell took 3 to 20 seconds to start in a Windows 11 guest, more on a busy host. `date` on a Linux guest starts at once, so its command is unchanged.
- Fix: `guestClockCommand` makes PowerShell print `ready` and read the time, in unix milliseconds, from standard input. `clockAnswer` in `internal/backend/guestclock.go` takes the host's time at that first output. `Get-Date` runs before `ready` because it loads the module `Set-Date` is in, which takes seconds too.
- The time on the command line stays as the fallback for an empty input. The agent client sends no stdin to an agent that predates it (0016), so an old image behaves as before.
- `clockStepTimeout` is 1 minute, not 20 seconds. On a host with a load of 27, PowerShell printed nothing for 20 seconds and the clock stayed 43 seconds behind.
- Plain `pause`: the guest's clock stands still, so it is behind by the whole pause. The qemu `Resume` now runs the step for a Windows guest that was `paused` (`stepPausedGuestClock`). `resume` then takes as long as PowerShell needs, where it was instant.
- A command that ran through a plain pause still holds COM1, and the agent serves one client at a time. `Resume` waits `pausedAgentWait` (5 s) for the agent, then warns and leaves the clock. A restore has no such client: its host process is new.
- Measured on a Windows 11 amd64 guest on qemu with KVM, on a busy host (load 17 to 29). The guest answered 20 lines in a row with its time, so each number is right to about 0.1 s:

  | Seconds behind after `resume` | Before | After |
  | --- | --- | --- |
  | `pause --save`, 8 to 20 s away | 10.2 | 0.2, 0.2, 0.2, 0.2 |
  | `pause`, 20 s | 20.2 | 0.2, 0.3 |
  | `pause`, 60 s | not run | 0.3 |
  | `pause` with a command that runs through it, 10 s | not run | 10.3, with the warning |

  `resume` after a plain pause took 7, 11 and 23 s, and 0.01 s before. `scripts/verify-save-state.sh -g windows` failed its clock check before (off by 8 and 13 s). It passed every check with this change, at its default 5 seconds.

- Hyper-V: a restored Windows guest gets no step. Hyper-V's Time Synchronization integration service, on by default, sets its clock as it runs again. Measured on a Windows 11 PC with Hyper-V, Windows 11 guest, seconds behind after `resume`:
  - With a step that timed out, so with Hyper-V's service alone: 0.20 to 0.34 after `pause --save` (3 rounds). After a plain `pause` of 20 and 60 s, which has no step: 0.17 to 0.22 (4 rounds).
  - The step of this record timed out at 1 minute in 2 of 3 restores, and `resume` took 80 and 91 s against 35 s. The old step timed out at 20 s in 1 of 3. The one step that worked left the guest 0.76 s behind. Why the step timed out is unknown: no agent trace was taken.
  - A Linux guest on `hyperv` keeps its step, since `date` starts at once and its time service was not measured.
  - A plain `pause` runs the same Hyper-V code as before. `resume` took 12 to 20 s there, before and after this record.
- Rejected:
  - Adding the expected delay to the time. The start of PowerShell varied between 3 and over 20 seconds.
  - Two execs, one to warm PowerShell up. The second still starts a PowerShell, and it doubles the wait.
  - `w32tm /resync`. It needs a network and a time server, and the image needs neither today.
  - Setting the clock from the Windows agent itself. It is exact, but it works only with rebuilt images.
- Tests: `guestclock_test.go` runs the exchange on a `synctest` clock with a guest that takes 9 seconds to ask. `guestclock_windows_test.go` runs the real command in PowerShell with a stand-in `Set-Date`, on the Windows CI job. `qemu_pause_test.go` covers the plain pause.

## Not done

- A Linux guest after a plain `pause` is behind by the length of the pause (20.4 s after 20 s on qemu). So are the guests of the other drivers that can pause, as far as known: vz and firecracker were not measured.
- A Hyper-V host whose Time Synchronization service is off for the VM leaves a restored Windows guest behind. backroom does not turn the service off, and does not check it.
