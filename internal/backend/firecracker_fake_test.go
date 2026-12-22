//go:build linux || darwin

package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/comtest"
	"github.com/andrew-codes/backroom/internal/firecracker"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/portfwd"
	"github.com/andrew-codes/backroom/internal/remote"
)

// The tests of the firecracker driver run the real driver against a fake
// firecracker: this test binary, started again with BACKROOM_FAKE_FIRECRACKER
// set, which serves the Firecracker API on the socket it is given and, once
// told to start, the vsock unix socket with a real guest agent behind it. So a
// run covers the process, the HTTP calls and the agent channel for real; only
// the hypervisor is missing.

const (
	envFakeFC      = "BACKROOM_FAKE_FIRECRACKER"
	envFakePortfwd = "BACKROOM_TEST_PORTFWD"
	// envFakeRemoteChan makes this binary run the remote channel helper against
	// a fake hypervisor whose guest runs the real agent, behind a COM1 port when
	// the value is "com1".
	envFakeRemoteChan = "BACKROOM_TEST_REMOTECHAN"
	// Behaviours of the fake, set by the tests.
	envFakeFail    = "BACKROOM_FAKE_FC_FAIL"    // API path that answers 400
	envFakeNoAgent = "BACKROOM_FAKE_FC_NOAGENT" // never serve the vsock
	envFakeCrash   = "BACKROOM_FAKE_FC_CRASH"   // exit when told to start
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(envFakePortfwd) != "":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		if err := portfwd.RunHelper(ctx, os.Args[2:], os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "portfwd:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case os.Getenv(envFakeRemoteChan) == "silent":
		time.Sleep(time.Minute) // a helper that never reports ready
		os.Exit(0)
	case os.Getenv(envFakeRemoteChan) != "":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		err := runRemoteChannel(ctx, os.Args[2:], os.Stderr, func(_, name string) (remote.Host, error) {
			h := newFakeRemoteHost()
			h.guests[name] = &remote.Guest{Name: name, State: remote.StateRunning}
			if os.Getenv(envFakeRemoteChan) == "com1" {
				return &windowsGuest{fakeRemoteHost: h, com: comtest.New()}, nil
			}
			return h, nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "remotechan:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case os.Getenv(envFakeFC) != "":
		runFakeFirecracker(os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type fakeFCRequest struct {
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Body   map[string]any `json:"body,omitempty"`
}

func runFakeFirecracker(args []string) {
	var sock string
	for i, a := range args {
		if a == "--api-sock" && i+1 < len(args) {
			sock = args[i+1]
		}
	}
	if sock == "" {
		fmt.Fprintln(os.Stderr, "fake firecracker: no --api-sock")
		os.Exit(2)
	}
	fmt.Println("fake firecracker", strings.Join(args, " "))
	reqLog := filepath.Join(filepath.Dir(sock), "requests.jsonl")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var (
		mu     sync.Mutex
		uds    string
		paused bool
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		if r.Method == http.MethodPut || r.Method == http.MethodPatch {
			if f, err := os.OpenFile(reqLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				line, _ := json.Marshal(fakeFCRequest{r.Method, r.URL.Path, body})
				_, _ = f.Write(append(line, '\n'))
				_ = f.Close()
			}
		}
		if os.Getenv(envFakeFail) == r.URL.Path {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"fault_message":"injected fault"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet:
			mu.Lock()
			st := "Running"
			if paused {
				st = "Paused"
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"state":"` + st + `"}`))
			return
		case r.Method == http.MethodPatch && r.URL.Path == "/vm":
			mu.Lock()
			paused = body["state"] == "Paused"
			mu.Unlock()
		case r.URL.Path == "/vsock":
			mu.Lock()
			uds, _ = body["uds_path"].(string)
			mu.Unlock()
		case r.URL.Path == "/actions" && body["action_type"] == "SendCtrlAltDel":
			w.WriteHeader(http.StatusNoContent)
			go func() { time.Sleep(20 * time.Millisecond); os.Exit(0) }()
			return
		case r.URL.Path == "/actions" && body["action_type"] == "InstanceStart":
			if os.Getenv(envFakeCrash) != "" {
				fmt.Fprintln(os.Stderr, "Kernel panic - not syncing: fake")
				os.Exit(3)
			}
			mu.Lock()
			path := uds
			mu.Unlock()
			if os.Getenv(envFakeNoAgent) == "" {
				go serveFakeVsock(path)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	go func() { _ = http.Serve(ln, handler) }() //nolint:gosec // test server on a unix socket
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	<-term
}

// serveFakeVsock is the hybrid vsock of Firecracker with a real agent behind it.
func serveFakeVsock(path string) {
	ln, err := net.Listen("unix", path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	_ = agent.ServeAccepted(context.Background(), connectAcceptor{ln})
}

type connectAcceptor struct{ net.Listener }

func (a connectAcceptor) Accept() (io.ReadWriteCloser, error) {
	for {
		c, err := a.Listener.Accept()
		if err != nil {
			return nil, err
		}
		line := make([]byte, 0, 32)
		one := make([]byte, 1)
		for {
			if _, err := c.Read(one); err != nil || one[0] == '\n' {
				break
			}
			line = append(line, one[0])
		}
		port, err := firecracker.ParseConnect(string(line))
		if err != nil || port != firecracker.AgentPort {
			_ = c.Close()
			continue
		}
		_, _ = fmt.Fprintf(c, "OK %d\n", 1073741824)
		return c, nil
	}
}

// fakeFCRequests returns the PUTs the fake firecracker of the VM in dir received.
func fakeFCRequests(t *testing.T, dir string) []fakeFCRequest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "requests.jsonl")) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	var out []fakeFCRequest
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r fakeFCRequest
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func fakeFCBody(t *testing.T, dir, path string) map[string]any {
	t.Helper()
	var last map[string]any
	for _, r := range fakeFCRequests(t, dir) {
		if r.Path == path {
			last = r.Body
		}
	}
	return last
}

// imageManifestForTest builds a manifest for the boot argument tests.
type imageManifestForTest struct{ Arch, Cmdline string }

func (m *imageManifestForTest) manifest() *image.Manifest {
	return &image.Manifest{Schema: 1, Arch: m.Arch, Cmdline: m.Cmdline}
}
