# 0062 - A Windows guest asks for the time, and a paused one gets its clock set too

Status: accepted (a Windows guest was 7 to 10 seconds behind after `pause --save` and `resume`, over the 5 seconds `scripts/verify-save-state.sh` allows). Replaces the Windows command and the 20 second limit in "Guest clock after a restore" of 0038, and adds a step to the qemu `Resume` of 0029.

- Cause: the host's time was on the command line of `Set-Date`, so it was as old as PowerShell's start by the time it was set. PowerShell took 3 to 20 seconds to start in a Windows 11 guest, more on a busy host. `date` on a Linux guest starts at once, so its command is unchanged.
- Fix: `guestClockCommand` makes PowerShell print `ready` and read the time, in unix milliseconds, from standard input. `clockAnswer` in `internal/backend/guestclock.go` takes the host's time at that first output. `Get-Date` runs before `ready` because it loads the module `Set-Date` is in, which takes seconds too.
- The time on the command line stays as the fallback for an empty input. The agent client sends no stdin to an agent that predates it (0016), so an old image behaves as before.
- `clockStepTimeout` is 1 minute, not 20 seconds. On a host with a load of 27, PowerShell printed nothing for 20 seconds and the clock stayed 43 seconds behind.
- Plain `pause`: the guest's clock stands still, so it is behind by the whole pause. The qemu `Resume` now runs the step for a Windows guest that was `paused` (`stepPausedGuestClock`). `resume` then takes as long as PowerShell needs, where it was instant.
- A command that ran through a plain pause still holds COM1, and the agent serves one client at a time. `Resume` waits `pausedAgentWait` (5 s) for the agent, then warns and leaves the clock. A restore has no such client: its host process is new.
- Measured on a Windows 11 amd64 guest on qemu with KVM, on a busy host. Each range holds the real value; its width is how long the read took:

  | Seconds behind after `resume` | Before | After |
  | --- | --- | --- |
  | `pause --save`, 20 s away | 4.4 to 10.1, 3.3 to 8.3 | -4.5 to 1.9, -2.9 to 1.2, -4.4 to 1.7 |
  | `pause`, 20 s | 16.2 to 22.1 | -3.8 to 1.9 |
  | `pause`, 60 s more | 74.0 to 82.8 | |

- Rejected:
  - Adding the expected delay to the time. The start of PowerShell varied between 3 and over 20 seconds.
  - Two execs, one to warm PowerShell up. The second still starts a PowerShell, and it doubles the wait.
  - `w32tm /resync`. It needs a network and a time server, and the image needs neither today.
  - Setting the clock from the Windows agent itself. It is exact, but it works only with rebuilt images.
- Tests: `guestclock_test.go` runs the exchange on a `synctest` clock with a guest that takes 9 seconds to ask. `guestclock_windows_test.go` runs the real command in PowerShell with a stand-in `Set-Date`, on the Windows CI job. `qemu_pause_test.go` covers the plain pause.

## Not done

- A Linux guest after a plain `pause` is behind by the length of the pause (20.4 s after 20 s on qemu). So are the guests of the other drivers that can pause, as far as known: vz and firecracker were not measured.
- Hyper-V was not run. A restore uses the same helper. Hyper-V's own time synchronization service can correct the clock after `Resume-VM`, so its `Resume` has no step until a run shows that it needs one.
