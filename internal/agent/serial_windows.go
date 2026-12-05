package agent

import (
	"errors"
	"io"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// OpenSerial opens a serial port such as \\.\COM1 or the virtio-serial port
// \\.\Global\org.backroom.agent.0. Hyper-V exposes the guest's COM1 to the
// host as a named pipe, and a virtual port carries bytes untouched, so no line
// settings are needed.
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
	if tracing() {
		tracef("serial %s: opened, %s", path, describeComm(h))
		go p.probe(probeEvery)
	}
	return p, nil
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
	n, err := p.transfer(b, false)
	if n == 0 && err == nil {
		return 0, io.EOF
	}
	return n, err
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
