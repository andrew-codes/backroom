# 0087 - `up` waits for a VMware guest on one connection

Status: accepted. Refines 0067 and 0027. Answers the first point of 0067's "Not done": VMware refuses a second client, so `Redial` now covers a refused dial.

- Symptom: `backroom up` with `backend: vmware` and a Windows 11 guest on Workstation Pro on Linux ended at the boot timeout. After the first connections, every later one failed with `connection refused`.
- What the client trace and `ss` showed: `WaitReady` dialed, pinged, hung up after 2 seconds and dialed again. At first VMware took each connection. Then it kept one whose client had left, with pings still unread in it, and listened no more.
- Reading of it: VMware takes one client, and listens again only once it saw that client leave. With `serial0.tryNoRxLoss` on it stops reading its client while the guest's port is full, so it does not see the client leave. The first connections were probably read by the firmware.
- Fix, waiting: `agent.Client.Hold`, which `desktop.Control.HoldAgent` turns on for `vmware`. `WaitReady` then waits on one connection for as long as that lasts. It returns only on the answer to the last ping it sent: the agent reads its port in order, so the guest has then read all of it, and VMware sees the client leave.
- Fix, pings: a held connection pings again after a tenth of the time nothing has come back (`heldPingShare`), and after 2 seconds at least. A guest that lost the earlier pings is found at most a tenth later. The pings of a whole day stay under the 4096 bytes a Windows guest takes at once.
- Fix, dialing: with `Redial` set, a dial that is refused or finds no socket file is dialed again, for up to `readerWait`. VMware makes a new socket file each time it listens, so for a moment there is none. No request went out on such a dial, so none runs twice. This holds for `virtualbox` too, which shares `Redial`. The cost: a command to a VM whose socket is gone fails after a minute, not at once.
- `tryNoRxLoss` stays on. Without it VMware accepted every connection, but it can then drop what the guest does not read in time, and a request that lost a byte is no request. No agent answered in that run either, so nobody has seen data arrive with it off.
- Rejected: `Hold` for every driver. The others see a client leave, and a new connection every 2 seconds also finds a guest whose channel was replaced while it booted.
- Tests: `comtest.VMware` is a stand-in for the port as the trace showed it. `internal/agent/hold_test.go` runs the real client and agent over it, for a guest that starts to read at every half second of 10 minutes. `internal/cli/e2e_vmware_test.go` runs `up`, a copy mount, `exec`, `cp` and `down` over it with a fake `vmrun`.

## Limits

- A client that gives up while the guest reads nothing still leaves its bytes in the port: an `up` that reached its timeout or was interrupted, or an `exec` while the guest restarts. Whether VMware frees the port once the guest reads is unknown. If it does not, `down` and `up` do.

## Not done

- Not run on VMware. The guest in the trace never answered, with `tryNoRxLoss` on or off, and nothing shows that it had started to read its port. So the refusals are certain, but they are not shown to be the only reason `up` failed there. Only a run with a guest that finishes its boot can show that.
- The trace is from Workstation Pro on Linux, itself in a VM. Fusion, and the named pipe on Windows, were not looked at. A dial to a busy pipe waits (`hyperv.DialPipe`), and `Hold` applies there too.
