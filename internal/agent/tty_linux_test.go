package agent

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// openPTY returns the master and slave paths of a new pseudo terminal, which
// stands in for the guest's serial port.
func openPTY(t *testing.T) (master *os.File, slavePath string) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo terminals here: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	var unlock, n uint32
	if err := ioctl(m.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil { //nolint:gosec // ioctl argument
		t.Skipf("cannot unlock pty: %v", err)
	}
	if err := ioctl(m.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil { //nolint:gosec // ioctl argument
		t.Skipf("cannot name pty: %v", err)
	}
	return m, "/dev/pts/" + itoa(n)
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func TestOpenSerialIsRawAndServes(t *testing.T) {
	master, slave := openPTY(t)
	port, err := OpenSerial(slave)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = port.Close() }()

	var term syscall.Termios
	if err := ioctl(port.Fd(), syscall.TCGETS, unsafe.Pointer(&term)); err != nil { //nolint:gosec // ioctl argument
		t.Fatal(err)
	}
	if term.Lflag&(syscall.ECHO|syscall.ICANON) != 0 || term.Oflag&syscall.OPOST != 0 {
		t.Errorf("port is not raw: lflag=%#x oflag=%#x", term.Lflag, term.Oflag)
	}

	// A request written to the "host" end is answered with a response on it.
	go func() { _ = Serve(context.Background(), port) }()
	if _, err := master.WriteString(`{"id":42,"op":"ping"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = master.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 256)
	var got string
	for !strings.Contains(got, `"id":42`) {
		n, err := master.Read(buf)
		if err != nil {
			t.Fatalf("no response, got %q: %v", got, err)
		}
		got += string(buf[:n])
	}
}

func TestOpenSerialRejectsNonTerminals(t *testing.T) {
	if _, err := OpenSerial("/dev/null"); err == nil {
		t.Error("/dev/null is not a terminal")
	}
	if _, err := OpenSerial("/no/such/device"); err == nil {
		t.Error("a missing device must fail")
	}
}

func TestOpenChannelAcceptsNonTTY(t *testing.T) {
	// A virtio-serial port is a character device without line settings;
	// /dev/null stands in for it.
	f, err := OpenChannel("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := OpenChannel("/no/such/device"); err == nil {
		t.Error("a missing device must fail")
	}
}

// TestOpenChannelIsNotPolled guards the fix for copies that never finished on
// a virtio-serial port (decision 0064): the port must not be in an epoll set
// while the agent reads it with a blocking read. A fifo stands in for the
// port: it is no tty either, and os.OpenFile puts it in the runtime's epoll
// set too.
func TestOpenChannelIsNotPolled(t *testing.T) {
	path := t.TempDir() + "/port"
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no fifo: %v", err)
	}
	ch, err := OpenChannel(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ch.Close() }()
	if n := timesPolled(t, path); n != 0 {
		t.Errorf("the port is in an epoll set %d times, want 0", n)
	}

	// The same count sees a file that is polled, so the 0 above means something.
	before := timesPolled(t, path)
	polled, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // a path the test made
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = polled.Close() }()
	if n := timesPolled(t, path) - before; n != 1 {
		t.Errorf("os.OpenFile added the file to %d epoll sets, want 1", n)
	}
}

// timesPolled counts the descriptors of the file at path that are in an epoll
// set of this process.
func timesPolled(t *testing.T, path string) int {
	t.Helper()
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	n := 0
	for _, fd := range fds {
		if to, _ := os.Readlink("/proc/self/fd/" + fd.Name()); to != "anon_inode:[eventpoll]" {
			continue
		}
		info, err := os.ReadFile("/proc/self/fdinfo/" + fd.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(info), "\n") {
			f := strings.Fields(line) // "tfd: <watched descriptor> events: ..."
			if len(f) < 2 || f[0] != "tfd:" {
				continue
			}
			if got, err := os.Stat("/proc/self/fd/" + f[1]); err == nil && os.SameFile(got, want) {
				n++
			}
		}
	}
	return n
}

func TestPersistentPortWaitsOutHostDisconnects(t *testing.T) {
	// A pipe whose write end closes and reopens stands in for a virtio-serial
	// port: reads return end of file while the host is away.
	dir := t.TempDir()
	path := dir + "/port"
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no fifo: %v", err)
	}
	port, err := OpenChannel(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = port.Close() }()

	for _, msg := range []string{"first\n", "second\n"} {
		w, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(msg)
		_ = w.Close() // the host disconnects; the next read sees end of file
		buf := make([]byte, 16)
		done := make(chan int, 1)
		go func() { n, _ := port.Read(buf); done <- n }()
		select {
		case n := <-done:
			if string(buf[:n]) != msg {
				t.Fatalf("read %q, want %q", buf[:n], msg)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("read of %q never returned", msg)
		}
	}
}
