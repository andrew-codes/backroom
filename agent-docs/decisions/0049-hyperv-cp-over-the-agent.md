# 0049 - Hyper-V cp over the guest agent

Status: accepted (captain intent, BACK-4 plan, part hyperv-cp). Closes the "copy" gap that 0007 listed under Not done. The rest of 0007 stands.

- `hyperv` implements `Copy` as the `remote` driver does: `requireRunning`, then the agent's `Put` (host to guest) or `Get` (guest to host). A created, paused or saved VM fails like `exec` does. Linux and Windows guests both work. `vz` still has no `cp`.
- A Windows guest's agent reads COM1, and COM1 loses host to guest lines over about 4 KB (0046, 0047). `hypervBackend.agentClient` sets `agent.Client.Chunk = agent.COMChunk` for every guest, Windows and Linux. The brief asked for Windows only, but on windows-dev (Hyper-V nested in a VM) a Linux guest never answered a single 256 KB put line, and the copy worked once it was split into 2 KB chunks. The same client serves `mode: copy` mounts, provision and exec stdin, so those get the fix on Hyper-V too. No manifest lookup is needed, so VMs created before this change get it with no migration.
- Guest to host is not limited: the Windows agent's writes to COM1 are chunked inside the guest (0046). Host to guest is the slow direction.
- Speed, measured on windows-dev (nested Hyper-V) with `scripts/verify-hyperv.ps1`: Windows guest 200 KB: 203 s to the guest, 269 s back (about 1 KB/s); Linux guest 200 KB: 810 s and 703 s (about 0.25 KB/s); 1 KB takes 3.5 to 12 s. The cost is the emulated UART, not chunking. It is fit for configs, scripts and small binaries, not for large trees.
- `scripts/verify-hyperv.ps1` copies a 1 KB and a 200 KB random file to the guest and back and compares SHA-256 of the original and the returned file.
