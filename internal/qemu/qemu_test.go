package qemu

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

func TestArgsDirectKernelBoot(t *testing.T) {
	m := Machine{
		Name: "demo", Accel: AccelKVM, CPUs: 4, MemoryMiB: 2048,
		Kernel: "/img/vmlinuz", Initrd: "/img/initrd", Cmdline: "console=tty0",
		Disk: "/vm/disk.qcow2", DiskFormat: "qcow2",
		QMPSocket: "/vm/qmp.sock", AgentSocket: "/vm/agent.sock", PIDFile: "/vm/qemu.pid",
		Ports: []config.Port{{Host: 8080, Guest: 80, Protocol: "tcp"}, {Host: 5353, Guest: 53, Protocol: "udp"}},
	}
	a := strings.Join(m.Args(), " ")
	for _, want := range []string{
		"-machine q35,accel=kvm", "-cpu host", "-smp 4", "-m 2048",
		"-display none", "-vga std", "-daemonize", "-pidfile /vm/qemu.pid", "-no-reboot",
		"-chardev socket,id=qmp,path=/vm/qmp.sock,server=on,wait=off",
		"-chardev socket,id=agent,path=/vm/agent.sock,server=on,wait=off", "-serial chardev:agent",
		"hostfwd=tcp:127.0.0.1:8080-:80,hostfwd=udp:127.0.0.1:5353-:53",
		"file=/vm/disk.qcow2,format=qcow2", "-kernel /img/vmlinuz", "-initrd /img/initrd", "-append console=tty0",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("args missing %q:\n%s", want, a)
		}
	}
}

func TestArgsTCGAndDiskBoot(t *testing.T) {
	m := Machine{Name: "d", Accel: AccelTCG, CPUs: 1, MemoryMiB: 256, Disk: "/a,b/disk", DiskFormat: "raw"}
	args := m.Args()
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "accel=tcg") || !strings.Contains(joined, "-cpu max") {
		t.Errorf("tcg flags missing: %s", joined)
	}
	if slices.Contains(args, "-kernel") {
		t.Error("disk boot must not pass -kernel")
	}
	if !strings.Contains(joined, "file=/a,,b/disk") {
		t.Errorf("commas in paths must be escaped: %s", joined)
	}
}

// fakeQMP answers like QEMU: greeting, capabilities, then canned replies,
// with an event interleaved to prove it is skipped.
func fakeQMP(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "brqmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "q.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{}}}` + "\n"))
		dec := json.NewDecoder(conn)
		for {
			var req struct{ Execute string }
			if dec.Decode(&req) != nil {
				return
			}
			switch req.Execute {
			case "boom":
				_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"no way"}}` + "\n"))
			case "query-status":
				_, _ = conn.Write([]byte(`{"event":"STOP"}` + "\n" + `{"return":{"status":"running"}}` + "\n"))
			default:
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			}
		}
	}()
	return sock
}

func TestQMP(t *testing.T) {
	q, err := DialQMP(context.Background(), fakeQMP(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	got, err := q.Execute("query-status", nil)
	if err != nil || !strings.Contains(string(got), "running") {
		t.Fatalf("query-status = %s, %v", got, err)
	}
	if _, err := q.Execute("boom", map[string]string{"a": "b"}); err == nil || !strings.Contains(err.Error(), "no way") {
		t.Errorf("error reply err = %v", err)
	}
	if _, err := DialQMP(context.Background(), filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("dialing a missing socket must fail")
	}
}

func TestPPMToPNG(t *testing.T) {
	ppm := append([]byte("P6\n# comment\n2 2\n255\n"),
		255, 0, 0, 0, 255, 0,
		0, 0, 255, 10, 20, 30)
	out, err := PPMToPNG(bytes.NewReader(ppm))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 2 || b.Dy() != 2 {
		t.Errorf("bounds = %v", b)
	}
	if r, g, bl, _ := img.At(1, 1).RGBA(); r>>8 != 10 || g>>8 != 20 || bl>>8 != 30 {
		t.Errorf("pixel (1,1) = %d %d %d", r>>8, g>>8, bl>>8)
	}
	for name, in := range map[string]string{
		"wrong magic": "P3\n1 1\n255\n",
		"truncated":   "P6\n2 2\n255\nabc",
		"empty":       "",
		"bad maxval":  "P6\n1 1\n65535\nxxxxxx",
		"huge":        "P6\n99999 99999\n255\n",
	} {
		if _, err := PPMToPNG(strings.NewReader(in)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// scriptedServer accepts one unix connection and runs fn on it.
func scriptedServer(t *testing.T, fn func(net.Conn)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "brqs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		fn(conn)
	}()
	return sock
}

func TestQMPNegotiationFailures(t *testing.T) {
	// The server hangs up before sending a greeting.
	sock := scriptedServer(t, func(net.Conn) {})
	if _, err := DialQMP(context.Background(), sock); err == nil || !strings.Contains(err.Error(), "greeting") {
		t.Errorf("no greeting err = %v", err)
	}
	// The server greets but rejects capability negotiation.
	sock = scriptedServer(t, func(c net.Conn) {
		_, _ = c.Write([]byte(`{"QMP":{}}` + "\n"))
		buf := make([]byte, 256)
		_, _ = c.Read(buf)
		_, _ = c.Write([]byte(`{"error":{"class":"CommandNotFound","desc":"nope"}}` + "\n"))
	})
	if _, err := DialQMP(context.Background(), sock); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("capabilities err = %v", err)
	}
}

func TestQMPConnectionDropsMidCommand(t *testing.T) {
	sock := scriptedServer(t, func(c net.Conn) {
		_, _ = c.Write([]byte(`{"QMP":{}}` + "\n"))
		dec := json.NewDecoder(c)
		var req map[string]any
		_ = dec.Decode(&req) // qmp_capabilities
		_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
		_ = dec.Decode(&req) // the next command gets no answer
	})
	q, err := DialQMP(context.Background(), sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	if _, err := q.Execute("quit", nil); err == nil || !strings.Contains(err.Error(), "quit") {
		t.Errorf("dropped connection err = %v", err)
	}
	if _, err := q.Execute("again", nil); err == nil {
		t.Error("a closed session must keep failing")
	}
}

func TestPPMHeaderEdgeCases(t *testing.T) {
	// A comment between header tokens and no trailing newline after maxval's
	// single whitespace byte must still parse.
	ppm := append([]byte("P6 1 # width done\n1 255\n"), 1, 2, 3)
	if _, err := PPMToPNG(bytes.NewReader(ppm)); err != nil {
		t.Errorf("comment inside the header: %v", err)
	}
	for name, in := range map[string]string{
		"non numeric size": "P6\nx 1\n255\n",
		"comment to eof":   "P6\n# never ends",
		"magic only":       "P6",
		"zero width":       "P6\n0 1\n255\n",
	} {
		if _, err := PPMToPNG(strings.NewReader(in)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
