---
title: UTM guests on a Mac
order: 3
---

# UTM guests on a Mac

The `utm` backend runs Linux guests on a Mac through [UTM](https://getutm.app), using UTM's QEMU backend. backroom does not own the hypervisor code here: it defines, starts, snapshots and deletes the guest through UTM's AppleScript interface and talks to the guest with its own agent. x86-64 guests run emulated on an Apple silicon Mac, arm64 guests run with the Hypervisor framework.

Pick it per guest with `backend: utm`. It is not the default on any host. Use `vz` for macOS guests and for arm64 Linux bundles that boot a kernel directly, and `qemu` for Windows guests.

> Status: the driver was run against a real UTM 5.0.9 on Apple silicon on 2026-12-04 with `scripts/verify-utm.sh`. Growing a qcow2 drive is not yet verified. See [Verify on a Mac](#verify-on-a-mac).

## Requirements

- UTM 5 or newer in `/Applications` or `~/Applications` (`brew install --cask utm`). backroom starts it in the background when it first talks to it.
- `osascript`, which ships with macOS. The first call asks for permission to control UTM (System Settings, Privacy and Security, Automation).
- An [image](../images/index.md) that the driver can boot (see below).

`backroom doctor` and `backroom doctor --config` check UTM and `osascript`, and for a definition also that its image suits the backend and that UTM can apply its settings (see [Not supported](#not-supported)).

## The image

UTM's scripting interface cannot set a kernel, an initramfs or a kernel command line. The `utm` backend therefore needs a bundle whose disk boots by itself under UEFI:

```json
{ "schema": 1, "arch": "arm64", "disk": "disk.qcow2", "disk_format": "qcow2" }
```

- Linux only, `arch` `amd64` or `arm64`, no `kernel` entry, a `qcow2` or `raw` disk.
- The disk's OS must run `backroom-agent` on its first serial port (`/dev/ttyS0` on amd64, `/dev/ttyAMA0` on arm64), for example from a systemd service: `ExecStart=/usr/local/bin/backroom-agent -dev /dev/ttyS0`.
- UTM copies the disk into its own library when the guest is created, so each guest has a full copy, not an overlay. `resources.disk` larger than the image's disk grows the drive (qcow2 only: a larger value you set with a `raw` disk is refused, while the default size, when `resources.disk` is omitted, leaves a raw disk as it is); a smaller value keeps the image's size.

The bundles that boot a kernel directly (for example the minimal image from `make linux-arm64-image`) do not work here; use `vz` or `qemu` for them.

## How it works

- Each guest is a UTM virtual machine named `backroom-<name>`. backroom keeps its own record in `<state dir>/utm/<name>/vm.json`. UTM keeps the disk and the emulator process, in its own library.
- The guest agent rides on the guest's first serial port, which UTM serves as a TCP port on `127.0.0.1` (chosen at `up`, kept in the record, and moved if something else takes it). `exec` (including streaming, stdin and tty), `cp`, copy mounts and `provision` work as on the `qemu` backend. UTM's own `exec` is not used: it needs the QEMU guest agent in the guest and has no streaming, tty or stdin stream.
- `up` returns once the agent answers. `down` stops the guest through the emulator (like pulling the plug) and falls back to killing it. `stop_timeout` is honoured: backroom asks the guest OS to power down first.
- `screenshot` uses UTM's `capture screen`, which renders the emulator's framebuffer to a PNG. It does not need a window, and it does not capture the host screen.
- `input key`, `input type` and `input click` go through UTM's scan code and mouse click automation, so the host's focus and pointer are untouched. Typing is limited to the US layout, as on the other backends.
- `snapshot`, `restore` and `branch` use UTM's snapshots and `duplicate`. The guest must be stopped (pass `--stop` to have backroom power it off first), so a snapshot holds disk state only. A branch gets its own agent port and starts without the source's `ports` forwards.
- `ports` entries forward from `127.0.0.1` on the host. A guest with forwards uses UTM's emulated network, otherwise its shared (NAT) network.
- A VM that UTM lost (deleted in its window, or an interrupted `up`, which leaves `<state dir>/utm/<name>` behind) shows as `unknown` in `status` and `ls`; `backroom down <name>` removes backroom's record, and the next `up` creates the VM again, also clearing the leftover state and the orphaned `backroom-<name>.utm` bundle in UTM's library.
- UTM is a GUI app. backroom never opens a window for a guest, but UTM itself appears in the Dock while it runs.

## Not supported

Each of these is a typed error (`not_supported` in `--output toon` or `--output json`, exit code 1), reported when you run `up` for the first time or when you use the verb, never a silent no-op:

| What | Why |
| --- | --- |
| Windows guests | The Windows agent needs a virtio-serial port that UTM's scripting interface cannot add. Use `backend: qemu`. |
| macOS guests, Apple Virtualization guests | They have no QEMU guest agent and only a pseudo-terminal serial port; use `vz`. |
| Images that boot a kernel (`kernel` in the manifest), or have no disk | UTM's scripting has no kernel, initramfs or command line setting. |
| `network.mode: none` | UTM cannot create a guest without a network device. |
| `mounts` with `mode: share` | UTM's scripting cannot attach a shared directory. `mode: copy` works. |
| `display.width` and `display.height`, `display.scale: 2` | UTM's scripting has no screen size setting. |
| `input move` | UTM can click at a point but not move the pointer without clicking. |
| Disks other than `qcow2` and `raw` | |
| `pause`, `resume`, `pause --save`, `down --keep` | The driver does not drive UTM's suspend. Use `down`. |
| `display` | Ignored without an error; the setting has no effect ([BACK-66](https://github.com/andrew-codes/backroom/issues)). |

## Verify on a Mac

Nothing here has run against a real UTM yet. On a Mac with Apple silicon and a bundle that meets the image requirements above, install UTM, open it once, and run the script from a checkout:

```sh
brew install --cask utm
open -a UTM            # accept the Automation prompt the first time backroom drives it
make build
scripts/verify-utm.sh -b bin/backroom -i <bundle.tar.gz>
```

It runs the steps below (plus drive growth, restore and port forwards), prints PASS or FAIL for each, and after a failure prints the step's raw output and what UTM itself reports for the VM. Open a new issue with the whole output; issue 104 tracks only new guest types. It deletes the VMs it made, and at the start the ones an earlier run left, including a bundle UTM keeps but no longer lists (`~/Library/Containers/com.utmapp.UTM/Data/Documents/backroom-<name>.utm`); `-k` keeps them. The script reads the image's `disk_format`. For a `raw` disk, such as the image of `make linux-arm64-disk-image`, it asks for no `resources.disk` growth and prints `SKIP` for the drive growth step, because UTM grows qcow2 drives only. To exercise growth, repack the bundle with a qcow2 disk and pass that to `-i` (needs `qemu-img`, from `brew install qemu`):

```sh
mkdir repack && tar -xzf bin/linux-arm64-disk-image.tar.gz -C repack
qemu-img convert -f raw -O qcow2 repack/root.img repack/root.qcow2 && rm repack/root.img
sed -i '' 's/"root.img"/"root.qcow2"/; s/"raw"/"qcow2"/' repack/manifest.json
tar -C repack -czf bin/linux-arm64-disk-qcow2.tar.gz manifest.json root.qcow2
scripts/verify-utm.sh -b bin/backroom -i bin/linux-arm64-disk-qcow2.tar.gz
```

Use `-I name:tag` for an image already imported (default `uefi:1`) and `-n` to choose the VM name (the default, `utmv<pid>`, is new for every run, so a VM an earlier run left behind never collides). Every call runs under a time limit (120 s, 300 s for `up`; `STEP_TIMEOUT` changes the first), so a stuck guest ends as a FAIL with a note instead of hanging the run, and the steps that depend on a snapshot are skipped when it was not created. The focus step cannot move the pointer on UTM (see the table above), so it skips `input move` and still checks `screenshot`, `input key`, `input type` and `input click`. Do not touch the mouse during the focus step.

The same steps by hand:

```sh
bin/backroom doctor
bin/backroom image import <bundle.tar.gz> uefi:1
cat > /tmp/utm.yaml <<'YAML'
version: 1
name: utmbox
backend: utm
image: {name: uefi, tag: "1"}
resources: {cpus: 2, memory: 2GiB, disk: 8GiB}
YAML
bin/backroom doctor --config /tmp/utm.yaml
bin/backroom -c /tmp/utm.yaml up
bin/backroom exec utmbox -- uname -a
bin/backroom screenshot utmbox --file /tmp/utm.png
bin/backroom input type utmbox "echo hi" && bin/backroom input key utmbox enter
scripts/verify-no-host-focus.sh -b bin/backroom -c /tmp/utm.yaml utmbox
bin/backroom snapshot create before utmbox --stop && bin/backroom branch utmbox2 utmbox
bin/backroom down utmbox2 && bin/backroom down utmbox
```

Report what differs. Things most likely to need a fix: the display hardware name (`virtio-vga` or `virtio-ramfb`), the serial port edit used for branches, drive growth, and the status text UTM prints. `screenshot` first asks UTM to write under `<state dir>/utm/<name>/`; UTM is a sandboxed app, so if that is refused backroom retries inside UTM's container (`~/Library/Containers/com.utmapp.UTM/Data/tmp`). Report which of the two worked.

### Clean up by hand

An interrupted run (a killed script, a hung step) can leave a VM behind. `scripts/verify-utm.sh` removes the ones named after its `-n` name at the start and at the end (the VM, `<name>2`, `<name>p` and `<name>pb`, each as `backroom-<name>` in UTM), and says what it removed. To do it yourself for a VM `utmbox`:

```sh
bin/backroom down utmbox                  # stops it and removes backroom's record
osascript -e 'tell application "UTM" to stop virtual machine named "backroom-utmbox" by kill'
osascript -e 'tell application "UTM" to delete virtual machine named "backroom-utmbox"'
rm -rf "$HOME/Library/Application Support/backroom/utm/utmbox"
rm -rf "$HOME/Library/Containers/com.utmapp.UTM/Data/Documents/backroom-utmbox.utm"
osascript -e 'tell application "UTM" to get name of virtual machines'
```

The last command shows what UTM still has; no `backroom-utmbox` should be left. Delete only VMs named `backroom-...`: UTM's own guests are not backroom's.

### Ghost entries

UTM 5 can keep listing a VM after its package (`backroom-<name>.utm` in its Documents folder) was deleted outside UTM, and refuses to delete it ("its files are gone"). `backroom up` recognises such an entry by the package path UTM reports for it: it tries to delete it through UTM's scripting, and if UTM refuses it fails with an error that names the entry and the missing path. Quit and reopen UTM, then delete the entry in its window, or use another name in the definition. Do not delete package folders by hand while UTM lists the VM; use the commands above, which delete the VM first.
