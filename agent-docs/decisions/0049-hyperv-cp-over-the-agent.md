# 0049 - Hyper-V cp over the guest agent

Status: accepted (captain intent, BACK-4 plan, part hyperv-cp). Closes the "copy" gap that 0007 listed under Not done. The rest of 0007 stands.

- `hyperv` implements `Copy` as the `remote` driver does: `requireRunning`, then the agent's `Put` (host to guest) or `Get` (guest to host). A created, paused or saved VM fails like `exec` does. Linux and Windows guests both work. `vz` still has no `cp`.
- `hypervBackend.agentClient` sets `agent.Client.Chunk = agent.COMChunk` for every guest. A Windows guest needs it: COM1 loses host to guest lines over about 4 KB (0046, 0047). A Linux guest needs it too, which the plan did not name: on windows-dev (Hyper-V nested in a VM) an unchunked 200 KB `cp` sent one 256 KB line and the guest gave no answer in 1800 s, while the measured 370 B/s needs about 12 minutes. With 2 KB chunks the same copy arrived byte for byte. The cause is not known: the line was lost or stalled.
- Chunk also turns on the agent client's line check, so on every Hyper-V guest an `exec` or `provision` request over about 3.8 KB is refused before it is sent, as on `qemu`. Copy mounts and exec stdin on Hyper-V use the same chunks.
- The remote drivers (Proxmox, libvirt) still send unchunked put lines to Windows COM1 guests; BACK-11 owns that.
- The client does not chunk guest to host; the Windows agent chunks its own COM1 writes (0046). In the measurement below guest to host was the slower way on a Windows guest and host to guest on a Linux guest.
- Speed, measured on windows-dev (nested Hyper-V) with `scripts/verify-hyperv.ps1`: Windows guest, 200 KB: 203 s to the guest, 269 s back (about 1 KB/s up, 0.75 KB/s back). Linux guest, 200 KB: 810 s and 703 s (about 0.25 KB/s). 1 KB takes 3.5 to 12 s. The cost is the emulated UART, not chunking. It is fit for configs, scripts and small binaries, not for large trees.
- `scripts/verify-hyperv.ps1` copies a 1 KB and a 200 KB random file to the guest and back (into `C:\Windows\Temp\` on Windows, `/tmp/` on Linux) and compares SHA-256 of the original and the returned file.
