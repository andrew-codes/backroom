# 0031 - Remote driver: Proxmox and libvirt

Status: accepted (captain intent for issue 22). Refines 0003 and 0008: two more drivers, `proxmox` and `libvirt`, selected by `backend:` like the others, over one `remote.Host` interface.

## Evaluation

Question: can a driver on this machine meet the `Backend` contract on a hypervisor reached over the network, with auth, TLS and leak cleanup? Checked 2026-11-29 on a Mac (darwin/arm64). `command -v`: `qemu-img` present; `virsh`, `pvesh`, `libvirtd` absent (`virsh` and `libvirtd` came from `brew install libvirt` during this work). No Proxmox host was reachable.

| Contract item | Proxmox (REST API, API token) | libvirt (`virsh -c <uri>`) |
| --- | --- | --- |
| create | upload the base disk once as an `import` volume, `POST /nodes/{n}/qemu` with `import-from`; needs PVE 8.2+ and a storage with `import` content | `vol-upload` the base disk once, per guest a qcow2 volume backed by it, `define` generated XML. Checked live (qemu:///session) |
| start, stop, delete | `status/start`, `status/stop`, `DELETE ?purge=1` | `start`, `destroy`, `undefine --nvram --snapshots-metadata`. Checked live |
| graceful stop | `status/shutdown` with `timeout` and `forceStop` | `shutdown`, poll, then `destroy` |
| exec, streaming, stdin, tty, cp | the guest agent protocol, unchanged, over the guest's first serial port relayed by `termproxy` + `vncwebsocket` | the same protocol over `virsh console` on a pty |
| snapshot, restore, branch | `snapshot` (`vmstate=0`), `rollback`, full `clone` | internal qcow2 snapshots, `vol-clone`. Snapshot, restore and clone checked live |
| status, ls | `/cluster/resources`, `status/current` | `list --all`, `domstate` |
| screenshot, input | not supported: Proxmox has no screenshot or pointer API usable with an API token | `virsh screenshot`, QMP `input-send-event` through `qemu-monitor-command` (not booted here) |
| ports, share mounts | not supported (typed error) | not supported (typed error) |

Verdict: the contract can be met. Screenshot, input, `ports` and share `mounts` are not available on Proxmox, and `ports` and share `mounts` on neither; each returns `backend.ErrNotSupported` (exit 2, JSON code `not_supported`) and is listed in `docs/backends/`. Nothing returns `ErrNotImplemented`.

Live here, against `qemu:///session` libvirt with software emulation: `doctor --config`, `up`, snapshot, restore, branch, `reap` (dry run and delete), and `TestLiveHost`, which boots a guest that echoes its serial port and proves the `virsh console` relay on two fresh connections, plus screenshot, shutdown and delete. Live runs also found three wrong assumptions that are fixed: `DialAgent` must wait for virsh's console banner before writing (earlier bytes are lost); libvirt 12 `snapshot-info` has no creation time (the driver reads `<creationTime>` from `snapshot-dumpxml`) and a session connection has no libvirt networks (`BACKROOM_LIBVIRT_NETWORK=user` selects user-mode networking). Not live: everything on Proxmox, a real image with the agent, libvirt input, TLS and ssh transports. `internal/remote/live_test.go` runs those steps against a real host when `BACKROOM_E2E_REMOTE` is set; the PR lists the commands.

## Decisions

- Guest channel: the guest agent keeps speaking its JSON protocol on the guest's first UART (`ttyS0`), as on amd64 qemu, so every amd64 disk image that runs the agent works unchanged. The hypervisor's control plane carries the bytes: Proxmox `termproxy` for `serial0` plus a websocket to `vncwebsocket` (`0:<len>:<data>` frames in, raw bytes out, ticket handshake first), libvirt `virsh console --force` on a pty in raw mode. `agent.Client.Dial` is the seam; no agent change. Cost: one control-plane round trip per request, and a UART's throughput (`cp` is slow, as on the amd64 qemu driver).
- Not chosen: Proxmox's QEMU guest agent exec (no stdin, no streaming, no tty); an agent listening on TCP (needs a guest address, a guest-side TLS identity and image changes; the lab network may not be routable from the runner); the libvirt C binding or a Go RPC client (cgo or a large dependency for what `virsh` already does, and `virsh` handles `qemu+ssh` and `qemu+tls` itself).
- Bootable disk only: a bundle must have a qcow2 or raw `disk` and be amd64 Linux. A kernel-only bundle (the `minimal` image) is refused at create with a message, because a kernel file here is not visible to the hypervisor and Proxmox API tokens cannot set `args`. Tracked in issue 90.
- Credentials: environment or a 0600 YAML credentials file (`BACKROOM_REMOTE_CREDENTIALS`), `*_SECRET_FILE` for orchestrators; never `backroom.yaml`, never the local record, never an error string (tested). A kind with no settings is not registered at all, so a host that never uses a lab pays nothing; incomplete settings fail with the variable names. `config.Config.Backend` only names the driver.
- TLS: verification is on by default. `BACKROOM_PROXMOX_CA_FILE` adds a private CA, `BACKROOM_PROXMOX_FINGERPRINT` pins the leaf certificate (for a fresh Proxmox with its self-signed one; session tickets are off so a resumed session cannot skip the pin), `BACKROOM_PROXMOX_INSECURE=1` is the only way to turn it off and `doctor` warns. Plain `http` is refused unless INSECURE. libvirt transport security is the URI's (`qemu+ssh`, `qemu+tls?pkipath=`); a URI with a password is refused.
- Labels and TTL: every guest carries `backroom`, `bk-owner-<owner>`, `bk-created-<epoch>` and `bk-expires-<epoch>` (a Proxmox tag; libvirt `<description>`). The TTL is `BACKROOM_REMOTE_TTL`, default 8h, `0` for never. Labels live on the hypervisor, so any machine can find a leaked guest. `backroom reap` (all owners, expired only; `--owner`, `--all --owner`, `--dry-run`) and the `leaked-guests` doctor check use them. A guest without the `backroom` tag is never listed or touched.
- Owners: `BACKROOM_REMOTE_OWNER`, default the user name. A driver sees only its owner's guests in `ls`, `status` and every by-name call; another owner's guest answers "not found". Names are one namespace per hypervisor, so a clash is `ErrExists` naming the owner. CI jobs should set a distinct owner and use `run`, whose names are unique.
- Router: remote drivers are registered only when configured, are asked last in `owner` probing, and an error from one is returned only when no driver found the VM; `ls` warns on stderr and still lists local guests when a lab is down.
- Local state: `<home>/remote/<kind>/<name>/vm.json` (exec defaults as secret references, copy mounts, provision steps and their done flags), apart from `<home>/vms/` so local drivers never mistake it for theirs. A guest without a record (made on another machine) still takes exec, cp, snapshot and delete.
- `network.mode none` drops the NIC (the agent does not use the network). `stop_timeout` works (`StopGraceful`). `ready` and `up --wait` are driver-independent.
- Not done, tracked as issues: kernel-only images on libvirt and Proxmox (90); Proxmox screenshot and input over its VNC websocket (91); `ports` over the agent (92); arm64 and Windows guests (93); an amd64 disk image builder (94); live verification on a Proxmox host (95).
