# 0072 - An amd64 Linux image can put its agent on a virtio-serial port

Status: accepted (follow-up of a `TestE2EGuestLifecycle` run on qemu that hung for 14 minutes in a 640 KB `cp`). Refines 0012 and 0064, which moved arm64 Linux guests to that port and left amd64 on the UART.

- Symptom: the ninth of ten runs in a row stopped in the test's `cp` to the guest. The guest was the minimal amd64 image on KVM with one vCPU and 512 MiB, the agent on `ttyS0`. QEMU held 135% CPU, and QMP showed CPU 0 in ring 0 with the halt flag clear, its RIP alternating between two addresses. The host's load average was 45 to 51. The console showed no soft lockup message.
- Cause: the kernel's 8250 driver. Both addresses, resolved against the image's own kernel (6.8.0-155-generic, the same slide for both), are `io_serial_out+0x32` and `io_serial_in+0x30`. The 8250 interrupt handler loops up to 512 times with interrupts off, and every register access is a port I/O exit to QEMU, so a guest on a starved host spends a long time in it. Interrupts being off is why no soft lockup message came. The same loop is the one a Linux guest on Hyper-V hangs in.
- Fix: an image can say `"agent_channel": "virtio-serial"` in its manifest (`image.AgentVirtioSerial`, amd64 Linux only). The qemu driver then puts the agent on a virtio-serial port named `agent.PortName` instead of `-serial`, as it does for arm64 guests, and adds `backroom.agent=virtio-serial` to the kernel command line. `images/minimal/build.sh` sets the field, and its `/init` starts `/agent -dev` on that port when the command line says so, the way the arm64 image does. Other amd64 Linux images keep the UART.
- Old and new together: an image without the field runs as before. The field is read only by the qemu driver, so a bundle that sets it must not be imported to another driver, which would still look for the UART.
- Rejected:
  - Polling the UART on qemu, as for Hyper-V: under KVM each poll is an exit, which caps a copy at about 1 to 2 KB/s.
  - Choosing virtio-serial for every amd64 Linux guest: an image built before this change has its agent on `ttyS0` and would never answer.
  - The disk image (`images/linux-amd64-disk`): its agent serves on `ttyS0` for Proxmox, libvirt and Hyper-V too, and its kernel command line lives in the disk, so the driver cannot say which channel to use. Its qemu use is unchanged.
- Tests: `TestArgsAMD64LinuxAgentOnVirtioSerial` and `TestManifestAgentChannel`. The hang itself needs a loaded host and is not in CI.
