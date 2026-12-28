# 0083 - A buffered exec ends like a streaming one

Status: accepted. Refines 0071 and the `provision` part of 0012.

- Ask: a buffered `exec`, which `provision` uses, ends once its command has exited and its output is quiet, as a streaming exec does.
- Cause: `runExec` gave the command two buffers, so `exec.Cmd` made the pipes and copied them without a limit. `Wait` returned only when every process that held the output had ended. A provision step that started a server in the background without a redirect never ended, and `up` waited with it or failed at the step's `timeout`.
- Fix: `runExec` runs the command through `runPiped`, with the two buffers as the targets. The rules after the exit are those of 0071:
  - The answer has every byte written before the exit, and the command's exit code.
  - It is sent when the output ends, or after `outputGrace` (3 s) of waiting in all.
  - More than `outputAfterExit` (1 MiB) after the exit is a cut. The answer's `Error` is then `outputCut`, and `Client.Exec` fails with it. A provision step that is cut fails `up`.
- What else uses the buffered op and now ends the same way: the ready probe, copy mounts, the guest clock, the shutdown of a macOS guest, and a host from before 0013.
- Once the agent has answered, nobody reads the output any more. On Linux the next write of a process that still holds it kills that process (SIGPIPE). A streaming exec has done this since 0013. The docs say to redirect the output of a process that must go on.
- A provision script that starts jobs in the background and counted on `up` to wait for them must now end with `wait`. The old agent waited for them only because they held the output.
- The agent does this work, so an image built before it still waits. Rebuild the image to get the fix. The host needs no change.
- The `wsl2` and `container` drivers run provision steps without the agent, so this does not change them.

## Not chosen

- Take the step's result and ignore a cut: `up` does not print a step's output when it succeeds. But 0071 settles that an exec never exits 0 with output the agent dropped, and one rule for both ops is simpler.
- Read and drop the output after the answer, so that the process can go on writing: the agent would keep two open files and two goroutines for each such process for as long as it lives, and its output would be lost with no sign of it.
- Switch `provision` to the streaming op: an older host with a new image, and the other callers of the buffered op, would still wait.

## Tests

- `TestExecEndsWhileAProcessItLeftHoldsTheOutput` (`internal/agent/output_test.go`) runs real commands through `Serve` and `Client`: 3 ways to hold the outputs, 2 things the process does, 2 exit codes and 2 output sizes. `TestCopyOutputDeliversTheWholeOutputAtAnyPace` (0071) covers when the copy of one output stops. `TestExecOnWindowsEndsWhileAProcessItLeftHoldsTheOutput` (`exec_windows_test.go`) runs one case with `cmd` and PowerShell.
