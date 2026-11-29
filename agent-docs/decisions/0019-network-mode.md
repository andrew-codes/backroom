# 0019 - Network mode

Status: accepted (captain intent for issue 10).

- Field: `network.mode` is `nat` or `none`. Empty means `nat`, so existing definitions behave as before. `config.Network.EffectiveMode()` applies the default; the raw value is what drivers persist.
- Validation: any other value fails, and `none` together with `ports` fails (a forward needs a network). Per-host allow-lists are out of scope and not in the schema.
- Why `none` is safe: no driver's guest agent uses the network. qemu uses a UART or virtio-serial port, vz uses vsock, Hyper-V uses COM1 on a named pipe. Removing the NIC leaves `exec`, `cp` and `screenshot` working.
- qemu: `qemu.Machine.NoNetwork` drops `-netdev` and `-device virtio-net-pci` from all three argument builders (`netArgs`). `vmRecord.Network` keeps the mode so every `Start` rebuilds the same command line.
- vz: `vzstore.Spec.Network` carries the mode to `backroom-vzhost`, whose `configureNetwork` attaches a NAT virtio device or none. Both macOS and Linux guests use it.
- Hyper-V: `hyperv.VMSpec.NoNetwork` adds `Get-VMNetworkAdapter | Remove-VMNetworkAdapter` to the create script. `nat` keeps the existing switch choice (`BACKROOM_HYPERV_SWITCH`, else `Default Switch`); a custom switch is not forced to be NAT.
- Not done: allow-lists, bridged networking, changing the mode of an existing VM (it is fixed at `up`).
