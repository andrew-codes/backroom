package agent

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

// vmbusDir is where a Linux guest lists the devices on Hyper-V's VMBus. It
// exists only in a guest of Hyper-V, whose disk and network sit on that bus,
// so its driver is loaded before the root file system is mounted.
const vmbusDir = "/sys/bus/vmbus"

// serialInfo is struct serial_struct of <linux/serial.h>, which TIOCGSERIAL
// fills and TIOCSSERIAL reads. uintptr stands for its pointer and unsigned
// long fields, so the layout is the kernel's on 32 and 64 bit. The blank
// fields hand back to the kernel what it filled in. Never copy a serialInfo:
// a copy need not keep its blank fields.
type serialInfo struct {
	_   int32  // type
	_   int32  // line
	_   uint32 // port
	irq int32
	_   int32   // flags
	_   int32   // xmit_fifo_size
	_   int32   // custom_divisor
	_   int32   // baud_base
	_   uint16  // close_delay
	_   int8    // io_type
	_   int8    // reserved_char
	_   int32   // hub6
	_   uint16  // closing_wait
	_   uint16  // closing_wait2
	_   uintptr // iomem_base
	_   uint16  // iomem_reg_shift
	_   uint32  // port_high
	_   uintptr // iomap_base
}

// pollHyperVUART has the kernel poll the agent's UART instead of taking its
// interrupt when the guest runs on Hyper-V (decision 0072). Every access to a
// register of Hyper-V's COM1 takes 1 to 3 ms, and the 8250 driver's interrupt
// handler sends and receives in up to 512 passes with interrupts off, so a
// long copy held one CPU for tens of seconds at a time: soft lockups, RCU
// stalls and an agent that did not run. Polled, the driver moves at most 16
// bytes out and 256 in per timer tick and lets the CPU go in between.
//
// It must run before the agent opens the port to serve. The kernel changes a
// UART's IRQ only for its sole user, and it shuts the port down and starts it
// again to do so, which leaves every descriptor open on it failing with EIO
// until the port is opened afresh. So the change goes through a descriptor of
// its own, closed right after.
func pollHyperVUART(path string) {
	if _, err := os.Stat(vmbusDir); err != nil {
		return
	}
	f, err := openBlocking(path)
	if err != nil {
		return // openSerial reports it
	}
	defer func() { _ = f.Close() }()
	switchToPolling(path, uartFile{f}, os.Stderr)
}

// uartSettings reads and writes a UART's settings, as TIOCGSERIAL and
// TIOCSSERIAL do.
type uartSettings interface {
	get(info *serialInfo) error
	set(info *serialInfo) error
}

type uartFile struct{ f *os.File }

func (u uartFile) get(info *serialInfo) error {
	return ioctl(u.f.Fd(), syscall.TIOCGSERIAL, unsafe.Pointer(info)) //nolint:gosec // ioctl argument
}

func (u uartFile) set(info *serialInfo) error {
	return ioctl(u.f.Fd(), syscall.TIOCSSERIAL, unsafe.Pointer(info)) //nolint:gosec // ioctl argument
}

// switchToPolling sets the UART's IRQ to 0 and hands back every other setting
// as the kernel gave it. A port already polled, such as one an agent before a
// restart switched, is left as it is. A tty whose settings cannot be read,
// such as a pseudo terminal, is left as it is too. A refused switch is
// reported in one line to out, and the agent serves on the interrupt as
// before.
func switchToPolling(path string, uart uartSettings, out io.Writer) {
	var info serialInfo
	if err := uart.get(&info); err != nil || info.irq == 0 {
		return
	}
	irq := info.irq
	info.irq = 0
	if err := uart.set(&info); err != nil {
		_, _ = fmt.Fprintf(out, "backroom-agent: %s: cannot switch the UART to polling, so it keeps IRQ %d and a long copy can stall the guest: %v\n", path, irq, err)
		return
	}
	_, _ = fmt.Fprintf(out, "backroom-agent: %s: polling the UART instead of taking IRQ %d (Hyper-V)\n", path, irq)
}
