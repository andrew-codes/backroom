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
	OpPing  = "ping"
	OpExec  = "exec"
	OpPut   = "put"   // receive one chunk of a tar stream to unpack at Path
	OpGet   = "get"   // send one chunk of a tar stream packed from Path
	OpMount = "mount" // mount Source on Path (Linux guests only)
)

// ChunkSize is how much of a file stream one put or get request carries. A
// request is one JSON line, so it bounds the line length the serial port and
// both ends must handle.
const ChunkSize = 192 << 10

// Request is a host to guest message.
type Request struct {
	ID      uint64            `json:"id"`
	Op      string            `json:"op"`
	Command []string          `json:"command,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Dir     string            `json:"dir,omitempty"`
	User    string            `json:"user,omitempty"`

	// Path is the guest path of put, get and mount.
	Path string `json:"path,omitempty"`
	// Xfer names one transfer (a random token) across its put or get requests.
	Xfer string `json:"xfer,omitempty"`
	// Data is the chunk of a put; Offset is where it starts in the stream and
	// Last marks the final chunk, which makes the agent unpack the stream.
	Data   []byte `json:"data,omitempty"`
	Offset int64  `json:"offset,omitempty"`
	Last   bool   `json:"last,omitempty"`
	// Length is how many bytes a get wants from Offset.
	Length int `json:"length,omitempty"`
	// Source, FSType, Options and ReadOnly describe a mount.
	Source   string `json:"source,omitempty"`
	FSType   string `json:"fstype,omitempty"`
	Options  string `json:"options,omitempty"`
	ReadOnly bool   `json:"readonly,omitempty"`
}

// Response is a guest to host message. Error reports a failure to run the
// request at all; a command that ran and failed has a non-zero ExitCode instead.
type Response struct {
	ID       uint64 `json:"id"`
	Error    string `json:"error,omitempty"`
	ExitCode int    `json:"exit_code"`
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	// Data is the chunk a get returns and Done marks the end of the stream.
	Data []byte `json:"data,omitempty"`
	Done bool   `json:"done,omitempty"`
}
