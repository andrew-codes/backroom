# 0043 - The Windows agent opens its port for overlapped I/O

Status: accepted (captain intent: `exec` hung on the Windows 11 ARM64 qemu guest while `up` and `status` worked). Refines 0008.

- Symptom: `backroom up` returns (the agent answered a ping) but `exec` of any command never returns and prints nothing.
- Cause: `agent.OpenSerial` used `os.OpenFile`, a synchronous handle. Windows holds a synchronous handle's file object lock for the whole of an I/O call, so the `ReadFile` the request loop always has pending blocks every `WriteFile` on the same handle. A response is written only when the host sends another request. A ping can win the race (its goroutine writes before the loop issues the next read), so the ready check passes. An exec answers long after the loop is back in `ReadFile`, so its output frames and its final frame are never sent.
- Fix: `OpenSerial` (windows) opens the device with `FILE_FLAG_OVERLAPPED` and `port` does each Read and Write as an overlapped call with its own event. Reads and writes proceed at the same time; `Close` cancels pending I/O with `CancelIoEx` and waits for it. A read that completes with no bytes is `io.EOF`, as for a file, so the agent's reopen loop is unchanged.
- The same agent serves COM1 on Hyper-V and the remote drivers, so they get the fix too.
- The agent takes `-log <file>`; `Install-Agent.ps1` passes `C:\backroom\agent.log`. It records start, port open and `Serve` errors, so a stuck guest can be read after the fact.
- Tests: `internal/agent/serial_windows_test.go` (Windows only) runs a pending Read against a Write, Close against a pending Read, and a full exec through `Serve` on a named pipe. They were cross-compiled but not run on a Windows guest by the author; run `go test ./internal/agent` in a Windows guest.
- The fix lives in the agent binary baked into the image, so an existing image must be rebuilt (`make agent-windows-arm64`, then the Packer build).
