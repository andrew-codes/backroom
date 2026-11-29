package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
	"unsafe"
)

// OpenSerial opens a serial device and puts it in raw mode so the protocol
// bytes pass through untouched (no echo, no newline translation). A device
// that is not a tty is an error; OpenChannel accepts those.
func OpenSerial(path string) (*os.File, error) {
	f, _, err := openSerial(path, false)
	return f, err
}

// OpenChannel opens the device the host reaches the agent through. A UART
// behaves like OpenSerial. A virtio-serial port reads as end of file whenever
// the host is not connected, and data the host sends while the guest has the
// port closed is lost, so the port is kept open and a read waits out the gaps
// between host connections instead of ending.
func OpenChannel(path string) (io.ReadWriteCloser, error) {
	f, isTTY, err := openSerial(path, true)
	if err != nil || isTTY {
		return f, err
	}
	return &persistentPort{f: f}, nil
}

// persistentPort is a non-tty character device whose reads retry on end of file.
type persistentPort struct{ f *os.File }

// portRetry is how long a read waits before asking a disconnected port again.
const portRetry = 20 * time.Millisecond

func (p *persistentPort) Read(b []byte) (int, error) {
	for {
		n, err := p.f.Read(b)
		if n > 0 || !errors.Is(err, io.EOF) && err != nil {
			return n, err
		}
		time.Sleep(portRetry)
	}
}

func (p *persistentPort) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p *persistentPort) Close() error                { return p.f.Close() }

func openSerial(path string, allowNonTTY bool) (f *os.File, isTTY bool, err error) {
	f, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0) //nolint:gosec // device chosen by the image
	if err != nil {
		return nil, false, err
	}
	var t syscall.Termios
	if err := ioctl(f.Fd(), syscall.TCGETS, unsafe.Pointer(&t)); err != nil { //nolint:gosec // ioctl argument
		// A virtio-serial port is a character device but not a tty: it has no
		// line settings and passes bytes untouched already.
		if allowNonTTY && errors.Is(err, syscall.ENOTTY) {
			return f, false, nil
		}
		_ = f.Close()
		return nil, false, fmt.Errorf("get termios on %s: %w", path, err)
	}
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8 | syscall.CLOCAL | syscall.CREAD
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
	if err := ioctl(f.Fd(), syscall.TCSETS, unsafe.Pointer(&t)); err != nil { //nolint:gosec // ioctl argument
		_ = f.Close()
		return nil, false, fmt.Errorf("set raw mode on %s: %w", path, err)
	}
	return f, true, nil
}

func ioctl(fd, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}
