# 0075 - The Linux agent has the kernel poll its UART on Hyper-V

Status: accepted (follow-up of the soft lockups that 0070's runs logged in a Linux guest on Hyper-V). Refines 0049.

- Symptom: during a long `cp` in or out of a Linux guest on Hyper-V, the guest's CPU 0 is busy for the whole copy and the kernel logs RCU stalls and soft lockups (up to 399 s in 0070's round 4). The agent and everything else on that CPU stop for seconds to minutes at a time. On a Windows 11 host with Hyper-V nested in a VM, a guest from `main`'s image (Debian kernel 6.12, 2 vCPUs):
  - A 40 KB copy out took 164 s. CPU 0 was never idle and took 0 to 5 COM1 interrupts a second. A guest process that sampled once a second missed up to 24 s at a time, and the kernel logged RCU stalls in `serial8250_tx_chars` under `serial8250_interrupt`.
  - A 30 KB copy in took 140 s, with the same busy CPU and gaps of up to 17 s, but no log line.
- Cause: every access to a register of Hyper-V's COM1 leaves the guest for the host's VM worker process. In that guest a read of the scratch register took about 1 ms and a write 2.5 ms, against 0.02 ms for port 0x80. A 2015 thread on the kernel's mailing list measured 2 to 3 ms on Hyper-V with a local pipe, so a host that is not nested is slow too. The 8250 driver's interrupt handler runs up to 512 passes with interrupts off, and each pass sends up to 16 bytes and reads up to 256. With registers this slow, one interrupt holds its CPU for tens of seconds while the copy has bytes to move.
- Where 0070 was wrong: it put the lockups in `serial_port_runtime_resume`. That is the task the interrupt came in on, not the cause. With runtime power management off on the port (`power/control` set to `on`), the RCU stalls stayed and the kernel logged a 56 s soft lockup.
- Fix: the agent sets the UART's IRQ to 0 with `TIOCSSERIAL` before it opens the port to serve, when `/sys/bus/vmbus` exists (`pollHyperVUART`, `internal/agent/uart_linux.go`). The 8250 driver then polls the port from a timer, every 2 ticks at 9600 baud (8 ms at the image's 250 Hz), and handles one pass per poll, so the CPU is free between polls. The kernel lets only the port's sole user change its IRQ, and only with `CAP_SYS_ADMIN`. The agent runs as root and nothing else holds `ttyS0` (no getty, no kernel console). A guest that refuses keeps the interrupt, and the agent says why in one line on its stderr (the journal).
- The switch goes through a descriptor of its own, closed before the agent opens the port to serve. To change the IRQ the kernel shuts the port down and starts it again, and every descriptor open on it then fails reads with EIO until the port is opened afresh. Made on the serving descriptor, the switch made the agent exit on its first read, and systemd started it again a second later, on every boot.
- Measured on the same host and guest, each copy compared byte for byte:

  | UART | Copy | Time | Kernel log | Longest sampler gap | Samples with CPU 0 under 10% idle |
  | --- | --- | --- | --- | --- | --- |
  | interrupt | 40 KB out | 164 s | RCU stalls | 24 s | all |
  | interrupt | 30 KB in | 140 s | nothing | 17 s | all |
  | interrupt, runtime PM off | 40 KB out | 162 s | RCU stalls, 56 s soft lockup | not sampled | not sampled |
  | polled | 40 KB out | 179 s | nothing | 1 s | none |
  | polled | 30 KB in | 146 s | nothing | 2.4 s | none |
  | polled, the agent's own switch | 200 KB in, then out | 864 s, 789 s | nothing | 3 s | 8 of 1,437 |

  A polled copy is about 5 to 10% slower. On the interrupt, 200 KB took 810 s in and 703 s out in 0049, and 761 to 1,073 s out in 0070. In the 200 KB run, the median sample found CPU 0 88% idle.
- One more 200 KB copy in, on an image whose agent still switched on its serving descriptor, failed after 860 s with `No process is on the other end of the pipe` while end-to-end runs made, used and removed other guests on the same host. The guest and its agent kept running. The same copy on the final image, with no other guest, passed. 0070 also saw a copy fail when another guest was being removed.
- Only on Hyper-V. Under KVM (`qemu`, Proxmox, libvirt) a register access costs 50 to 100 microseconds, so the handler lets go of the CPU soon on a host that is not starved. On a loaded host it can still hold the CPU, and 0072 moves the minimal amd64 image's agent to virtio-serial for that. Polled, a copy out would move at most 16 bytes per 8 ms poll, 2 KB/s, where the interrupt moved 17 KB/s on a nested KVM host. A guest is on Hyper-V when it has a VMBus: its disk and network are on that bus, so the driver is loaded before the root file system mounts.
- Rejected:
  - Runtime power management off on the port in the image: the stalls stayed (above).
  - `threadirqs` on the kernel command line: a forced-threaded handler runs with interrupts off on a kernel without `PREEMPT_RT`, so the loop holds the CPU as before.
  - A faster baud rate: the port is a pipe, not a wire. Polled at 115200 baud, the 40 KB copy out took 200 s.
  - A Hyper-V socket (`hv_sock`) for the agent instead of COM1: it avoids the slow UART altogether, but it is a new channel in the driver, the agent and the image.
- Images: the fix is in the agent baked into the image. Rebuild the Linux Hyper-V image to get it. Hosts need no change. An image built before this change keeps the interrupt.
- Tests: `TestE2EHyperVGuestLifecycle` (`internal/cli/e2e_hyperv_windows_test.go`) checks that `/sys/class/tty/ttyS0/irq` reads 0 in a Linux guest and that systemd never restarted the agent (`NRestarts` 0). The tests of `switchToPolling` (`internal/agent/uart_linux_amd64_test.go`) start from the settings a Hyper-V guest's `ttyS0` gave and check that the agent asks for IRQ 0 with every other setting kept, leaves a polled port alone and reports a refusal. The lockup itself needs a long copy, which CI does not run. `scripts/verify-hyperv.ps1 -Guest linux` copies 200 KB each way.
