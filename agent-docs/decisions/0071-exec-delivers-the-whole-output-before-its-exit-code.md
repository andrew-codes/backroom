# 0071 - exec delivers the whole output before its exit code

Status: accepted (follow-up of an `exec` on a Windows guest that exited 0 with the end of its output missing). Replaces the limits on output after the exit in 0013, 0016 and 0024. Refines 0070.

- Symptom: `exec` passes on the command's exit code with the end of its output missing. Measured with `main`'s guest agent:
  - A Windows 11 guest on `qemu` under KVM, a command that prints 400 lines through COM1: 4 of 10 runs with a host that reads at once lost the last 50 to 94 lines, and 2 of 3 runs with a host that paused 8 s lost 32 and 151. All exited 0. With `exec -t`, 6 of 6 runs lost 60 to 151 lines and exited with the command's 4.
  - An amd64 Linux guest on `qemu` under KVM, `seq` of 20,000 to 100,000 lines over ttyS0: 6 of 12 runs lost lines, with a host that paused 8 s, one that read 20 KB/s and one that read at once. All exited 0.
  - A Linux guest on Hyper-V on a GitHub-hosted `windows-2025` runner: `seq 1 5000; exit 4` (23,893 bytes) printed 8,192 bytes and exited 4 with no error. 1,000 lines (3,893 bytes) came back whole, because that runner's COM1 carried the output at about 2.7 KB/s.
- Cause: the agent gave the command `exec.Cmd`'s own pipes and set `cmd.WaitDelay = killGrace` (3 s), the kill grace of 0013. Once the command exits, `exec.Cmd` gives its copy `WaitDelay` to finish and then closes the pipes. The copy sends each chunk as a frame and waits until the frame is on the wire, so the time a slow console or a slow host took counted against those 3 s. What was still in the pipe was dropped, `Wait` returned `exec.ErrWaitDelay`, and `exitStatus` took that error as success. A terminal did the same with `ptyDrain` (2 s), on Linux and on ConPTY.
  - COM1 carries about 1 KB/s from a Windows guest and, on a nested Hyper-V host, 0.25 KB/s from a Linux guest (0046, 0049). There, output of more than about 750 bytes that the command wrote just before it exited outlasted the limit. The runner above carried about 8 KB in the 3 s.
- Where earlier records were wrong:
  - 0013 gave a lingering command 3 s before the kill, and `WaitDelay` gave the output copy the same 3 s after every exit. 0016 drains a terminal for up to 2 seconds, and 0024 waits up to 2 seconds for ConPTY's output to end. Each limit was meant to end an exec whose background process holds the output open. Each also counted the time spent sending, so on a slow line it cut the command's own output.
  - The first look at this blamed a slow Windows console. A Linux guest on `qemu` with a host that reads at once lost output too, and so did terminals.
  - 0070 says the exec right after a bad copy lost most of its output and still exited 0. The line losses of 0070 explain that, but so does this cut, and the cut is the likely cause: at 0.25 KB/s it takes everything past the first 750 bytes or so. Line losses on exec output were not seen live with this change either.
- Fix, in the agent:
  1. Own the pipes. `runPiped` gives the command `os.Pipe` pipes of the agent's own, so `exec.Cmd` runs no copy, and `WaitDelay` only times the kill after a cancel on Linux and macOS. `exitStatus` no longer takes `ErrWaitDelay` as success. The Windows agent sets no `WaitDelay`.
  2. Count only the waiting. `copyOutput` copies each output at the pace the host takes it, before and after the exit. After the exit it goes on until the output ends, and stops early in two cases. The output kept it waiting `outputGrace` (3 s) in all: a background process holds the output open without writing. Or more than `outputAfterExit` (1 MiB) came after the exit: no pipe or terminal holds that much, so a background process keeps writing. The time spent sending never counts.
  3. Say so. Stopping while data still came is a cut: the 1 MiB case, or a Read that returns data as the output is released. The final frame's `Error` is then `outputCut`, and the exec fails with `the output is incomplete`. An exec never exits 0 with output the agent dropped.
  4. Terminals too. `runOnTerminal` in `pty_unix.go` and `runOnConsole` (ConPTY) use `copyOutput` in place of their 2 s drain.
- Fix, on the host, for output that the line loses. COM1 loses runs of the bytes a Linux guest on Hyper-V sends (0070), and nothing checked exec output.
  1. Each output frame carries `Response.Sum`, the CRC-32C of its data. The final frame carries `Response.Sent`, the bytes each stream sent, and a `Sum` over its exit code, error and `Sent` (`doneSum`).
  2. `outputCheck` in `Client.execStream` drops a frame whose data does not match its sum. At the final frame it fails the exec with `ErrOutputLost` when a frame arrived damaged, when a stream got fewer bytes than `Sent` says, or when the final frame does not match its own sum. A lost newline merges a frame into the next line, which then reads as that next frame alone. The totals catch it, because a serial line keeps the order of what it carries.
  3. Nothing is asked again, as a get does: the agent does not keep a command's output. The error says how many bytes did not arrive, and the exit code that came with it.
- Old and new together:
  - A new `backroom` with an image built before this change: the agent sends no sums and no totals, so its frames pass unchecked, and its 3 s limit still cuts the output. On the Windows guest, 6 of 7 runs lost lines and exited 0. Rebuild the image to get the fix.
  - An older `backroom` with a new image: the agent sends the whole output, and the client ignores `sum` and `sent` on exec frames, so it cannot tell output the line lost. A cut still fails the exec, because that client passes on `Error`. Not run live.
- Rejected:
  - A longer `WaitDelay`: any limit that counts the time spent sending cuts a console that is slow enough, and a host that stops reading has no bound.
  - No limit after the exit: an exec whose background process holds the output open would wait as long as that process lives, such as `sleep 300 &`.
  - Counting the bytes in the pipe at the exit (`FIONREAD`, `PeekNamedPipe`) and stopping right after them. It would end the exec of a background process that keeps writing sooner on a slow console. But a terminal has buffers outside the pipe, such as ConPTY's screen, with no such count. One limit for every output is simpler.
  - Asking again for a damaged frame: the agent would have to keep every output it sent, with no bound.
  - Pacing the Linux agent's writes: as in 0070, there is no measure of what pace would stop the loss.
  - An offset in each frame: the totals in the final frame catch every lost frame with one field.
- Checked live, with this change's `backroom` and its agent copied into a running guest:
  - The amd64 Linux guest on `qemu`: the same 12 runs came back whole. A command that printed 20,000 lines and exited 7 to a host that paused 8 s exited 7 with every line. `sleep 30 & echo started` exited 0 in 3.1 s. `yes & echo started` failed with `the output is incomplete` after 1,114,120 bytes in 76 s, and `--output json` printed the error document.
  - The Windows 11 guest on `qemu`: 10 of 10 runs with a host that reads at once and 3 of 3 with a host that paused 8 s came back whole. `exec -t` came back whole in 9 of 9 runs, with the command's 4. A command that exited 5 to a host that paused 8 s exited 5 with all 400 lines. A background `Start-Sleep 30` let `exec` end in 3.6 s.
  - A Linux guest on Hyper-V: the `hyperv` workflow's end-to-end test now runs `seq 1 5000; exit 4` and checks every line and the code. On `main` it is the failure in the symptom above.
- Not covered:
  - The line losses of 0070 were not seen on exec output, so `ErrOutputLost` has not fired live. The checks cover one lost run or one changed byte per exec.
  - A background process that keeps writing ends the exec only after 1 MiB more. On a nested Hyper-V host, COM1 takes about 15 minutes for that from a Windows guest and over an hour from a Linux guest. Not run on a Windows guest.
  - The buffered `exec` op, which `provision` and hosts before 0013 use, has no `WaitDelay` and never cut the output. It still waits as long as a background process holds the output open.
  - A macOS guest's terminal runs the same `pty_unix.go`, not run live.
- Tests (`internal/agent`):
  - `TestCopyOutputDeliversTheWholeOutputAtAnyPace` runs every case of 5 output sizes, 3 pipe sizes, 3 host paces and 5 background processes, in `synctest`. Every byte written before the exit must arrive in order. The copy must end at the right fake time and be a cut only when a process writes more than 1 MiB after the exit.
  - `TestCopyOutputCountsOutputThatCameAsItStoppedAsACut` covers data that a Read returns as the output is released.
  - `TestExecStreamDeliversTheWholeOutputToAHostThatPauses`, its `-t` twin on Linux and `TestExecStreamFailsWhenTheAgentCutsTheOutput` run real commands through `Serve` and `Client` over `net.Pipe`, which holds nothing, so a host that pauses holds the agent back. On `main` the first two got 2 of 402 lines, and the third exited 0 with no error.
  - `TestEveryRunLostOrByteChangedInAnExecAnswerIsCaught` loses every run of 1 to 16 bytes, or changes one bit of one byte, at every offset of a stdout frame, a stderr frame and the final frame. Each exec must come back whole with its code, or fail with `ErrOutputLost` or `ErrAnswerLost`. `TestOutputCheckPassesTheOutputOfAnAgentThatSendsNoSums` covers an older agent's frames.
  - `TestRunOnConsoleEndsWhenAHeldConsoleStaysQuiet` and `TestRunOnConsoleDeliversTheWholeScreenToASlowHost` cover ConPTY's session loop with fakes.
