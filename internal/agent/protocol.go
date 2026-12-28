// Package agent is the guest control channel: a line-delimited JSON protocol
// between the host driver and a small agent running inside the guest.
//
// The transport is one serial port. QEMU exposes the guest's first UART
// (ttyS0) as a unix socket on the host; every kernel has a UART driver built
// in, so the channel needs no guest modules and no guest network. Each line
// is one JSON object. The host sends a Request, the agent answers with the
// Response carrying the same ID. OpExecStream is the exception: it is answered
// with a sequence of output frames and one final frame (see Response).
package agent

// PortName is the virtio-serial port name QEMU gives the agent channel of a
// Windows guest. The guest sees it as \\.\Global\org.backroom.agent.0.
const PortName = "org.backroom.agent.0"

// Request operations.
const (
	OpPing = "ping"
	// OpExec runs a command and answers with all its output once the command
	// has exited and the output has ended or gone quiet. A cut sets the answer's
	// Error, as it does on an OpExecStream's final frame (decision 0083).
	OpExec  = "exec"
	OpPut   = "put"   // receive one chunk of a tar stream to unpack at Path
	OpGet   = "get"   // send one chunk of a tar stream packed from Path
	OpMount = "mount" // mount Source on Path (Linux guests only)
	// OpAbort ends the put or get Xfer the agent has not ended: the agent
	// removes its staging file, and a chunk of it that arrives later fails. The
	// host sends it when it stops a transfer early, such as on an interrupt or a
	// failure on the host's side, and after a get it asked to keep (Keep).
	// Agents built before it answer "unknown op"; they keep the file, as an
	// agent that never hears the abort does until the transfer has been idle
	// for transferIdle.
	OpAbort = "abort"
	// OpExecStream runs a command like OpExec but sends its output as it is
	// produced. Guest agents built before it existed answer "unknown op", which
	// Client.ExecStream turns into a buffered OpExec.
	OpExecStream = "exec-stream"
	// OpCancel stops the OpExecStream command with the same ID. It has no
	// answer; the command's final frame follows once it has stopped.
	OpCancel = "cancel"
	// OpStdin carries one chunk of the standard input of the OpExecStream
	// command with the same ID (Data), or its end (EOF). It has no answer of
	// its own; the agent acknowledges consumed bytes with Ack frames.
	OpStdin = "stdin"
	// OpResize sets the window size (Rows, Cols) of the pseudo-terminal of the
	// OpExecStream command with the same ID. It has no answer.
	OpResize = "resize"
	// OpTunnel opens a connection from the agent to 127.0.0.1:Port inside the
	// guest (Proto "tcp", the default, or "udp") and carries its bytes in both
	// directions as frames of the request's ID, so a host can reach a guest
	// service through the channel without a guest address. The first answer is
	// a StreamTunnel frame with no data, once the connection is open; a failure
	// is a Done frame with Error. Guest to host bytes are StreamTunnel frames;
	// the end of the connection is a Done frame. See OpTunnelData, OpTunnelAck
	// and OpCancel. Agents built before it answer "unknown op".
	OpTunnel = "tunnel"
	// OpTunnelData carries one chunk of what the host writes to the tunnel with
	// the same ID (Data), or its end (EOF, which half-closes a TCP connection).
	// For udp, one chunk is one datagram. The agent acknowledges consumed bytes
	// with Ack frames, as it does for OpStdin. Offset is where the chunk ends in
	// the stream: when that is not what the agent has received, bytes were lost
	// on the way, and the agent ends the tunnel with an Error rather than hand
	// the service a stream with a hole. Hosts built before that send no Offset,
	// and agents built before it ignore it.
	OpTunnelData = "tunnel-data"
	// OpTunnelAck tells the agent the host consumed Length bytes of the tunnel's
	// output, so the agent may send that many more (TunnelWindow).
	OpTunnelAck = "tunnel-ack"
)

// Features an agent advertises in the answer to OpPing. An agent built before
// a feature existed does not list it, which is how the host knows not to use it.
const (
	FeatureStdin = "stdin" // OpExecStream accepts Stdin, OpStdin and Ack frames
	FeatureTTY   = "tty"   // OpExecStream accepts TTY and OpResize
	// FeatureTunnel means OpTunnel, OpTunnelData and OpTunnelAck work. It is
	// what lets `ports` forward to a guest that has no address the host can
	// reach (the proxmox and libvirt drivers).
	FeatureTunnel = "tunnel"
)

// StdinWindow is how many stdin bytes the host may have sent that the agent has
// not acknowledged yet. It bounds the agent's memory for a command that does
// not read its stdin. A client with Chunk set, for a guest on a COM port, has
// one chunk outstanding at most instead (Client.stdinWindow).
const StdinWindow = 256 << 10

// TunnelWindow is how many bytes the agent may have sent into a tunnel that the
// host has not acknowledged yet; it bounds what a slow reader can pile up in the
// serial channel's buffers.
const TunnelWindow = 256 << 10

// Stream names carried by output frames.
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
	// StreamTunnel marks the frames of a tunnel: bytes from the guest service,
	// or, with no data, the answer that the connection is open.
	StreamTunnel = "tunnel"
)

// errUnknownOpPrefix starts the error of a request with an op the agent does
// not know. The host matches it to detect an agent that predates an op.
const errUnknownOpPrefix = "unknown op"

// ChunkSize is how much of a file stream one put or get request carries. A
// request is one JSON line, so it bounds the line length the serial port and
// both ends must handle.
const ChunkSize = 192 << 10

// COMChunk is the file, stdin and tunnel chunk for a guest whose agent channel
// is a Windows COM port. serial.sys has a 4096 byte receive buffer and no flow
// control, so a host to guest line over about 4 KB is lost (decision 0046). A
// 2 KiB chunk is about 2.7 KB once base64 encoded, with room for the frame.
const COMChunk = 2 << 10

// COMLineMax is the longest request line a client with Chunk set sends: it is
// COMChunk's frame with room to spare, and under the 4096 byte serial buffer.
const COMLineMax = 3800

// COMGetChunk is how much one get asks for from a guest on a COM port. A Linux
// guest on Hyper-V loses runs of the bytes it sends (decision 0070), and the
// client asks again for a chunk that arrived damaged. At the 300 bytes a
// second of that port a 16 KiB chunk takes about a minute, where ChunkSize
// takes about fifteen.
const COMGetChunk = 16 << 10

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
	// OpTunnelData and OpPing (see Of) use Offset too.
	Data   []byte `json:"data,omitempty"`
	Offset int64  `json:"offset,omitempty"`
	Last   bool   `json:"last,omitempty"`
	// Length is how many bytes a get wants from Offset.
	Length int `json:"length,omitempty"`
	// Keep on a get keeps the transfer after its last chunk, so the host can
	// ask for any chunk of it again, until the host's OpAbort or the idle time
	// ends it. Agents built before it end the transfer on the last chunk.
	Keep bool `json:"keep,omitempty"`
	// Source, FSType, Options and ReadOnly describe a mount.
	Source   string `json:"source,omitempty"`
	FSType   string `json:"fstype,omitempty"`
	Options  string `json:"options,omitempty"`
	ReadOnly bool   `json:"readonly,omitempty"`

	// Stdin on an OpExecStream request announces OpStdin frames: the command
	// reads them as its standard input. Without it the command reads nothing.
	Stdin bool `json:"stdin,omitempty"`
	// EOF on an OpStdin request ends the command's standard input.
	EOF bool `json:"eof,omitempty"`
	// TTY on an OpExecStream request runs the command on a pseudo-terminal of
	// Rows by Cols. Its output, stderr included, arrives as stdout frames and
	// stdin carries the user's keystrokes. OpResize changes Rows and Cols.
	TTY  bool   `json:"tty,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`

	// Port and Proto are the guest loopback endpoint of an OpTunnel.
	Port  int    `json:"port,omitempty"`
	Proto string `json:"proto,omitempty"`

	// Of on an OpPing is the ID of an earlier request: the answer says in
	// Unknown when the agent does not hold it, or, with Offset set, when fewer
	// than Offset bytes of the tunnel's stream had arrived before this ping.
	// Agents built before Of answer like any other ping, and those built before
	// its Offset ignore that.
	Of uint64 `json:"of,omitempty"`
}

// Response is a guest to host message. Error reports a failure to run the
// request at all; a command that ran and failed has a non-zero ExitCode instead.
//
// OpExecStream answers with output frames (Stream and Data set) in the order
// the guest produced them, then one frame with Done set that carries ExitCode
// and Error. Frames of the two streams are not ordered against each other
// beyond the order they were read in the guest. The Done frame comes after all
// the output the command wrote before it exited; when the agent stopped reading
// output that was still coming, its Error says so (decision 0071).
type Response struct {
	// ID comes first and is always written: DropStale finds an answer by it,
	// and a client knows the damaged answer to its request by its opening
	// {"id":<id>, (see channel.onlyAnswerTo).
	ID       uint64 `json:"id"`
	Error    string `json:"error,omitempty"`
	ExitCode int    `json:"exit_code"`
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	Stream   string `json:"stream,omitempty"`
	// Data is the chunk a get returns and Done marks the end of the stream.
	// Sum is the CRC-32C of Data (chunkSum), for the host to check: a Linux
	// guest on Hyper-V loses runs of the bytes it sends, and an answer with a
	// run lost from its data can still parse (decision 0070). An exec's output
	// frames carry it too, and its Done frame carries doneSum (decision 0071).
	// Agents built before those send none.
	Data []byte `json:"data,omitempty"`
	Done bool   `json:"done,omitempty"`
	Sum  string `json:"sum,omitempty"`
	// Sent on an exec's Done frame is how many bytes each output sent, by
	// stream name, and leaves out one that sent none. With it the host tells
	// that the line lost a whole frame (decision 0071).
	Sent map[string]int64 `json:"sent,omitempty"`
	// Features answers OpPing. Ack answers OpStdin: it counts stdin bytes the
	// command has consumed, so the host may send that many more.
	Features []string `json:"features,omitempty"`
	Ack      int      `json:"ack,omitempty"`
	// Unknown answers an OpPing with Of set: it repeats that ID when the agent
	// neither works on the request nor still has to send its last answer, so
	// that answer has already been sent or will never come. With Offset set it
	// also does so for a tunnel that is missing some of its data.
	Unknown uint64 `json:"unknown,omitempty"`
}
