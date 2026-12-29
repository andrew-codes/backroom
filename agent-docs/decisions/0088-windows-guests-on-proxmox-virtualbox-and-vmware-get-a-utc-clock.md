# 0088 - Windows guests on proxmox, virtualbox and vmware get a UTC clock

Status: accepted. Extends 0073 to the three drivers it left unchanged.

- Cause: the one in 0073. Windows reads the hardware clock as the local time of its image's zone, UTC, and each of these drivers left the clock on the host's local time.
- Fix, for Windows guests only: `Proxmox.createParams` sends `localtime=0` (Proxmox turns it on for a Windows `ostype`), `vbox` passes `modifyvm --rtc-use-utc on`, and `vmware.BuildVMX` writes `rtc.diffFromUTC = "0"`. These are the settings each product documents.
- All three keep the setting from `up`: a guest an earlier version made, and a clone of it, keeps the local clock until `down` and `up`.
- Measured: `proxmox` only, on Proxmox VE 9.3.1, see `agent-docs/clock-hosts.md`: 18,000 s behind (New York) and 32,400 s ahead (Tokyo) before, within 2.3 s after. `virtualbox` and `vmware` are **not measured live**: no host that could boot the guest was available (`agent-docs/clock-hosts.md`), so only the emitted settings are tested.
- Not changed: `qemu` and `libvirt` (0073), `hyperv` (its time synchronization sets the clock), and Linux guests.
