# 0084 - PID 1 waits for orphans and runs the agent as its child

Status: accepted.

- Ask: in a guest of the minimal image, a background process whose parent has exited leaves the process table once it ends.
- Cause: the agent was PID 1 of the image. The kernel gives PID 1 every process whose parent has exited, and such a process stays in state Z until PID 1 waits for it. The agent waited only for the commands it had started. Each background process kept its number until the VM stopped, and so did the `udhcpc` that `/init` starts.
- The `linux-arm64` and `firecracker` images start the agent the same way and had the same fault. The disk images run systemd, which waits for orphans.
- Fix: as PID 1 the agent binary only runs `RunInit` (`internal/agent/init_linux.go`). It starts itself again with `-under-init`, and that child serves the host. PID 1 waits for any child.
- A command's parent is the agent and an orphan's parent is PID 1. So a wait in PID 1 cannot take a command's exit status, whatever the order in which they end.
- When the agent ends, PID 1 starts it again after a second, as the systemd unit of the disk images does. Before, a signal could not kill the agent, because the kernel shields PID 1. Now `kill -9` of the agent or `kill -9 -1` in the guest can. The request in flight then fails. On vsock a request in that second fails too, because nothing listens. Later ones are answered.
- The second process adds about 4 MB of resident memory.
- The agent does this work, so an image built before it keeps the fault. Rebuild the image to get the fix. The host needs no change.

## Not chosen

- A wait for any child inside the agent: it takes the exit status of commands. In a trial, execs failed with `waitid: no child processes`.
- The same wait, but only for children that the agent did not start: the agent must then record each child before it can end, in every place that starts one. `os/exec` and the pty library start processes too, and the Go runtime starts one of its own to test for pidfd support.
- A small init such as `tini` in the images: one more binary to fetch and pin for each architecture, and images that others build would keep the fault.

## Tests

- `TestInitClearsOrphansAndExecsKeepTheirExitCodes` (`internal/agent/init_linux_test.go`) runs `RunInit` as a subreaper, to which the kernel gives orphans as it does to PID 1. It covers 3 kinds of exec, 3 orders in which orphan, parent and command end, and 3 ways a command ends. It does so with the first agent, after that agent was killed, and after the next one exited by itself.
- `checkGuestFeatures` (`internal/cli/e2e_features_test.go`) looks for processes in state Z in a real guest.
