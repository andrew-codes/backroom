# 0064 - The Linux agent reads its virtio-serial port without the runtime polling it

Status: accepted (follow-up of the measurement that `cp` over a virtio-serial port stalls on some copies). Refines 0012, which chose that port for arm64 Linux guests on qemu.

- Symptom: a `cp` in either direction stops part way. The host's trace shows the ping answered and the `get` or `put` request written, then nothing. The missing answer arrives as soon as the host sends the next line. Before 0060 nothing sent one, so the copy never finished. Since 0060 the client pings after 15 seconds of silence, so the copy pauses 15 seconds each time this happens and then goes on.
- Cause: a missed wake-up inside the guest. No byte is lost, and QEMU is not at fault. `os.OpenFile` puts the port in the Go runtime's epoll set. `File.Fd`, which the agent calls for the termios check, then makes the descriptor blocking again but leaves it in that set. So two parties wait on one port: the agent's blocking `read(2)` and the runtime's epoll thread.
  - Linux's `virtio_console` takes a buffer off its queue in `port_has_data`, and `port_fops_poll` calls it. Whoever asks first moves the request into `port->inbuf`.
  - The answer to the ping raises `out_intr`, which wakes the epoll thread. When the next request lands before that thread polls, the poll takes it.
  - The interrupt for that request then finds no used buffer, so `vring_interrupt` does not call `in_intr`. Nothing wakes the read, which sleeps with the request in `port->inbuf`. The runtime is told the port is readable, but no goroutine waits for that.
  - The code is the same in Linux 6.8, 6.12 and the kernel's main branch in December 2026.
- Fix: `openBlocking` (`internal/agent/tty_linux.go`) opens the device with `syscall.Open` and `os.NewFile`, which does not put a blocking descriptor in the epoll set. The read is then the only one that asks the driver for data. Never open the port with `os.OpenFile`, and never poll or `select` on it from a second place.
- Seen on a stalled guest (amd64 under KVM, kernel 6.8, QEMU 11.1.2): the driver counted 124 bytes more than the agent had read, exactly the waiting `get` request. The read was in `port_fops_read` and both queues were empty. Kernel probes on two stalls gave the same last steps: `out_intr`, the runtime's `port_fops_poll` returning `EPOLLIN`, then an interrupt without a call to `in_intr`.
- Measured with 20 MB copies through the CLI, in and out in turn, each compared byte for byte. The arm64 guest is the minimal image under software emulation. The amd64 guest is a test setup under KVM whose agent was moved from the UART to a virtio-serial port:

  | Client | Agent | Guest | Copies | Result |
  | --- | --- | --- | --- | --- |
  | before 0060 | before this | amd64 | 6 | 3 stopped, killed after 15 s |
  | before 0060 | before this | arm64 | 14 | 3 stopped, killed after 120 s |
  | 0060 | before this | amd64 | 20 | all finished, 13 took over 10 s, the longest 64 s |
  | 0060 | before this | arm64 | 30 | all finished, 8 took over 10 s, the longest 33 s |
  | 0060 | this | amd64 | 200 | all finished in 1.5 to 2.5 s |
  | 0060 | this | arm64 | 400 | all finished in 1.3 to 9.9 s, none waited over 0.9 s for an answer |

- Rejected:
  - Leave the port non-blocking and wait through epoll. It has one waiter too, and a spec of the driver finds no lost request in it. But it changes how every read and write waits, for no gain here.
  - Send the request again, or time out, on the host. That hides the missed wake-up and costs seconds per stall, as the ping of 0060 does.
- Images: the fix is in the agent baked into the image. Rebuild an arm64 Linux image to get it. Hosts need no change.
- Not covered: the Windows agent on the arm64 virtio-serial port. It uses another driver and overlapped I/O (decision 0043), so this cause does not apply, and it was not run here.
- Tests: `TestOpenChannelIsNotPolled` (`internal/agent/tty_linux_test.go`) fails when the port is in an epoll set of the process. The stall itself needs a real virtio-serial port and many copies.
