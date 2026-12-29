# Clock test hosts

`scripts/clock-hosts/run.sh` measures a Windows guest's clock on VirtualBox, Proxmox VE or VMware Workstation when you have no such host. It builds a throwaway VM with the product inside, boots the Windows image there with `network.mode: none` under the backroom binary you pass, prints guest minus host right after `up` in a zone west and a zone east of UTC, and deletes the VM.

```sh
make build   # or cross-compile with GOOS=linux GOARCH=amd64
scripts/clock-hosts/run.sh virtualbox bin/backroom
scripts/clock-hosts/run.sh proxmox bin/backroom
VMWARE_BUNDLE=~/Downloads/VMware-Workstation-Full.bundle scripts/clock-hosts/run.sh vmware bin/backroom
```

## Needs

- Linux amd64 with Docker, `/dev/kvm` and nested virtualization.
- A Windows amd64 image with a `windows.qcow2` disk in the local image store, `win11-amd64:1` unless `IMAGE` says otherwise. See `docs/images/windows-amd64.md`.
- Room for a 6 GiB, 8 CPU container, and 90 GiB of disk on top of the 150 GiB the script leaves free. Run one host at a time.
- For VMware, the Workstation Pro installer for Linux. It needs a Broadcom sign-in to download, and the script accepts its licence.

`KEEP=1` leaves the VM running after the script ends, for a look inside.

## What the script works around

- The guest is asked for the time with `cmd`, and its local time is read as UTC because the image's zone is UTC. Three VMs deep, PowerShell takes minutes to start and a guest has frozen before it answered.

## Where it runs

On a computer that is itself a VM, so with the guest three deep:

- Proxmox VE 9.3 boots the guest and gives readings. With backroom at `005c9e9` the guest was 18,000 s behind on a New York host and 32,400 s ahead on a Tokyo one, each read to within a few seconds. With the UTC clock of decision 0088, the last of five readings was between -2.0 and 1.9 s (New York) and between -1.4 and 2.2 s (Tokyo).
- VirtualBox 7.2 does not: the guest was still in early UEFI firmware after 30 minutes, and a blank VM with no disk was as slow there.
- VMware Workstation Pro 26H2 sets up, but no reading has been taken. The script no longer turns `serial0.tryNoRxLoss` off, so the next run also shows whether `up` reaches the guest (decision 0087).

VirtualBox can also run without a host VM, straight on a Linux host with KVM. `scripts` has nothing for this; decision 0089 was measured this way:

- nixpkgs has a VirtualBox that uses KVM, `virtualboxKvm`, prebuilt in `cache.nixos.org`: 7.2.24 in nixos-unstable and 7.0.22 in nixos-24.05 at the end of 2026. Fetch it with `nix-store --realise`.
- Point `BACKROOM_VBOXMANAGE` at its `bin/VBoxManage`, and `VBOX_USER_HOME` at a scratch folder.
- `TZ` on `backroom up` sets the host's zone, as a POSIX zone such as `EST5`. `VBoxSVC` keeps the zone it started with, so wait until the one of the last run is gone.
- An amd64 Linux guest was up in 20 to 24 s. A Windows guest has not been tried this way for the clock.

## Rules

- Install nothing on the computer that runs it: the product goes in the VM, QEMU in the container.
- The guest is two VMs deep inside the computer that runs the script (three if that computer is a VM itself), so boot times are not the product's.
- Each reading is a range: the guest's answer was taken at some moment between the start and the end of the `exec`.
- The host VM's time zone is the only one that changes.
