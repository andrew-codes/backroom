package agent

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// OpenSerial opens a serial port such as \\.\COM1 or the virtio-serial port
// \\.\Global\org.backroom.agent.0. Hyper-V exposes the guest's COM1 to the
// host as a named pipe, and a virtual port carries bytes untouched, so no line
// settings are needed there.
//
// A real COM port (QEMU's, Proxmox's and Hyper-V's COM1 are all one to the
// guest) is a different matter: serial.sys starts with no read timeouts at all,
// and a ReadFile with all three read timeouts at zero does not complete until
// its whole buffer is full, so a short request line is never delivered and the
// agent never answers. configureComm sets the line and the timeouts. A handle
// that is not a comm device (the virtio-serial port, a pipe) is left alone.
//
// The handle is opened for overlapped I/O. Opened synchronously (what
// os.OpenFile does), Windows holds the file object's lock for the whole of a
// ReadFile, so the read the request loop always has pending blocks every
// WriteFile on the same handle: a response is only written once the host sends
// another request. A ping that wins the race against the next read still
// answers, which made `up` look healthy, but an exec whose answer comes later
// never returned.
func OpenSerial(path string) (io.ReadWriteCloser, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, &pathError{op: "open", path: path, err: err}
	}
	p := &port{h: h, name: path, done: make(chan struct{})}
	comm, err := configureComm(h)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, &pathError{op: "configure", path: path, err: err}
	}
	p.comm = comm
	if tracing() {
		tracef("serial %s: opened, %s", path, describeComm(h))
		go p.probe(probeEvery)
	}
	return p, nil
}

// commLineFlags are the DCB flag bits the agent clears: hardware and software
// flow control, DSR sensitivity, error replacement and abort-on-error. The
// agent's channel is a bare byte stream.
const commLineFlags = dcbOutxCtsFlow | dcbOutxDsrFlow | dcbDsrSensitive | dcbOutX | dcbInX | dcbErrorChar | dcbAbortOnError

// commBaud is the line speed set on a real COM port. Virtual UARTs ignore it;
// it only has to be one both ends accept, and it must not be Windows' default
// of 1200 baud with 7 data bits.
const commBaud = 115200

// commReadTimeouts makes ReadFile return as soon as at least one byte is
// available (an interval of MAXDWORD with a multiplier of MAXDWORD and a
// constant is the documented "return what is there, wait for the first byte"
// combination). The constant is the longest wait for that first byte; a read
// that times out returns no bytes, and Read tries again.
func commReadTimeouts() windows.CommTimeouts {
	return windows.CommTimeouts{
		ReadIntervalTimeout:         math.MaxUint32,
		ReadTotalTimeoutMultiplier:  math.MaxUint32,
		ReadTotalTimeoutConstant:    commReadWait,
		WriteTotalTimeoutMultiplier: 0,
		WriteTotalTimeoutConstant:   0,
	}
}

// commReadWait is how long one read waits for a first byte, in milliseconds. It
// is long so that an idle agent wakes (and traces) rarely.
const commReadWait = 60000

// commLine returns dcb with the agent's line settings: 115200 baud, 8 data
// bits, no parity, one stop bit, binary mode, DTR and RTS on, no flow control.
func commLine(dcb windows.DCB) windows.DCB {
	dcb.BaudRate = commBaud
	dcb.ByteSize = 8
	dcb.Parity = windows.NOPARITY
	dcb.StopBits = windows.ONESTOPBIT
	dcb.Flags &^= commLineFlags | dcbDtrMask | dcbRtsMask
	dcb.Flags |= dcbBinary | dcbDtrEnable | dcbRtsEnable
	return dcb
}

// commCalls are the three comm calls setupComm makes, so the logic can run
// without a COM device.
type commCalls struct {
	getState    func(*windows.DCB) error
	setState    func(*windows.DCB) error
	setTimeouts func(*windows.CommTimeouts) error
}

// configureComm binds the real comm calls for h and runs setupComm.
func configureComm(h windows.Handle) (bool, error) {
	return setupComm(commCalls{
		getState:    func(d *windows.DCB) error { return windows.GetCommState(h, d) },
		setState:    func(d *windows.DCB) error { return windows.SetCommState(h, d) },
		setTimeouts: func(t *windows.CommTimeouts) error { return windows.SetCommTimeouts(h, t) },
	})
}

// setupComm sets the line and the read timeouts when the handle is a COM
// port, and reports whether it is one. A handle that is not a comm device
// (getState fails) is not touched.
func setupComm(c commCalls) (bool, error) {
	dcb := windows.DCB{DCBlength: uint32(unsafe.Sizeof(windows.DCB{}))}
	if err := c.getState(&dcb); err != nil {
		return false, nil //nolint:nilerr // not a comm device: a pipe or a virtio-serial port
	}
	dcb = commLine(dcb)
	if err := c.setState(&dcb); err != nil {
		return true, fmt.Errorf("SetCommState: %w", err)
	}
	to := commReadTimeouts()
	if err := c.setTimeouts(&to); err != nil {
		return true, fmt.Errorf("SetCommTimeouts: %w", err)
	}
	return true, nil
}

type pathError struct {
	op, path string
	err      error
}

func (e *pathError) Error() string { return e.op + " " + e.path + ": " + e.err.Error() }
func (e *pathError) Unwrap() error { return e.err }

// port is a handle opened for overlapped I/O. Reads and writes may be in
// flight at the same time, which is the point.
type port struct {
	h    windows.Handle
	name string
	done chan struct{} // closed by Close; ends the probe
	comm bool          // a real COM port: a read can complete empty when its timeout passes

	mu       sync.Mutex
	closed   bool
	inflight sync.WaitGroup

	// What the trace reports (see serial_trace_windows.go); guarded by mu.
	stats portStats
}

// begin registers one operation; it fails once the port is closed.
func (p *port) begin() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.inflight.Add(1)
	return true
}

// transfer runs one overlapped ReadFile or WriteFile and waits for it.
func (p *port) transfer(b []byte, write bool) (int, error) {
	if !p.begin() {
		return 0, io.ErrClosedPipe
	}
	defer p.inflight.Done()

	start := time.Now()
	p.began(write, len(b), start)
	n, err := p.overlapped(b, write)
	p.finished(write, len(b), int(n), err, time.Since(start))
	if err != nil {
		if p.isClosed() || errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
			return int(n), io.ErrClosedPipe
		}
		if !write && (errors.Is(err, windows.ERROR_HANDLE_EOF) || errors.Is(err, windows.ERROR_BROKEN_PIPE)) {
			return int(n), io.EOF
		}
		return int(n), err
	}
	return int(n), nil
}

// overlapped is the raw ReadFile or WriteFile and the wait for its completion.
func (p *port) overlapped(b []byte, write bool) (uint32, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = windows.CloseHandle(ev) }()
	ov := windows.Overlapped{HEvent: ev}
	var n uint32
	if write {
		err = windows.WriteFile(p.h, b, &n, &ov)
	} else {
		err = windows.ReadFile(p.h, b, &n, &ov)
	}
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		err = windows.GetOverlappedResult(p.h, &ov, &n, true)
	}
	return n, err
}

func (p *port) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// Read reads what the host sent. A read that completes with no bytes means the
// host closed its end; it reports io.EOF, as a file does.
func (p *port) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	for {
		n, err := p.transfer(b, false)
		if n == 0 && err == nil {
			if p.comm && !p.isClosed() {
				continue // the read timeout passed with nothing to read: the host is only quiet
			}
			return 0, io.EOF
		}
		return n, err
	}
}

// Write sends all of b to the host.
func (p *port) Write(b []byte) (int, error) {
	total := 0
	for len(b) > 0 {
		n, err := p.transfer(b, true)
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		b = b[n:]
	}
	return total, nil
}

// Close cancels the I/O in flight, which ends a blocked Read, and releases the
// handle once every operation has returned.
func (p *port) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.done)
	st := p.stats
	p.mu.Unlock()
	tracef("serial %s: closing, reads=%d/%dB writes=%d/%dB", p.name, st.reads, st.readBytes, st.writes, st.wroteBytes)
	// An operation that registered before closed was set may not have issued
	// its I/O yet, so one cancel can miss it; repeat until all have returned.
	drained := make(chan struct{})
	go func() {
		p.inflight.Wait()
		close(drained)
	}()
	for {
		_ = windows.CancelIoEx(p.h, nil)
		select {
		case <-drained:
			return windows.CloseHandle(p.h)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
