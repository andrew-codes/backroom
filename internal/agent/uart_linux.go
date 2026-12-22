package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

// vmbusDir is where a Linux guest lists the devices on Hyper-V's VMBus. It
// exists only in a guest of Hyper-V, whose disk and network sit on that bus,
// so its driver is loaded before the root file system is mounted.
var vmbusDir = "/sys/bus/vmbus"

// noteOut receives the agent's one line about how it set up its UART.
var noteOut io.Writer = os.Stderr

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
//
// A tty that is no UART, such as a pseudo terminal, is left as it is. A
// failure is reported and the agent serves on the interrupt as before.
func pollHyperVUART(path string) {
	if _, err := os.Stat(vmbusDir); err != nil {
		return
	}
	f, err := openBlocking(path)
	if err != nil {
		return // openSerial reports it
	}
	defer func() { _ = f.Close() }()
	var info serialInfo
	if err := ioctl(f.Fd(), syscall.TIOCGSERIAL, unsafe.Pointer(&info)); err != nil { //nolint:gosec // ioctl argument
		if !errors.Is(err, syscall.ENOTTY) && !errors.Is(err, syscall.EINVAL) {
			_, _ = fmt.Fprintf(noteOut, "backroom-agent: %s: cannot read the UART's settings, so it keeps its interrupt: %v\n", path, err)
		}
		return
	}
	if info.irq == 0 {
		return
	}
	irq := info.irq
	info.irq = 0
	if err := ioctl(f.Fd(), syscall.TIOCSSERIAL, unsafe.Pointer(&info)); err != nil { //nolint:gosec // ioctl argument
		_, _ = fmt.Fprintf(noteOut, "backroom-agent: %s: cannot switch the UART to polling, so it keeps IRQ %d and a long copy can stall the guest: %v\n", path, irq, err)
		return
	}
	_, _ = fmt.Fprintf(noteOut, "backroom-agent: %s: polling the UART instead of taking IRQ %d (Hyper-V)\n", path, irq)
}
