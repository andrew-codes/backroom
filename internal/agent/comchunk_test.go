package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// maxWrite records the longest single write a client makes to the agent: each
// request is one write of one JSON line.
type maxWrite struct {
	io.ReadWriteCloser
	longest *int
}

func (m maxWrite) Write(p []byte) (int, error) {
	if len(p) > *m.longest {
		*m.longest = len(p)
	}
	return m.ReadWriteCloser.Write(p)
}

// serial.sys loses a host to guest line over about 4096 bytes (decision 0046),
// so a client with Chunk set to COMChunk must never send a longer request.
// Decision 0069 adds tunnels to put and stdin.
func TestCOMChunkKeepsPutStdinAndTunnelLinesUnder4KB(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	c.Chunk = COMChunk
	longest := 0
	dial := c.dial
	c.Dial = func(ctx context.Context) (io.ReadWriteCloser, error) {
		conn, err := dial(ctx)
		return maxWrite{conn, &longest}, err
	}

	work := t.TempDir()
	payload := make([]byte, 40*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(work, "blob.bin")
	writeFile(t, src, payload, 0o640)
	dst := filepath.Join(work, "out.bin")
	if err := c.Put(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, payload) {
		t.Fatal("put through small chunks changed the file")
	}
	if longest >= 4096 {
		t.Errorf("longest put request was %d bytes, serial.sys drops anything over 4096", longest)
	}

	longest = 0
	var out syncBuf
	stdin := strings.Repeat("x", 30*1024)
	if _, err := c.ExecStreamIO(context.Background(), []string{"cat"}, nil, "", "", StreamIO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if out.String() != stdin {
		t.Errorf("stdin echoed %d bytes, want %d", len(out.String()), len(stdin))
	}
	if longest >= 4096 {
		t.Errorf("longest stdin request was %d bytes, serial.sys drops anything over 4096", longest)
	}

	longest = 0
	tn, err := c.Tunnel(context.Background(), echoTCP(t), "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tn.Close() }()
	if _, err := tn.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(tn); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("the tunnel echoed %d of %d bytes (%v)", len(got), len(payload), err)
	}
	if longest >= 4096 {
		t.Errorf("longest tunnel request was %d bytes, serial.sys drops anything over 4096", longest)
	}
}

// A datagram cannot be cut into pieces, so one whose request line a COM port
// would lose is refused with the limit (decision 0069).
func TestCOMTunnelRefusesALongDatagram(t *testing.T) {
	c := serveOn(t)
	c.Chunk = COMChunk
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	tn, err := c.Tunnel(context.Background(), pc.LocalAddr().(*net.UDPAddr).Port, "udp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tn.Close() }()
	if _, err := tn.Write(make([]byte, 2700)); err != nil {
		t.Errorf("a datagram of 2700 bytes: %v", err)
	}
	if _, err := tn.Write(make([]byte, 2900)); err == nil || !strings.Contains(err.Error(), "3800") {
		t.Errorf("a datagram of 2900 bytes: %v, want the 3800 byte limit", err)
	}
}

// A COM port guest loses a request line over about 4 KB, so the client
// refuses one with an error that names the limit instead of hanging.
func TestCOMClientRefusesALongExecLine(t *testing.T) {
	skipWindows(t)
	c := serveOn(t)
	long := []string{"echo", strings.Repeat("a", 5000)}

	if _, err := c.Exec(context.Background(), long, nil, "", ""); err != nil {
		t.Fatalf("a client without Chunk must not limit the line: %v", err)
	}
	c.Chunk = COMChunk
	_, err := c.Exec(context.Background(), long, nil, "", "")
	if err == nil || !strings.Contains(err.Error(), "COM port") || !strings.Contains(err.Error(), "3800") {
		t.Fatalf("Exec error = %v", err)
	}
	var out syncBuf
	_, err = c.ExecStreamIO(context.Background(), long, nil, "", "", StreamIO{Stdout: &out, Stderr: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "COM port") {
		t.Fatalf("ExecStreamIO error = %v", err)
	}
	if _, err := c.Exec(context.Background(), []string{"echo", "hi"}, nil, "", ""); err != nil {
		t.Fatalf("a short command must still run: %v", err)
	}
}
