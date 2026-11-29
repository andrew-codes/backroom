package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// shortDir is a temporary directory whose path is short enough for a unix socket.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

type call struct {
	Method, Path string
	Body         map[string]any
}

// fakeAPI is a stand-in for the Firecracker API socket.
type fakeAPI struct {
	mu    sync.Mutex
	calls []call
	// fail makes the request for a path answer with a fault.
	fail map[string]string
}

func (f *fakeAPI) serve(t *testing.T, sock string) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		data, _ := io.ReadAll(r.Body)
		if len(data) > 0 {
			_ = json.Unmarshal(data, &body)
		}
		f.mu.Lock()
		f.calls = append(f.calls, call{r.Method, r.URL.Path, body})
		msg, bad := f.fail[r.URL.Path]
		f.mu.Unlock()
		if bad {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"fault_message":"` + msg + `"}`))
			return
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"vm","state":"Not started"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func (f *fakeAPI) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Method == http.MethodPut {
			out = append(out, c.Path)
		}
	}
	return out
}

func (f *fakeAPI) body(path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Path == path && c.Method == http.MethodPut {
			return c.Body
		}
	}
	return nil
}

func TestBootConfiguresInOrderAndStarts(t *testing.T) {
	sock := filepath.Join(shortDir(t), "api.sock")
	api := &fakeAPI{}
	api.serve(t, sock)
	c := NewClient(sock)
	err := c.Boot(context.Background(), Config{
		Kernel: "/img/vmlinux", Initrd: "/img/initrd", BootArgs: "console=ttyS0",
		Disk: "/vm/disk.img", CPUs: 2, MemoryMiB: 512,
		Net:      &NetDevice{Tap: "bkfc0", MAC: "06:00:ac:10:00:02"},
		VsockUDS: "/vm/vsock.sock",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/machine-config", "/boot-source", "/drives/rootfs", "/network-interfaces/eth0", "/vsock", "/actions"}
	if got := api.paths(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls %v, want %v", got, want)
	}
	checks := map[string]map[string]any{
		"/machine-config":          {"vcpu_count": 2.0, "mem_size_mib": 512.0},
		"/boot-source":             {"kernel_image_path": "/img/vmlinux", "initrd_path": "/img/initrd", "boot_args": "console=ttyS0"},
		"/drives/rootfs":           {"drive_id": "rootfs", "path_on_host": "/vm/disk.img", "is_root_device": true, "is_read_only": false},
		"/network-interfaces/eth0": {"iface_id": "eth0", "host_dev_name": "bkfc0", "guest_mac": "06:00:ac:10:00:02"},
		"/vsock":                   {"guest_cid": 3.0, "uds_path": "/vm/vsock.sock"},
		"/actions":                 {"action_type": "InstanceStart"},
	}
	for path, want := range checks {
		got := api.body(path)
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s %s = %v, want %v", path, k, got[k], v)
			}
		}
	}
}

func TestBootWithoutDiskOrNetwork(t *testing.T) {
	sock := filepath.Join(shortDir(t), "api.sock")
	api := &fakeAPI{}
	api.serve(t, sock)
	if err := NewClient(sock).Boot(context.Background(), Config{Kernel: "k", CPUs: 1, MemoryMiB: 128, VsockUDS: "/v", VsockCID: 7}); err != nil {
		t.Fatal(err)
	}
	want := []string{"/machine-config", "/boot-source", "/vsock", "/actions"}
	if got := api.paths(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls %v, want %v", got, want)
	}
	if got := api.body("/vsock")["guest_cid"]; got != 7.0 {
		t.Errorf("cid = %v", got)
	}
	if got := api.body("/boot-source"); got["initrd_path"] != nil {
		t.Errorf("empty initrd was sent: %v", got)
	}
}

func TestBootNeedsAKernel(t *testing.T) {
	if err := NewClient("/nope").Boot(context.Background(), Config{}); err == nil || !strings.Contains(err.Error(), "no kernel") {
		t.Fatalf("err = %v", err)
	}
}

func TestBootReportsTheMonitorsFault(t *testing.T) {
	sock := filepath.Join(shortDir(t), "api.sock")
	api := &fakeAPI{fail: map[string]string{"/boot-source": "The kernel file cannot be opened"}}
	api.serve(t, sock)
	err := NewClient(sock).Boot(context.Background(), Config{Kernel: "k", CPUs: 1, MemoryMiB: 128, VsockUDS: "/v"})
	var ae *Error
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || ae.Path != "/boot-source" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "The kernel file cannot be opened") || !strings.Contains(err.Error(), "configure /boot-source") {
		t.Errorf("message = %v", err)
	}
	// The start action is never sent after a failed step.
	for _, p := range api.paths() {
		if p == "/actions" {
			t.Error("InstanceStart sent after a failure")
		}
	}
}

func TestErrorWithoutJSONBody(t *testing.T) {
	sock := filepath.Join(shortDir(t), "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	_, err = NewClient(sock).State(context.Background())
	var ae *Error
	if !errors.As(err, &ae) || ae.Message != "boom" {
		t.Fatalf("err = %v", err)
	}
}

func TestStateAndCtrlAltDel(t *testing.T) {
	sock := filepath.Join(shortDir(t), "api.sock")
	api := &fakeAPI{}
	api.serve(t, sock)
	c := NewClient(sock)
	st, err := c.State(context.Background())
	if err != nil || st.State != "Not started" {
		t.Fatalf("%+v, %v", st, err)
	}
	if err := c.CtrlAltDel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := api.body("/actions"); got["action_type"] != "SendCtrlAltDel" {
		t.Errorf("body = %v", got)
	}
}

func TestSetPaused(t *testing.T) {
	sock := filepath.Join(shortDir(t), "api.sock")
	api := &fakeAPI{fail: map[string]string{}}
	api.serve(t, sock)
	c := NewClient(sock)
	for paused, want := range map[bool]string{true: "Paused", false: "Resumed"} {
		if err := c.SetPaused(context.Background(), paused); err != nil {
			t.Fatal(err)
		}
		api.mu.Lock()
		last := api.calls[len(api.calls)-1]
		api.mu.Unlock()
		if last.Method != http.MethodPatch || last.Path != "/vm" || last.Body["state"] != want {
			t.Errorf("paused=%v sent %+v, want PATCH /vm state %s", paused, last, want)
		}
	}
	api.mu.Lock()
	api.fail["/vm"] = "not allowed"
	api.mu.Unlock()
	if err := c.SetPaused(context.Background(), true); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("monitor fault: %v", err)
	}
}

func TestWaitReady(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "api.sock")
	c := NewClient(sock)
	// The socket appears after a moment, as it does for a starting firecracker.
	go func() {
		time.Sleep(60 * time.Millisecond)
		(&fakeAPI{}).serve(t, sock)
	}()
	if err := c.WaitReady(context.Background(), 5*time.Second, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
}

func TestWaitReadyStopsWhenTheProcessDies(t *testing.T) {
	c := NewClient(filepath.Join(shortDir(t), "none.sock"))
	err := c.WaitReady(context.Background(), 5*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "exited before") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitReadyTimesOut(t *testing.T) {
	c := NewClient(filepath.Join(shortDir(t), "none.sock"))
	err := c.WaitReady(context.Background(), 50*time.Millisecond, nil)
	if err == nil || !strings.Contains(err.Error(), "not ready after") {
		t.Fatalf("err = %v", err)
	}
}

// fakeVsock is the monitor's side of the hybrid vsock: it answers CONNECT and
// then echoes the stream.
func fakeVsock(t *testing.T, sock string, reply func(line string) string) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 0, 64)
				one := make([]byte, 1)
				for {
					if _, err := c.Read(one); err != nil {
						return
					}
					if one[0] == '\n' {
						break
					}
					buf = append(buf, one[0])
				}
				ans := reply(string(buf))
				if ans == "" {
					return // like a guest that is not listening: close
				}
				_, _ = c.Write([]byte(ans))
				_, _ = io.Copy(c, c)
			}()
		}
	}()
}

func TestDialVsockHandshakeThenStream(t *testing.T) {
	sock := filepath.Join(shortDir(t), "v.sock")
	var asked string
	fakeVsock(t, sock, func(line string) string { asked = line; return "OK 1073741824\nhello-from-guest\n" })
	c, err := DialVsock(context.Background(), sock, AgentPort)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if asked != "CONNECT 1024" {
		t.Errorf("request = %q", asked)
	}
	// The bytes after the answer belong to the stream, not to the handshake.
	got := make([]byte, len("hello-from-guest\n"))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "hello-from-guest\n" {
		t.Fatalf("stream = %q, %v", got, err)
	}
}

func TestDialVsockErrors(t *testing.T) {
	dir := shortDir(t)
	if _, err := DialVsock(context.Background(), filepath.Join(dir, "none"), 1024); err == nil {
		t.Error("dial of a missing socket succeeded")
	}
	sock := filepath.Join(dir, "v.sock")
	fakeVsock(t, sock, func(string) string { return "" })
	if _, err := DialVsock(context.Background(), sock, 1024); err == nil || !strings.Contains(err.Error(), "not listening yet") {
		t.Errorf("closed: %v", err)
	}
	sock2 := filepath.Join(dir, "w.sock")
	fakeVsock(t, sock2, func(string) string { return "NOPE\n" })
	if _, err := DialVsock(context.Background(), sock2, 1024); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("refused: %v", err)
	}
}

func TestParseConnect(t *testing.T) {
	if p, err := ParseConnect("CONNECT 1024"); err != nil || p != 1024 {
		t.Errorf("%d, %v", p, err)
	}
	for _, bad := range []string{"", "HELLO 1", "CONNECT", "CONNECT x", "CONNECT 1 2"} {
		if _, err := ParseConnect(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestNetFor(t *testing.T) {
	n, err := NetFor(0)
	if err != nil {
		t.Fatal(err)
	}
	if n.HostIP.String() != "172.16.0.1" || n.GuestIP.String() != "172.16.0.2" || n.Tap != "bkfc0" || n.Subnet() != "172.16.0.0/30" {
		t.Errorf("%+v %s", n, n.Subnet())
	}
	if n.MAC != "06:00:ac:10:00:02" {
		t.Errorf("mac = %s", n.MAC)
	}
	if got := n.KernelIPArg(); got != "ip=172.16.0.2::172.16.0.1:255.255.255.252::eth0:off" {
		t.Errorf("ip arg = %s", got)
	}
	n, _ = NetFor(300) // 300*4 = 1200 = 4*256 + 176
	if n.HostIP.String() != "172.16.4.177" || n.GuestIP.String() != "172.16.4.178" || n.Subnet() != "172.16.4.176/30" {
		t.Errorf("%+v %s", n, n.Subnet())
	}
	last, err := NetFor(MaxNetIndex)
	if err != nil || last.GuestIP.String() != "172.16.255.254" {
		t.Errorf("%+v, %v", last, err)
	}
	if len(last.Tap) > 15 {
		t.Errorf("tap name %q is longer than IFNAMSIZ", last.Tap)
	}
	for _, bad := range []int{-1, MaxNetIndex + 1} {
		if _, err := NetFor(bad); err == nil {
			t.Errorf("index %d accepted", bad)
		}
	}
}

func TestNetSubnetsDoNotOverlap(t *testing.T) {
	seen := map[string]int{}
	for i := 0; i <= MaxNetIndex; i++ {
		n, _ := NetFor(i)
		for _, a := range []string{n.HostIP.String(), n.GuestIP.String()} {
			if j, dup := seen[a]; dup {
				t.Fatalf("%s used by %d and %d", a, j, i)
			}
			seen[a] = i
		}
	}
}

// recorder is a Runner that notes commands and can be told to fail some.
type recorder struct {
	mu   sync.Mutex
	cmds []string
	fail func(cmd string) error
}

func (r *recorder) Run(_ context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	r.mu.Lock()
	r.cmds = append(r.cmds, cmd)
	r.mu.Unlock()
	if r.fail != nil {
		return "", r.fail(cmd)
	}
	return "", nil
}

func (r *recorder) has(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.cmds {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

func TestTapsUpNAT(t *testing.T) {
	n, _ := NetFor(2) // 172.16.0.8/30
	r := &recorder{}
	fwd := filepath.Join(shortDir(t), "ip_forward")
	_ = os.WriteFile(fwd, []byte("0\n"), 0o600)
	taps := &Taps{Run: r, UID: 1000, IPForwardFile: fwd}
	warn, err := taps.Up(context.Background(), n, true)
	if err != nil || warn != "" {
		t.Fatalf("%q, %v", warn, err)
	}
	for _, want := range []string{
		"ip tuntap add dev bkfc2 mode tap user 1000",
		"ip addr add 172.16.0.9/30 dev bkfc2",
		"ip link set bkfc2 up",
		"sysctl -w net.ipv4.ip_forward=1",
		"iptables -t nat -A POSTROUTING -s 172.16.0.8/30 ! -o bkfc2 -j MASQUERADE",
		"iptables -t filter -I FORWARD -i bkfc2 -j ACCEPT",
		"iptables -t filter -I FORWARD -o bkfc2 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
	} {
		if !r.has(want) {
			t.Errorf("missing command %q in %v", want, r.cmds)
		}
	}
	// A stale rule is removed before the new one is added, so rules never stack.
	if !r.has("iptables -t nat -D POSTROUTING -s 172.16.0.8/30") {
		t.Errorf("no stale rule cleanup in %v", r.cmds)
	}
}

func TestTapsUpWithoutNATAddsNoRules(t *testing.T) {
	n, _ := NetFor(0)
	r := &recorder{}
	if warn, err := (&Taps{Run: r}).Up(context.Background(), n, false); err != nil || warn != "" {
		t.Fatalf("%q, %v", warn, err)
	}
	if r.has("iptables") || r.has("sysctl") {
		t.Errorf("commands: %v", r.cmds)
	}
}

func TestTapsForwardingAlreadyOnIsLeftAlone(t *testing.T) {
	n, _ := NetFor(0)
	r := &recorder{}
	fwd := filepath.Join(shortDir(t), "ip_forward")
	_ = os.WriteFile(fwd, []byte("1\n"), 0o600)
	if _, err := (&Taps{Run: r, IPForwardFile: fwd}).Up(context.Background(), n, true); err != nil {
		t.Fatal(err)
	}
	if r.has("sysctl") {
		t.Errorf("sysctl ran with forwarding already on: %v", r.cmds)
	}
}

func TestTapsMissingIptablesIsAWarning(t *testing.T) {
	n, _ := NetFor(0)
	r := &recorder{fail: func(cmd string) error {
		if strings.HasPrefix(cmd, "iptables") {
			return errors.New("iptables: not found")
		}
		return nil
	}}
	fwd := filepath.Join(shortDir(t), "ip_forward")
	_ = os.WriteFile(fwd, []byte("1\n"), 0o600)
	warn, err := (&Taps{Run: r, IPForwardFile: fwd}).Up(context.Background(), n, true)
	if err != nil || !strings.Contains(warn, "cannot reach beyond this host") {
		t.Fatalf("%q, %v", warn, err)
	}
}

func TestTapsForwardingFailureIsAWarning(t *testing.T) {
	n, _ := NetFor(0)
	r := &recorder{fail: func(cmd string) error {
		if strings.HasPrefix(cmd, "sysctl") {
			return errors.New("permission denied")
		}
		return nil
	}}
	fwd := filepath.Join(shortDir(t), "ip_forward")
	_ = os.WriteFile(fwd, []byte("0\n"), 0o600)
	warn, err := (&Taps{Run: r, IPForwardFile: fwd}).Up(context.Background(), n, true)
	if err != nil || !strings.Contains(warn, "permission denied") {
		t.Fatalf("%q, %v", warn, err)
	}
}

func TestTapsUpFailureTearsDown(t *testing.T) {
	n, _ := NetFor(0)
	r := &recorder{fail: func(cmd string) error {
		if strings.Contains(cmd, "tuntap add") {
			return errors.New("operation not permitted")
		}
		return nil
	}}
	_, err := (&Taps{Run: r}).Up(context.Background(), n, true)
	if err == nil || !strings.Contains(err.Error(), "set up tap bkfc0") {
		t.Fatalf("err = %v", err)
	}
	if !r.has("ip link del bkfc0") {
		t.Errorf("no cleanup in %v", r.cmds)
	}
}

func TestTapsDown(t *testing.T) {
	n, _ := NetFor(1)
	r := &recorder{}
	if err := (&Taps{Run: r}).Down(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"iptables -t nat -D POSTROUTING -s 172.16.0.4/30", "iptables -t filter -D FORWARD -i bkfc1", "ip link del bkfc1"} {
		if !r.has(want) {
			t.Errorf("missing %q in %v", want, r.cmds)
		}
	}
	// A tap that is already gone is not an error; any other failure is.
	gone := &recorder{fail: func(cmd string) error {
		if strings.HasPrefix(cmd, "ip link del") {
			return errors.New("Cannot find device \"bkfc1\"")
		}
		return nil
	}}
	if err := (&Taps{Run: gone}).Down(context.Background(), n); err != nil {
		t.Errorf("gone: %v", err)
	}
	bad := &recorder{fail: func(cmd string) error {
		if strings.HasPrefix(cmd, "ip link del") {
			return errors.New("operation not permitted")
		}
		return nil
	}}
	if err := (&Taps{Run: bad}).Down(context.Background(), n); err == nil {
		t.Error("a real failure was swallowed")
	}
}

func TestExecRunner(t *testing.T) {
	out, err := ExecRunner{}.Run(context.Background(), "echo", "hi")
	if err != nil || strings.TrimSpace(out) != "hi" {
		t.Fatalf("%q, %v", out, err)
	}
	_, err = ExecRunner{}.Run(context.Background(), "sh", "-c", "echo oops >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "oops") {
		t.Errorf("err = %v", err)
	}
	// With Sudo set the command goes through `sudo -n`; a missing sudo shows as an error naming it.
	if _, err := (ExecRunner{Sudo: true}).Run(context.Background(), "backroom-no-such-tool"); err == nil {
		t.Error("expected an error")
	}
}

func TestNewTaps(t *testing.T) {
	taps := NewTaps()
	if taps.Run == nil || taps.UID != os.Getuid() {
		t.Errorf("%+v", taps)
	}
	if r := taps.Run.(ExecRunner); r.Sudo != (os.Geteuid() != 0) {
		t.Errorf("sudo = %v for euid %d", r.Sudo, os.Geteuid())
	}
}
