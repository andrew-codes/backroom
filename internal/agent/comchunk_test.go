package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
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
func TestCOMChunkKeepsPutAndStdinLinesUnder4KB(t *testing.T) {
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
