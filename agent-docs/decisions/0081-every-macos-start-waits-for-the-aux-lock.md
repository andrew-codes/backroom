# 0081 - Every start of a macOS guest waits for the lock on its auxiliary storage

Status: accepted. Refines 0009 and the `vz` part of 0038.

- Ask: `resume` right after `pause --save` starts the VM every time.
- Cause: a macOS guest runs in Apple's virtual machine service, not in `backroom-vzhost`. When the host process ends with its guest paused, as a save does, or is killed, the service keeps an exclusive lock on `aux.img` for 30 to 105 ms. A start in that moment fails with `Failed to lock auxiliary storage` (VZErrorDomain 2, EAGAIN). `disk.img` is free within 2 ms.
- The release takes longer the more memory the guest uses. On a Mac mini with macOS 27.3.1, 0 of 12 resumes failed with an idle 4 GiB guest and 13 of 20 with two 12 GiB guests that each kept 6 GiB in use.
- Fix: `run` in `internal/vzhost` waits for the lock before it calls the framework, for every command that starts a guest. Before, only a base image's first start waited.
- Limits: 1 minute for a base image's first start, and half of `vzctl.HostStartTimeout` (15 s) for a VM. The second one ends before the driver stops waiting for the host process, so the driver shows this error and not a timeout.
- A start that gives up, or that a signal ends, has started nothing: the saved state and the image's first start are kept.
- A Linux guest has no `aux.img` and does not wait.
- `TestVZIntegrationResumeRightAfterSave` takes the same lock itself for a second, because racing the real release misses the fault on a guest that uses little memory.

## Not chosen

- Waiting at the end of `pause --save`: it does not cover a host process that was killed.
- Starting again when the framework reports the lock: the error has only a text to match, and a failed start of a base image needs care of its own (0009).
