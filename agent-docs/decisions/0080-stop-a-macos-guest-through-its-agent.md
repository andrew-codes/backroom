# 0080 - A stop of a macOS guest goes through its agent

Status: accepted. Refines 0009, and the `vz` part of the stop line of 0015.

- Ask: `down`, `--stop` and every other stop of a macOS guest at its desktop end in a few seconds, and the guest records a shutdown, not a crash.
- Cause: `VZVirtualMachine.requestStop` presses the guest's power button. At the desktop macOS then asks "Are you sure you want to shut down your computer now?" and waits for an answer without a time limit. At the login window it does nothing. The host process waited its 60 s and cut the power. Seen on macOS 27.3.1 with a macOS 27.3.1 guest.
- Fix: `Host.StopWithin` has the guest agent, which runs as root, run `/sbin/shutdown -h now`. It sits in the host process, so `Stop`, `StopGraceful`, a failed `up` and a signal to the host process all use it.
- macOS ends the agent before the agent can answer. After an answered ping, a connection that breaks counts as asked. The host then waits for the guest and neither presses the button nor cuts the power early.
- A guest that is still booting has no agent yet, so the host asks again on every poll until the agent takes the command.
- `RequestStop` stays for a guest whose agent cannot be reached. It is pressed once. An attempt to reach the agent ends after `agentWait` (5 s), so an agent that hangs does not use up the grace period.
- The grace period is unchanged: 60 s, or `stop_timeout`. When it ends, the power is cut.
- Linux guests are unchanged (0010): power button, then 5 s.
- Measured with the fix, from the command to its end: 5.4 to 7.5 s at the desktop, at the login window, paused, right after `up` and 2.5 s into a boot, and 9.0 s with TextEdit open. Two stops while the Mac also ran lint and tests took 11.1 and 13.8 s. With no agent running it is still 60 s and a power cut.
- `last` can list a new VM's first session as `crash` when the stop comes within seconds of its first desktop: 3 of 7 such stops with the fix, and 3 of 5 where the guest itself ran `shutdown -h now`, so the cause is in macOS. A stop 15 s after that desktop, and every stop of a later session with the fix, was listed as `shutdown`. `/var/log/com.apple.xpc.launchd/launchd.log.1` is the better witness: an orderly shutdown ends in `Will be calling reboot(2)` and `bye`, also when `last` says `crash`, and a power cut does not.

## Not chosen

- Pressing Return in the guest to confirm the dialog: it needs the desktop, and the key goes to whatever is in front when the dialog is not.
- `osascript` asking System Events to shut down: it needs the signed-in user and a permission, and a program with an unsaved document can refuse.
