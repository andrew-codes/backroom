// Package agent is the guest control channel: a line-delimited JSON protocol
// between the host driver and a small agent running inside the guest.
//
// The transport is one serial port. QEMU exposes the guest's first UART
// (ttyS0) as a unix socket on the host; every kernel has a UART driver built
// in, so the channel needs no guest modules and no guest network. Each line
// is one JSON object. The host sends a Request, the agent answers with the
// Response carrying the same ID.
package agent

// PortName is the virtio-serial port name QEMU gives the agent channel of a
// Windows guest. The guest sees it as \\.\Global\org.backroom.agent.0.
const PortName = "org.backroom.agent.0"

// Request operations.
const (
	OpPing = "ping"
	OpExec = "exec"
)

// Request is a host to guest message.
type Request struct {
	ID      uint64            `json:"id"`
	Op      string            `json:"op"`
	Command []string          `json:"command,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Dir     string            `json:"dir,omitempty"`
	User    string            `json:"user,omitempty"`
}

// Response is a guest to host message. Error reports a failure to run the
// request at all; a command that ran and failed has a non-zero ExitCode instead.
type Response struct {
	ID       uint64 `json:"id"`
	Error    string `json:"error,omitempty"`
	ExitCode int    `json:"exit_code"`
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
}
