package agent

import (
	"bytes"
	"encoding/hex"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// hyperVTTYS0 is the struct serial_struct that TIOCGSERIAL filled for ttyS0 in
// a Linux guest on Hyper-V (Debian kernel 6.12, amd64) before any switch. Its
// sysfs files read type 4 (16550A), port 0x3F8, irq 4, flags 0x11000040,
// xmit_fifo_size 16, close_delay 50 and closing_wait 3000, and its uartclk of
// 1843200 is the baud_base of 115200 here.
const hyperVTTYS0 = "0400000000000000f80300000400000040000011100000000000000000c201003200000000000000b80b000000000000000000000000000000000000000000000000000000000000"

// irqOffset is where irq sits in struct serial_struct: after type, line and
// port, three 4-byte ints.
const irqOffset = 12

// kernelUART stands in for the kernel's side of TIOCGSERIAL and TIOCSSERIAL on
// a UART. Like the kernel, it copies bytes into and out of the agent's struct.
type kernelUART struct {
	settings []byte   // what get fills in
	sent     [][]byte // the struct of each set, as the agent handed it over
	refuse   error    // what set answers
}

func (k *kernelUART) get(info *serialInfo) error {
	copy(rawSerialInfo(info), k.settings)
	return nil
}

func (k *kernelUART) set(info *serialInfo) error {
	k.sent = append(k.sent, bytes.Clone(rawSerialInfo(info)))
	return k.refuse
}

func rawSerialInfo(info *serialInfo) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(info)), unsafe.Sizeof(*info)) //nolint:gosec // the bytes the kernel reads and writes
}

func hyperVSettings(t *testing.T, irq byte) []byte {
	t.Helper()
	b, err := hex.DecodeString(hyperVTTYS0)
	if err != nil {
		t.Fatal(err)
	}
	b[irqOffset] = irq
	return b
}

// The fix for the soft lockups of a long copy on Hyper-V (decision 0072): the
// agent asks for IRQ 0 and hands back every other setting as the kernel gave
// it. A struct built afresh would reset the port's type and baud base, and the
// port would stop carrying the agent's bytes.
func TestSwitchToPollingAsksForIRQ0AndKeepsEveryOtherSetting(t *testing.T) {
	ttyS0 := hyperVSettings(t, 4)
	if size := int(unsafe.Sizeof(serialInfo{})); size != len(ttyS0) {
		t.Fatalf("serialInfo is %d bytes, the kernel's struct serial_struct is %d", size, len(ttyS0))
	}
	uart := &kernelUART{settings: ttyS0}
	var out strings.Builder
	switchToPolling("/dev/ttyS0", uart, &out)
	want := hyperVSettings(t, 0)
	if len(uart.sent) != 1 || !bytes.Equal(uart.sent[0], want) {
		t.Fatalf("TIOCSSERIAL got %x, want once %x", uart.sent, want)
	}
	if !strings.Contains(out.String(), "instead of taking IRQ 4") {
		t.Errorf("note %q does not name IRQ 4", out.String())
	}
}

// systemd starts the agent again after it exits (decision 0072), and the port
// is still polled from its last run. Switching it again would log a switch
// from IRQ 0 on every restart.
func TestSwitchToPollingLeavesAPolledPortAlone(t *testing.T) {
	uart := &kernelUART{settings: hyperVSettings(t, 0)}
	var out strings.Builder
	switchToPolling("/dev/ttyS0", uart, &out)
	if len(uart.sent) != 0 || out.Len() != 0 {
		t.Fatalf("TIOCSSERIAL got %x and the note read %q, want neither", uart.sent, out.String())
	}
}

// A guest that refuses the switch keeps the interrupt, and the agent says why
// in one line (decision 0072). The kernel answers EPERM to a caller without
// CAP_SYS_ADMIN.
func TestSwitchToPollingReportsARefusal(t *testing.T) {
	uart := &kernelUART{settings: hyperVSettings(t, 4), refuse: syscall.EPERM}
	var out strings.Builder
	switchToPolling("/dev/ttyS0", uart, &out)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "keeps IRQ 4") || !strings.Contains(lines[0], syscall.EPERM.Error()) {
		t.Fatalf("note %q, want one line that keeps IRQ 4 and names %q", out.String(), syscall.EPERM.Error())
	}
}
