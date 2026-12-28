# 0085 - An exec never runs in the agent's process group

Status: accepted. Refines 0013 and 0083.

- Ask: a provision step whose script runs `kill 0` ends only the processes of that step. The guest and its agent keep running.
- Cause: `kill 0` signals the process group of the caller. A streaming exec gave its command a group of its own, so that a cancel can stop it (0013). A terminal does so too (0016). A buffered exec, which `provision` and the ready probe use, left its command in the agent's group. Where the agent is started by PID 1 (0084), PID 1 is in that group as well, and the kernel stops when PID 1 ends.
- Fix: `runPiped`, which runs the command of a buffered and of a streaming exec, starts it in a group of its own (`ownGroup`).
- The shell that runs `kill 0` is in the group too. It usually ends by the signal, the exit code is 255, and a provision step then fails as before. The bash 3.2 of macOS survives a TERM or HUP from its own exit trap and keeps the script's exit code. dash, busybox and bash 5 do not. In all of them `trap 'trap "" TERM; kill 0' EXIT` ends the rest of the group and keeps the exit code, and the docs give that line.
- What else uses the buffered op and now runs in its own group: the commands of a copy mount, the guest clock and the shutdown of a macOS guest.
- `kill -9 -1` and a signal to the agent's process ID still reach the agent. PID 1 starts it again (0084).
- The agent does this work, so an image built before it keeps the fault. Rebuild the image to get the fix. The host needs no change.
- Windows guests have no signals to a group. The `wsl2` and `container` drivers run provision steps without the agent. This does not change them.

## Not chosen

- A group of its own for PID 1 or the agent: a command would still share the agent's group and could end it, with the request in flight.
- A session of its own (`setsid`) for each command: it works too, but a cancel needs only the group, and a streaming exec has used one since 0013.

## Tests

- `TestASignalToItsOwnGroupReachesOnlyTheCommand` (`internal/agent/group_unix_test.go`) runs real commands on an agent in a process of its own: 3 kinds of exec, 3 signals and 3 ways to send one, each beside a running exec of every kind.
- `featureYAML` (`internal/cli/e2e_features_test.go`) has a provision step that ends with `kill 0`, for a real guest with a real PID 1.
