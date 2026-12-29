package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andrew-codes/backroom/internal/comtest"
)

// Intent: `up` on vmware reaches the guest whenever it starts to read its serial
// port, and the port takes the next command after it. That holds only while `up`
// never leaves VMware with bytes no guest has read (decision 0087), so this
// covers a guest that starts at every half second of the 10 minutes a Windows
// guest may take, and a few far later. In front of it the firmware reads the
// port for no, some or all of that time. VMware notices a client that left
// unseen later, or never.
func TestHeldWaitReachesAVMwareGuestWheneverItStartsReading(t *testing.T) {
	starts := []time.Duration{30 * time.Minute, time.Hour, 24 * time.Hour}
	for at := time.Duration(0); at <= 10*time.Minute; at += 500 * time.Millisecond {
		starts = append(starts, at)
	}
	for _, at := range starts {
		for _, firmware := range []time.Duration{0, at / 2, at} {
			for _, recovers := range []bool{true, false} {
				synctest.Test(t, func(t *testing.T) { heldWait(t, at, firmware, recovers) })
			}
		}
	}
}

func heldWait(t *testing.T, at, firmware time.Duration, recovers bool) {
	port := comtest.NewVMware()
	port.Recovers = recovers
	defer port.PowerOff()
	time.AfterFunc(firmware, port.FirmwareDone)
	time.AfterFunc(at, func() {
		if n := port.Waiting(); n > COMLineMax {
			t.Errorf("guest at %s: %d bytes wait in its port, and a Windows guest takes %d at once", at, n, COMLineMax)
		}
		_ = Serve(context.Background(), port.Open())
	})

	c := Client{Dial: port.Dial, Redial: true, Hold: true}
	start := time.Now()
	if err := c.WaitReady(t.Context(), 48*time.Hour); err != nil {
		t.Errorf("guest at %s, firmware until %s, recovers %t: %v", at, firmware, recovers, err)
		return
	}
	// A ping waits for the next 2 second tick after a tenth of the whole wait,
	// so ready <= at + ready/10 + 2 s.
	if ready, limit := time.Since(start), (at+2*time.Second)*10/9; ready > limit {
		t.Errorf("guest at %s, firmware until %s: ready after %s, want at most %s", at, firmware, ready, limit)
	}
	if port.Dials() != 1 || port.Stranded() != 0 {
		t.Errorf("guest at %s, firmware until %s: %d connections left %d bytes unread, want 1 and none", at, firmware, port.Dials(), port.Stranded())
	}
	if err := c.Ping(t.Context()); err != nil {
		t.Errorf("guest at %s, firmware until %s, recovers %t: the next command: %v", at, firmware, recovers, err)
	}
}

// Intent: `up` ends when its time is over, also while the port takes nothing at
// all, as a pipe does once its buffer is full.
func TestWaitReadyEndsOnTimeWhileThePortTakesNothing(t *testing.T) {
	for _, hold := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			c := Client{Redial: true, Hold: hold, Dial: func(context.Context) (io.ReadWriteCloser, error) {
				host, _ := net.Pipe()
				return host, nil
			}}
			start := time.Now()
			err := c.WaitReady(t.Context(), time.Minute)
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "not ready after 1m0s") || took > time.Minute+time.Second {
				t.Errorf("hold %t: err %v after %s, want not ready after 1m0s", hold, err, took)
			}
		})
	}
}
