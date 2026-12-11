package agent

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This file is the diagnostics of the serial port wrapper. Nothing in it
// changes how bytes move; it only reports, through the trace Serve shares (see
// SetTrace), what the port is configured as and how its reads and writes end.
//
// OpenSerial sets the line and the read timeouts of a real COM port itself
// (configureComm). Before it did, the agent ran with whatever the serial driver
// defaults to: 1200 baud, 7 data bits and read timeouts all zero, and a
// ReadFile on a real COM port with those does not complete until its whole
// buffer (4096 bytes for Serve's reader) is full, which left a short request
// unread in the driver's queue. describeComm records the configuration and
// probe records that symptom, so a log shows whether it is back.

const (
	// portTraceFirst is how many completed reads and writes of a port are traced
	// one by one. After that only the ones that failed, returned nothing or took
	// a second are, which keeps a busy agent's log short.
	portTraceFirst = 40
	// probeRepeat is how often an unchanged stuck state is traced again.
	probeRepeat = time.Minute
)

// probeEvery is how often a pending operation is looked at, and how long one
// must have been pending to be reported. A variable so a test can shorten it.
var probeEvery = 5 * time.Second

// portStats are the counters behind the trace; port.mu guards them.
type portStats struct {
	ops                   int // reads and writes completed
	reads, writes         int
	readBytes, wroteBytes int
	pend                  [2]pendingOp // indexed by direction: 0 read, 1 write
}

// pendingOp is what is in flight in one direction.
type pendingOp struct {
	n     int       // operations in flight
	since time.Time // when the first of them began
	want  int       // its buffer size
}

func direction(write bool) int {
	if write {
		return 1
	}
	return 0
}

func directionName(write bool) string {
	if write {
		return "write"
	}
	return "read"
}

// began records an operation of want bytes that is about to be issued.
func (p *port) began(write bool, want int, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	op := &p.stats.pend[direction(write)]
	if op.n == 0 {
		op.since, op.want = now, want
	}
	op.n++
}

// finished records a completed operation and traces it when it is one of the
// first few, failed, moved nothing or was slow. err is the raw error, before
// the mapping that turns an aborted operation into io.ErrClosedPipe, so the
// trace shows what Windows said.
func (p *port) finished(write bool, want, got int, err error, took time.Duration) {
	p.mu.Lock()
	st := &p.stats
	st.pend[direction(write)].n--
	st.ops++
	if write {
		st.writes++
		st.wroteBytes += got
	} else {
		st.reads++
		st.readBytes += got
	}
	first := st.ops <= portTraceFirst
	closed := p.closed
	p.mu.Unlock()

	if first || err != nil || got == 0 || took >= slowWrite {
		tracef("serial %s: %s want=%dB got=%dB took=%s err=%v closing=%t",
			p.name, directionName(write), want, got, took.Round(time.Millisecond), err, closed)
	}
}

// probe looks at the port while an operation stays pending and traces what
// the driver says about it, which no completed operation can: the bytes in its
// receive queue while a Read has not returned, the bytes in its send queue and
// the flow control holds while a Write has not. It also reports and clears
// the comm errors the driver latched. It ends when the port closes, or the
// first time the handle turns out not to be a comm port.
func (p *port) probe(every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	var lastQueue [2]uint32
	var lastTrace [2]time.Time
	for {
		select {
		case <-p.done:
			return
		case <-tick.C:
		}
		for _, write := range []bool{false, true} {
			p.mu.Lock()
			op := p.stats.pend[direction(write)]
			p.mu.Unlock()
			if op.n == 0 || time.Since(op.since) < every {
				continue
			}
			// begin keeps Close from releasing the handle during the call.
			if !p.begin() {
				return
			}
			var errs uint32
			var stat windows.ComStat
			err := windows.ClearCommError(p.h, &errs, &stat)
			p.inflight.Done()
			if err != nil {
				tracef("serial %s: probe stops, ClearCommError: %v", p.name, err)
				return
			}
			if errs != 0 {
				tracef("serial %s: the driver latched comm errors %s (cleared)", p.name, commErrors(errs))
			}
			queue, what := stat.CBInQue, "bytes wait in the receive queue"
			if write {
				queue, what = stat.CBOutQue, "bytes wait in the send queue"
			}
			dir := direction(write)
			// A read pending with an empty queue is an idle port, not a symptom.
			if !write && queue == 0 {
				continue
			}
			if queue == lastQueue[dir] && time.Since(lastTrace[dir]) < probeRepeat {
				continue
			}
			lastQueue[dir], lastTrace[dir] = queue, time.Now()
			tracef("serial %s: STUCK %s of %dB has been pending for %s while %d %s (holds: %s)",
				p.name, directionName(write), op.want, time.Since(op.since).Round(time.Second), queue, what, commHolds(stat.Flags))
		}
	}
}

// DCB and COMSTAT bit fields (winbase.h), and the modem status lines.
const (
	dcbBinary       = 1 << 0
	dcbOutxCtsFlow  = 1 << 2
	dcbOutxDsrFlow  = 1 << 3
	dcbDsrSensitive = 1 << 6
	dcbOutX         = 1 << 8
	dcbInX          = 1 << 9
	dcbErrorChar    = 1 << 10
	dcbAbortOnError = 1 << 14
	dcbDtrShift     = 4  // two bits: 0 disable, 1 enable, 2 handshake
	dcbRtsShift     = 12 // two bits: 0 disable, 1 enable, 2 handshake, 3 toggle
	dcbDtrMask      = 3 << dcbDtrShift
	dcbRtsMask      = 3 << dcbRtsShift
	dcbDtrEnable    = 1 << dcbDtrShift
	dcbRtsEnable    = 1 << dcbRtsShift
	statCtsHold     = 1 << 0
	statDsrHold     = 1 << 1
	statRlsdHold    = 1 << 2
	statXoffHold    = 1 << 3
	modemCts        = 0x10
	modemDsr        = 0x20
	modemRing       = 0x40
	modemRlsd       = 0x80
)

// describeComm reports the line settings, timeouts and modem lines the port
// came up with, or that the handle is no comm port at all (a named pipe, or a
// virtio-serial port, which have none of them).
func describeComm(h windows.Handle) string {
	dcb := windows.DCB{DCBlength: uint32(unsafe.Sizeof(windows.DCB{}))}
	if err := windows.GetCommState(h, &dcb); err != nil {
		return fmt.Sprintf("not a comm port (GetCommState: %v)", err)
	}
	var b strings.Builder
	f := dcb.Flags
	fmt.Fprintf(&b, "baud=%d bits=%d parity=%d stop=%d flags=%#x (ctsFlow=%t dsrFlow=%t dsrSensitive=%t outX=%t inX=%t dtr=%d rts=%d abortOnError=%t)",
		dcb.BaudRate, dcb.ByteSize, dcb.Parity, dcb.StopBits, f,
		f&dcbOutxCtsFlow != 0, f&dcbOutxDsrFlow != 0, f&dcbDsrSensitive != 0, f&dcbOutX != 0, f&dcbInX != 0,
		(f>>dcbDtrShift)&3, (f>>dcbRtsShift)&3, f&dcbAbortOnError != 0)

	var to windows.CommTimeouts
	if err := windows.GetCommTimeouts(h, &to); err != nil {
		fmt.Fprintf(&b, "; GetCommTimeouts: %v", err)
	} else {
		fmt.Fprintf(&b, "; timeouts readInterval=%d readMultiplier=%d readConstant=%d writeMultiplier=%d writeConstant=%d",
			to.ReadIntervalTimeout, to.ReadTotalTimeoutMultiplier, to.ReadTotalTimeoutConstant,
			to.WriteTotalTimeoutMultiplier, to.WriteTotalTimeoutConstant)
	}

	var modem uint32
	if err := windows.GetCommModemStatus(h, &modem); err != nil {
		fmt.Fprintf(&b, "; GetCommModemStatus: %v", err)
	} else {
		fmt.Fprintf(&b, "; modem=%#x (cts=%t dsr=%t ring=%t rlsd=%t)", modem,
			modem&modemCts != 0, modem&modemDsr != 0, modem&modemRing != 0, modem&modemRlsd != 0)
	}
	return b.String()
}

// commErrors names the bits of the error mask ClearCommError returns.
func commErrors(mask uint32) string {
	names := []struct {
		bit  uint32
		name string
	}{
		{0x1, "RXOVER"}, {0x2, "OVERRUN"}, {0x4, "RXPARITY"}, {0x8, "FRAME"},
		{0x10, "BREAK"}, {0x100, "TXFULL"}, {0x8000, "MODE"},
	}
	var parts []string
	for _, n := range names {
		if mask&n.bit != 0 {
			parts = append(parts, n.name)
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%#x", mask)
	}
	return fmt.Sprintf("%#x (%s)", mask, strings.Join(parts, "|"))
}

// commHolds names the flow control holds a COMSTAT reports.
func commHolds(flags uint32) string {
	var parts []string
	for _, h := range []struct {
		bit  uint32
		name string
	}{{statCtsHold, "cts"}, {statDsrHold, "dsr"}, {statRlsdHold, "rlsd"}, {statXoffHold, "xoff"}} {
		if flags&h.bit != 0 {
			parts = append(parts, h.name)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}
