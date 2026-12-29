# 0089 - Linux guests on virtualbox and vmware get a UTC clock

Status: accepted. Extends 0088, which left Linux guests alone, to every guest of these two drivers.

- Cause: Linux reads the hardware clock as UTC, and neither driver asked for a UTC clock for a Linux guest. What the guest got was the product's default:
  - VMware: the host's local time. "When you create a new virtual machine [...] and power it on, the offset is initialized, by default, to the difference of the host operating system's local time zone from UTC" ([Timekeeping in VMware Virtual Machines](https://www.vmware.com/docs/vmware_timekeeping), Virtual CMOS RTC). The paper names no exception for a Linux `guestOS`.
  - VirtualBox 7.0: the host's local time. `createvm --ostype` applies the guest type's recommended clock only with `--default`, which the driver does not pass.
  - VirtualBox 7.1 and newer: UTC for a Linux guest type, the host's local time for Windows. `Machine::init` applies the recommended clock (`Platform::i_applyDefaults`), and every Linux type in `Global.cpp` has `VBOXOSHINT_RTCUTC`. A Linux guest there was already right.
- Fix: `vbox` passes `modifyvm --rtc-use-utc on` and `vmware.BuildVMX` writes `rtc.diffFromUTC = "0"` for every guest, so the clock depends on neither the product's version nor its default. VirtualBox 7.0 to 7.2 accept the option, on x86 and Arm VMs.
- Both keep the setting from `up`: a guest an earlier version made, and a clone of it, keeps its clock until `down` and `up`.
- `virtualbox` measured on a Linux amd64 host with KVM, with the `linux-amd64-disk` image and its network off. Seconds the guest was behind the host right after `up` (negative: ahead), the last of five readings, the host's zone set by `TZ` for VirtualBox's processes:

  | VirtualBox | Host zone | Before | After |
  | --- | --- | --- | --- |
  | 7.0.22 | UTC-5 | 18,002.0 to 18,002.2 | 0.9 to 1.0 |
  | 7.0.22 | UTC+9 | -32,398.6 to -32,398.5 | 0.8 to 1.0 |
  | 7.2.24 | UTC-5 | 1.3 to 1.4 | 1.5 |
  | 7.2.24 | UTC+9 | 0.9 to 1.0 | 0.8 |

  `showvminfo` said `rtcuseutc="off"` in the two boots that were off, and `on` in the other six. The guest's kernel took its time from `rtc_cmos` in all eight. About a second is left in both zones, with and without this change. The kernel takes a whole second from that clock at boot; where the rest comes from was not looked into.
- Those VirtualBoxes were `virtualboxKvm` from nixpkgs, which runs on KVM with no kernel module. The device code is VirtualBox's own. How to run it: `agent-docs/clock-hosts.md`. VirtualBox on macOS, on Windows and with an arm64 guest is not measured.
- `vmware` is **not measured live**: the emitted `.vmx` is tested and the rest is the paper, which was written for Workstation 6.5. VMware was not installed or run for this. Fusion on Apple silicon is newer than the paper.
- A Linux image that keeps its hardware clock on local time (`LOCAL` in `/etc/adjtime`) is off by its own zone's offset. backroom's images do not.
- Tests: `TestDefine`, `TestDefineVariants` (vbox) and `TestBuildVMX` (vmware) check the setting for Linux and Windows guests.
