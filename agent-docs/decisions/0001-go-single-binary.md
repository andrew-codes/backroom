# 0001 - Go, single binary

Status: accepted (captain).

- Implement in Go. Ship one static binary per OS/arch. No scripting runtime required.
- Build with `CGO_ENABLED=0` so the six cross-compile targets build on one runner.
- If a backend needs cgo (for example Apple Virtualization bindings), revisit this record before adding it.
