package vzhost

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

func tcpPort(t *testing.T, l net.Listener) int { t.Helper(); return l.Addr().(*net.TCPAddr).Port }

// writeSpec rewrites vm.json in dir with sp, keeping the identity fields.
func writeSpec(t *testing.T, dir string, sp vzstore.Spec) {
	t.Helper()
	sp.ID, sp.Name, sp.CPUs = "v", "v", 2
	if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.SpecFile), sp); err != nil {
		t.Fatal(err)
	}
}

func TestRunForwardsPortsToTheLeasedGuest(t *testing.T) {
	guest, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guest.Close() }()
	go func() {
		for {
			c, err := guest.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("from guest"))
			_ = c.Close()
		}
	}()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := tcpPort(t, free)
	_ = free.Close()

	dir := vmDir(t)
	const mac = "02:00:00:aa:bb:cc"
	writeSpec(t, dir, vzstore.Spec{MAC: mac, Ports: []vzstore.Forward{{Host: host, Guest: tcpPort(t, guest)}}})
	leases := filepath.Join(t.TempDir(), "leases")
	// No lease yet: the guest has not asked for an address.
	if err := os.WriteFile(leases, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _, sig, _ := testEnv()
	env.LeaseFile = leases
	fw := &fakeFW{loopWait: true}
	done := make(chan int)
	go func() { done <- Main(fw, env, []string{"run", "--dir", dir}) }()
	fw.waitMachine(t)

	read := func() (string, error) {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host))
		if err != nil {
			return "", err
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b, err := io.ReadAll(c)
		return string(b), err
	}
	if got, _ := read(); got != "" {
		t.Errorf("without a lease the connection must close empty, got %q", got)
	}
	lease := "{\n\tip_address=127.0.0.1\n\thw_address=1,2:0:0:aa:bb:cc\n\tlease=0x1\n}\n"
	if err := os.WriteFile(leases, []byte(lease), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := read(); err != nil || got != "from guest" {
		t.Fatalf("forwarded read = %q, %v", got, err)
	}
	sig <- os.Interrupt
	<-done
	// The listener goes with the VM.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(host)); err != nil {
			return
		} else {
			_ = c.Close()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the forwarded port stayed open after the VM stopped")
}

func TestRunRefusesPortsItCannotServe(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	dir := vmDir(t)
	writeSpec(t, dir, vzstore.Spec{Ports: []vzstore.Forward{{Host: 18080, Guest: 80}}})
	if c := Main(&fakeFW{}, env, []string{"run", "--dir", dir}); c != 1 || !strings.Contains(errb.String(), "MAC address") {
		t.Errorf("no mac: %d %q", c, errb.String())
	}
	errb.Reset()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	writeSpec(t, dir, vzstore.Spec{MAC: "02:00:00:00:00:01", Ports: []vzstore.Forward{{Host: tcpPort(t, busy), Guest: 80}}})
	if c := Main(&fakeFW{}, env, []string{"run", "--dir", dir}); c != 1 || !strings.Contains(errb.String(), "guest port 80") {
		t.Errorf("busy port: %d %q", c, errb.String())
	}
	// The failed start left no sockets behind to block the next one.
	if _, err := os.Stat(filepath.Join(dir, vzstore.SockFile)); err == nil {
		t.Error("control socket left behind")
	}
}
