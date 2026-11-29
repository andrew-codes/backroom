# 0034 - Proxmox screenshot and input over the VNC websocket

Status: accepted (captain intent for issue 91). Refines 0033: its "screenshot, input: not supported" row for Proxmox is replaced.

## Evaluation

Question: can `screenshot` and `input key|type|click|move` work on Proxmox with an API token, without touching host focus? Checked 2026-11-29 on a Mac (darwin/arm64). No Proxmox host was reachable, so the wire behaviour below follows the PVE 8 API documentation and the RFB specification (RFC 6143) and was exercised only against fakes.

- Proxmox has no screenshot or pointer endpoint, but `POST /nodes/{n}/qemu/{id}/vncproxy` with `websocket=1` starts a relay to QEMU's built-in VNC server and returns a port, a ticket and (with `generate-password=1`) a one-time password. `GET .../vncwebsocket?port=&vncticket=` upgrades to a websocket that carries the RFB stream unchanged. This is the path the web console uses and it needs only `VM.Console`.
- No RFB or VNC code existed in the repo (the libvirt driver shells out to `virsh screenshot`, the VirtualBox and VMware drivers use their own tools), so there was nothing to reuse.
- No browser, `vncviewer` or window: the client runs in-process on a byte stream, so the host's focus and pointer cannot be involved. `scripts/verify-no-host-focus.sh` is backend-agnostic and needed no change.

## Decisions

- New package `internal/rfb`: a small RFB client over `io.ReadWriteCloser`. It speaks RFB 3.3, 3.7 and 3.8, security types None and VNC password (single DES, as the protocol defines; the lint suppressions say so), asks for one 32-bit little-endian true-colour format and the Raw and DesktopSize encodings, and ignores bell, colour map and clipboard messages. QEMU's VNC server always offers Raw, so no compressed encoding is implemented. A server that sends anything else fails with a message naming it.
- Password: the one-time `password` from `vncproxy` when the host returns it, else the ticket (the web console's behaviour). A host that rejects `generate-password` (older PVE) gets one retry without it.
- One console session per call: `screenshot` and each `input` open a `vncproxy`, do their work and close. Input is made synchronous by a one-pixel update request after the events, which an in-order server answers only after handling them, so closing the websocket cannot drop the last key.
- Input mapping: `internal/input` names become X11 keysyms (`rfb.Keysym`); modifiers are held around the key and released in reverse, also on error. `type` is one press per character on the US layout (as the other drivers), with `TypePause` between them. Pointer events are absolute in guest display pixels and a point outside the display is an error naming the size, because RFB has no scaling and an out-of-range value would wrap. `click` is move, button down, hold, button up, then the sync.
- Pointer needs the guest's USB tablet (the Proxmox VM option `tablet`, on by default, which backroom does not turn off). Without it QEMU emulates a relative mouse from absolute positions and a click may land off target. Documented in `docs/backends/proxmox.md`.
- Bad events (unknown key, character off the US keyboard, unknown button) are refused before a console ticket is requested.
- Not done: a screenshot of a guest whose VGA is `serial0` (it has no VNC display; the Proxmox error is shown), VNC over TLS (the websocket already is), and any encoding but Raw (a screenshot is small and rare).

## Verification

Unit tests drive the client against `rfb/rfbtest`, a fake RFB server (all three versions, both security types, resize, split updates, chatter and server faults), and the Proxmox host against the fake PVE API with that server behind a real websocket. Live on a Proxmox host, not run here: `TestLiveHost` (boots a boot sector, then screenshot and input) and `scripts/verify-no-host-focus.sh`; the PR lists the commands.
