# 0069 - Forwarded ports to remote Windows guests keep every byte or fail

Status: accepted (closes the forwarded port gap that 0061 names). Refines 0037.

- Rule: bytes sent through a forwarded port to a Windows guest on COM1 (`libvirt`, `proxmox`) arrive complete and unchanged, or the connection fails with an error at both ends.
- Symptom: 60,000 bytes sent to a listener in a Windows 11 guest on libvirt arrived short in five of six runs, three times with an orderly end on both sides and twice with a client that hung. 24 connections of 2,500 bytes at once: 12 arrived, 12 timed out while they opened. It is not the agent letting go of a command's last output: the bytes were lost on the way in, and the listener's own count and hash say so.
- Cause: three things together. COM1 drops what does not fit the 4096 byte receive buffer of serial.sys (0046), and `agent.Client.Tunnel` sent frames of up to 32 KiB with up to 256 KiB unacknowledged. A frame with a hole in it is not JSON, so the agent skipped it and wrote the next one to the service. And the end marker, the guest's orderly close and the forwarder's orderly close made the cut stream look complete.

## No loss

- `Client.Chunk` now covers tunnels. For a Windows guest a TCP tunnel sends one frame of 2 KiB and waits for its acknowledgement, as `put` and stdin do; small writes that come in meanwhile go out together. A UDP datagram goes out whole, so one that does not fit a line of `COMLineMax` (about 2.7 KB) is refused.
- One frame per tunnel is not enough: ten tunnels, or a tunnel and two commands, add up past the buffer. `agentmux.Broker.Unread` caps what all clients together have in the port (`pace.go`). The agent reads its lines in order, so an answer to one line proves that it read that line and all before it: a `pong`, an acknowledgement or an exec's first frame is the proof, and no new message was needed. When the answers under way do not make the room, the broker sends its own ping. The limit is `COMLineMax` (3,800 bytes); the other 296 bytes are room for those pings. A ping without an answer goes out again after 15 seconds, which covers a restarted guest.
- `__remotechan` learns the guest's OS from its new flag `-guest-os`, because only the caller has the guest's record. `putClient` (0061) uses the same `shareConsole`.
- Linux guests keep the large frames and no pacing: no loss was seen there, and small frames would cost them a round trip per 2 KB.

## Or an error

- `Request.Offset` on `OpTunnelData` is where the frame ends in the stream. An agent that has received something else ends the tunnel with an error. The end marker carries the total.
- `Request.Offset` on a ping about a tunnel (`Of`, 0060) is how much of the stream should have arrived. `Unknown` answers both an unknown tunnel and one that is missing bytes. The host asks only while it waits for an acknowledgement or for the end after its end marker, so an idle tunnel costs nothing on the console. The first ping goes out after 15 quiet seconds, so a lost connection fails within 30 seconds. `docs/backends/` names that number.
- `Tunnel.CloseWrite` waits until the service took everything, then sends the end marker. A tunnel whose service closed before that ends with an error, not with `io.EOF`.
- The agent sets the connection to the service to reset on close and turns that off only when the service has the whole stream, or ended its own side in order. So a cancel, a loss and a killed agent are a reset for the service.
- `portfwd` passes a failure on as a reset in both directions. Before, a failed dial, a client that broke off and a `Forwarder.Close` all looked like an orderly end. This part is the same for every driver that forwards ports through `portfwd`.

## Old agents and old hosts

Every new field is one that older builds ignore. With a new host and an old agent nothing is lost, since the host alone keeps the buffer from overrunning. The agent's half is then missing: the service can see an orderly end when its client broke off, and only a restart the agent answers for (0060) or a silent guest ends a waiting connection.

## How it is checked

- `internal/comtest.Port` stands in for COM1: a 4096 byte buffer that drops what does not fit, read late. The tests of 0061 use it too.
- `internal/backend/remote_ports_com_test.go` runs the real forwarder, broker, client and agent over it: 60 seeded cases of up to 8 uploads at once, some broken off by their client, next to datagrams and commands with input. Each service gets every byte, or a reset and a true beginning. The port must drop nothing. A second test restarts the agent under 8 uploads.
- A TLA+ spec of the broker, the port, the agent and the clients was checked for all orders of events with two connections, a command and a restart, and with one connection of two pieces. No order gave a service part of a stream as all of it, dropped a line or left a connection hanging. The spec is not in the repository: it checks the design, and each order it was built to catch has a test of the real code.
- Measured on a Windows 11 guest on libvirt, with the cases of Symptom: every upload arrived whole, or failed with a reset at both ends.
  - 60,000 bytes took 20 seconds to 2 minutes. The guest's load sets the speed, not the agent: on one busy guest, agents built before and after this change took 53 to 122 seconds.
  - 24 connections of 2,500 bytes at once all arrived, and so did an upload next to three commands and a `cp`.
  - A client that broke off reached the service as a reset. An agent restart during an upload failed the client 20 seconds later, and the service saw a reset.

## Rejected

- Small frames alone: a few connections and commands at once still overrun the port. The tests above fail when the broker does not pace.
- A checksum of the whole stream in the end marker: the offsets already find every loss, also one inside a frame, which then parses with less data than its offset says or not at all. And a checksum would only tell at the end.
- One console per connection: 0037.

## Not done

- Not run on a real Proxmox node.
- A service that ends its own side first still ends the whole connection, as before (0037). The client gets the whole answer, and an error if the service had not taken all it sent.
- `virtualbox`, `vmware`, `hyperv` and `qemu` also put a Windows guest's agent on COM1, but they forward ports without agent tunnels or `portfwd`, so this record does not change them.
