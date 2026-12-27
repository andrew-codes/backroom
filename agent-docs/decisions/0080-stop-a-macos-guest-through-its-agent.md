# 0080 - A stop of a macOS guest goes through its agent

Status: accepted. Refines 0009, and the `vz` part of the stop line of 0015.

- Ask: `down`, `--stop` and every other stop of a macOS guest at its desktop end in a few seconds, and the guest records a shutdown, not a crash.
- Cause: `VZVirtualMachine.requestStop` presses the guest's power button. At the desktop macOS then asks "Are you sure you want to shut down your computer now?" and waits for an answer without a time limit. At the login window it does nothing. The host process waited its 60 s and cut the power. Seen on macOS 27.3.1 with a macOS 27.3.1 guest.
- Fix: `Host.StopWithin` has the guest agent, which runs as root, run `/sbin/halt`. It sits in the host process, so `Stop`, `StopGraceful`, a failed `up` and a signal to the host process all use it.
- macOS ends the agent before the agent can answer. After an answered ping, a connection that breaks counts as asked. The host then waits for the guest and neither presses the button nor cuts the power early.
- A guest that is still booting has no agent yet, so the host asks again on every poll until the agent takes the command.
- `RequestStop` stays for a guest whose agent cannot be reached. It is pressed once. One attempt to ask the agent ends after `agentWait` (5 s), so an agent that hangs does not use up the grace period. A `halt` that flushes for longer than that still runs, because the agent keeps running a plain `exec` whose host hung up.
- The grace period is unchanged: 60 s, or `stop_timeout`. When it ends, the power is cut.
- Linux guests are unchanged (0010): power button, then 5 s.
- Measured with the fix, from the command to its end: 5.4 to 12.8 s, most of them 6 to 8 s, at the desktop, at the login window, paused, right after `up` and 2.5 s into a boot. An unsaved TextEdit document did not hold the stop up; its changes were lost. With no agent running it is still 60 s and a power cut.
- Why `halt` and not `shutdown -h now`: both write the shutdown entry that `last` reads and then have launchd do the same shutdown, which first ends `syslogd`, the process that stores the entry. `shutdown` leaves about 3 ms in between. `halt` flushes the disks first, which left 77 to 252 ms. With `shutdown -h now`, 7 of 23 first sessions of new VMs and 1 of 8 later ones were listed as `crash`. With `halt`, all 19 first sessions and all 7 later ones were listed as `shutdown`. Seen on macOS 27.3.1.
- `/var/log/com.apple.xpc.launchd/launchd.log.1` in the guest shows how the last shutdown went when `last` is in doubt: an orderly one ends in `Will be calling reboot(2)` and `bye`, a power cut does not.

## Not chosen

- Pressing Return in the guest to confirm the dialog: it needs the desktop, and the key goes to whatever is in front when the dialog is not.
- `osascript` asking System Events to shut down: it needs the signed-in user and a permission, and a program with an unsaved document can refuse.
