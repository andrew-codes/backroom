# 0040 - Proxmox serial relay: the `qm terminal` banner, and names that lag

Status: accepted (captain intent, found on a Proxmox VE 8.3.4 cluster after 0039). Refines 0033; the relay wire format there stands.

## Problem

On the real cluster `TestLiveHost` passed create, snapshot, restore, clone and start, then failed at `echoOverSerial` ("the serial relay never echoed") after about three minutes, with `termproxy` and `vncwebsocket` (101) repeating every few seconds in `access.log`. It also left two stopped guests with one name.

## What the source says (pve-manager, qemu-server, pve-xtermjs `termproxy/src/main.rs`, pve-http-server)

- `POST .../termproxy?serial=serial0` runs `termproxy <port> --path /vms/<id> --perm VM.Console -- qm terminal <id> -escape 0 -iface serial0` and returns `user` (the full token id), `ticket`, `port`, `upid`.
- `vncwebsocket` answers 101 and then only copies payloads: pveproxy strips websocket framing in both directions. The 101 is logged before termproxy has read a byte, so it proves nothing about the relay.
- termproxy reads one line `<user>:<ticket>\n` (10 s limit), checks the ticket against the one it was started with and against the API (`/access/vncticket` or `/access/ticket`, which accept a token id and `VM.Console`), writes `OK`, then runs `qm terminal` on a pty. Client input is `0:<len>:<data>`, `1:<cols>:<rows>:` or `2` (ping, skipped as an unknown type); output is the raw pty bytes. There is no idle limit on the websocket.
- `qm terminal` prints `starting serial terminal on interface serial0` and a newline (the pty adds `\r`) and then runs `socat UNIX-CONNECT:/var/run/qemu-server/<id>.serial0 STDIO,raw,echo=0`. Until socat has made the pty raw, the pty is a cooked terminal with echo, so a byte written then is echoed by the line discipline and does not reach the guest.
- The old relay wrote its test bytes right after `OK` and read the first bytes back as the guest's answer. The first bytes are the banner (or the pty's echo of the write), so every attempt read the wrong bytes and was redialled: one termproxy plus one websocket per attempt, which is the log. It was the same for the agent, which sees the banner as line noise.
- `cluster/resources` takes tags from the VM config at once but `name`, `status` and `template` from pvestatd's round (about 10 s). A just-created VM has `status: unknown` and no name there. `find` by name saw nothing, so the second `Create` of the live test (expected `ErrExists`) made a second guest with the same name and tags, and `Delete` then refused the name two guests share while the test swallowed some errors. That is the leftover pair.

## Decision

- `DialAgent` logs in with the `user` the termproxy call returned, waits for `OK`, then reads and drops the `qm terminal` banner line (also when it arrives in pieces or in the message with `OK`), then waits `settle` (400 ms) for socat before any byte is written. Output that does not start like the banner is guest output and is kept. No banner within 30 s is an error that says so. The keepalive starts after the login line, never before it.
- A failed login reads the last lines of the termproxy task (`GET /nodes/{node}/tasks/{upid}/log`) into the error: that is where termproxy writes `failed reading ticket` and `authentication request failed`.
- `BACKROOM_REMOTE_DEBUG=1` prints the relay's steps and the first four frames each way to stderr (`internal/remote/debug.go`). Tickets, the token secret and everything after those frames are never printed, so the output can be pasted.
- `managed` completes any backroom-tagged resource that has no name or a status of `unknown` from the VM's own `config` and `status/current`. Untagged VMs are never read. A VM whose config no longer exists is skipped.
- `Clone` reads the clone's name back and fails (removing the clone, which carries the call's claim) when it is not the name asked for. `Delete` and `DeleteGuest` wrap stop and destroy failures with the guest name and vmid. A task whose exit status is `WARNINGS: n` succeeded.
- The live test removes its guests by id through `DeleteGuest` (so twins go too), reports each failure, waits for the listing to be empty, and prints what each failed echo attempt read.
- The fake keeps the real rules: the first bytes must be `<user>:<ticket>\n` with nothing before them, no reply otherwise; `OK`, then the banner after a delay; a cooked, echoing pty until a later moment; input parsed as termproxy does; a lagging resource list. `TestFakeTermproxyRejectsTheNaiveRelay` and `...APingBeforeTheLogin` pin that the old behaviour cannot pass again.
- Not chosen: sniffing for the first guest byte instead of waiting `settle` (the agent speaks only when spoken to); treating a missing banner as success (it hides a dead `qm terminal`); `Delete` picking one of two same-named guests (decision 0037).

## Verification

Unit tests over the fake. Not run against the cluster from here: the captain reruns `BACKROOM_E2E_REMOTE=proxmox go test -run TestLiveHost -v ./internal/remote/`, and with `BACKROOM_REMOTE_DEBUG=1` if it still fails.
