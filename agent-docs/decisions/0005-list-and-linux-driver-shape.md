# 0005 - Linux QEMU driver shape, `List` and the guest channel

Status: accepted (captain intent for issues 13 to 15). Refines 0003.

- The Linux driver shells out to `qemu-system-x86_64` and `qemu-img`, and talks to the running guest over QMP. This is the "QEMU over QMP" of 0003; there is no libvirt and no daemon.
- Each VM is one detached QEMU process (`-daemonize`), headless (`-display none`) with a virtual VGA card so `screendump` works. It never opens a host window.
- Accelerator: KVM when `/dev/kvm` opens read-write and the host is amd64, otherwise TCG.
- Backend interface gains `List(ctx) ([]Status, error)`. `ls` previously abused `Status(ctx, "")`. Every driver, including stubs, implements it. New error values `ErrNotFound` and `ErrExists`.
- Guest control channel (issue 15): a small agent speaking JSON lines over the guest's first serial port, exposed by QEMU as a unix socket. Chosen over virtio-serial, vsock and SSH because the 8250 UART is built into every kernel (no modules, no guest network, no keys), needs no privileges on the host and works under TCG. Cost: one request per connection and no streaming of output; exec returns when the command ends. Revisit with vsock when streaming or file copy needs throughput.
- Screenshot uses QMP `screendump` (PPM, converted to PNG on the host), so it needs no guest cooperation.
- `Stop` is a QMP `quit`: VMs are ephemeral and the agent has no shutdown op yet.
- Not done here: mounts, provisioning, port forward verification, snapshots, clones, input, arm64 guests.
