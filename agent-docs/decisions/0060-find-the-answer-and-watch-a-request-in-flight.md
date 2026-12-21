# 0060 - The client finds its answer behind a stale piece, and watches a request the agent holds

Status: accepted (on session libvirt, the first `exec` after a boot of the amd64 Linux disk image hung, or exited 0 without its output). Refines 0054, whose "Not covered" is fix 2 here.

- Symptom: before 0054 the first `exec` after `up --wait` hung with no timeout, and an `exec` after a later boot exited 0 with empty output. After 0054 such an `exec` took 4.5 seconds instead of 0.8. An `exec` whose guest or agent restarted while the command ran hung forever, before and after 0054.
- Cause of the first part: `up --wait` pings, gives up after 2 s and connects again, so it leaves while the guest still answers earlier pings. The console keeps a piece of such an answer, cut anywhere and without its newline. The agent's next answer lands on the same line (`featu{"id":13523...}`), and the client dropped the whole line as noise. When that line was the ping's answer, the `exec` waited for it (forever before 0054, until the next ping after it). When it was an output frame, the output was lost and the exit code was still 0. Measured with a client that printed what it ignored: every ignored line of a hung, slow or wrong `exec` was a stale piece with this `exec`'s own answer behind it.
- Cause of the second part: a serial console outlives the agent. A new agent answers on it, but it does not know the request, and the client had no way to ask.
- Fix 1, the client: `DropStale` cuts a line at its last `{"id":`, where the answer it ends with begins. `ID` is `Response`'s first field and always written, and JSON escapes a quote inside a string, so no answer has it anywhere else. `channel.read`, the tunnel and the broker (0037) all use it. It is in `backroom`, so it works with every image.
- Fix 2, the client: `channel.watch` runs from before the request is written until its answer. Each time nothing came back for `watchPing` (15 s) it sends a ping with the request's ID in `Request.Of`. An agent that does not hold that request repeats the ID in `Response.Unknown`, which ends the wait with `ErrAnswerLost`. After `watchSilent` (20) pings in a row that brought nothing back, 5 minutes, it closes the connection and fails the same way. `ErrAnswerLost` means the guest can have run the request; `ErrUnanswered` means it did not.
- Fix 2, the agent: `Serve` holds a request's ID from before it reads the next line until the last answer is written. The order matters: an agent that lets go first can say "unknown" ahead of an answer that is still on its way.
- What does not count as silence:
  - A paused VM. The drivers that pause (qemu, vz, firecracker, hyperv) set `Client.Paused`. It is asked only after a ping went unanswered, since on Hyper-V it starts PowerShell.
  - Time in which the client's caller does not take the output, because the client reads nothing then.
  - A host that slept. The watch counts pings, not time.
- Why 5 minutes and not the 1 minute of 0054: giving up on a request that runs loses a build, and giving up before one is sent loses nothing. Through the broker a client sees whole lines only, and a 192 KiB get chunk took 4 minutes at the 1.1 KB/s of a Windows guest's COM1 on libvirt.
- Images: an agent built before this answers the ping and says nothing about the request, so with an older image a restart in the middle of a command still leaves the client waiting. Silence is still bounded. Rebuild the image to get the rest.
- Rejected:
  - A newline in front of each answer in the agent. It mends the line as well, but only for new images.
  - Draining the console before the first ping. How long a stale piece takes to arrive is unknown, and every `exec` would pay for the wait.
  - A deadline on the answer, for the reason in 0054.
- Not covered: a port forward's tunnel sends no such ping, so a TCP connection into a guest that restarts stays open until one side closes it.
- Formal checks: a TLA+ spec of one request, 2 agent restarts, 2 pauses and a limit of 3 pings holds for three rules: the wait never ends as "unknown" while the answer can still come, silence never ends a request that a running agent holds, and a request whose answer cannot come ends. The spec is not in the repository. Its failing orders are tests: see below.
- Checked on session libvirt under KVM with the amd64 Linux disk image, one guest power cycled 12 times per row:

  | Client | Image | First `exec` after `up --wait` |
  | --- | --- | --- |
  | before 0054 | before this | 8 right, 4 exited 0 without output |
  | 0054 | before this | 10 in 0.8 to 0.9 s, 2 in 4.5 s |
  | this | before this | 12 in 0.8 to 1.1 s |
  | this | this | 12 in 0.8 to 1.0 s |

  The new client skipped a stale piece of 2 to 14 bytes in 14 of those 24 first `exec`s, so the console still keeps such pieces and they no longer matter. After a plain `up` on 10 new guests the first `exec` took 0.9 s, and the later ones took 1.0 s. `verify-remote.sh` passed 3 of 3 runs with the disk image.
- Checked on the same host for fix 2: an `exec` whose agent restarted, and one whose guest rebooted, failed after 16 s, and both waited without end before. An `exec` whose agent was stopped with SIGSTOP failed after 316 s. A command that printed nothing for 75 s finished. On qemu a command outlived a 6 minute pause.
- Tests: `internal/agent/channel_test.go` covers every piece of six kinds of answer in front of six kinds of answer, and runs the waits with the real limits on a `synctest` clock. `internal/agentmux/stale_test.go` covers the broker, and `internal/backend/paused_check_test.go` the four `Client.Paused`.
