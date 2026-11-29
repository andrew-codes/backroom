// Package firecracker is the host side of the Firecracker microVM monitor: its
// HTTP API on a unix socket, the vsock channel to the guest agent, and the tap
// networking a guest needs. It never starts a process or touches a real
// network by itself, so the unit tests run on any OS against a fake API server.
//
// The types are named for what a microVM monitor does, not for Firecracker,
// so Cloud Hypervisor (which has the same shape: a REST API on a unix socket,
// virtio-mmio or PCI devices, a hybrid vsock unix socket) can follow with its
// own client behind the same Config.
package firecracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Config is everything the monitor needs to boot one guest.
type Config struct {
	// Kernel is an uncompressed kernel: a vmlinux ELF on amd64, an Image on
	// arm64. Firecracker has no firmware, so it cannot boot from a disk alone.
	Kernel string
	// Initrd is an optional initramfs.
	Initrd string
	// BootArgs is the kernel command line.
	BootArgs string
	// Disk is the root block device, a raw image; empty boots from the
	// initramfs alone.
	Disk string
	CPUs int
	// MemoryMiB is the guest RAM.
	MemoryMiB uint64
	// Net is the guest's network interface; nil gives the guest none.
	Net *NetDevice
	// VsockUDS is the unix socket the monitor exposes for the guest's vsock;
	// DialVsock connects through it.
	VsockUDS string
	// VsockCID is the guest's context id, at least 3.
	VsockCID uint32
}

// NetDevice is a virtio-net device backed by a host tap.
type NetDevice struct {
	Tap string
	MAC string
}

// Client talks to one Firecracker process over its API socket.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient returns a client for the API socket at path.
func NewClient(socket string) *Client {
	return &Client{
		socket: socket,
		http: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		}},
	}
}

// Error is an API error: the HTTP status and the monitor's own message.
type Error struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *Error) Error() string {
	return fmt.Sprintf("firecracker api: %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://firecracker"+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req) //nolint:gosec // the URL is a fixed host over a unix socket
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var fault struct {
			Message string `json:"fault_message"`
		}
		msg := strings.TrimSpace(string(data))
		if json.Unmarshal(data, &fault) == nil && fault.Message != "" {
			msg = fault.Message
		}
		return &Error{Method: method, Path: path, Status: resp.StatusCode, Message: msg}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Wire shapes of the Firecracker API; only the fields backroom sets.
type (
	bootSource struct {
		Kernel   string `json:"kernel_image_path"`
		Initrd   string `json:"initrd_path,omitempty"`
		BootArgs string `json:"boot_args,omitempty"`
	}
	drive struct {
		ID       string `json:"drive_id"`
		Path     string `json:"path_on_host"`
		IsRoot   bool   `json:"is_root_device"`
		ReadOnly bool   `json:"is_read_only"`
	}
	machineConfig struct {
		VCPUs     int    `json:"vcpu_count"`
		MemoryMiB uint64 `json:"mem_size_mib"`
	}
	netIface struct {
		ID  string `json:"iface_id"`
		Tap string `json:"host_dev_name"`
		MAC string `json:"guest_mac,omitempty"`
	}
	vsockDev struct {
		CID uint32 `json:"guest_cid"`
		UDS string `json:"uds_path"`
	}
	action struct {
		Type string `json:"action_type"`
	}
)

// Action types of PUT /actions.
const (
	actionStart      = "InstanceStart"
	actionCtrlAltDel = "SendCtrlAltDel"
)

// InstanceState is what GET / reports.
type InstanceState struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// WaitReady polls the API until it answers, the process is gone (alive
// returns false) or timeout passes. Firecracker creates its socket a moment
// after it starts.
func (c *Client) WaitReady(ctx context.Context, timeout time.Duration, alive func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		if alive != nil && !alive() {
			return errors.New("firecracker exited before its API came up")
		}
		var st InstanceState
		if last = c.do(ctx, http.MethodGet, "/", nil, &st); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("firecracker api not ready after %s: %w", timeout, last)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// State returns the instance state: "Not started", "Running" or "Paused".
func (c *Client) State(ctx context.Context) (InstanceState, error) {
	var st InstanceState
	err := c.do(ctx, http.MethodGet, "/", nil, &st)
	return st, err
}

// Boot configures the guest and starts it. The calls are made in this order
// because the monitor validates each against what is already set: machine
// first, then the boot source, devices, and the start action last.
func (c *Client) Boot(ctx context.Context, cfg Config) error {
	if cfg.Kernel == "" {
		return errors.New("firecracker: no kernel")
	}
	cid := cfg.VsockCID
	if cid == 0 {
		cid = 3
	}
	steps := []struct {
		path string
		body any
	}{
		{"/machine-config", machineConfig{VCPUs: cfg.CPUs, MemoryMiB: cfg.MemoryMiB}},
		{"/boot-source", bootSource{Kernel: cfg.Kernel, Initrd: cfg.Initrd, BootArgs: cfg.BootArgs}},
	}
	if cfg.Disk != "" {
		steps = append(steps, struct {
			path string
			body any
		}{"/drives/rootfs", drive{ID: "rootfs", Path: cfg.Disk, IsRoot: true}})
	}
	if cfg.Net != nil {
		steps = append(steps, struct {
			path string
			body any
		}{"/network-interfaces/eth0", netIface{ID: "eth0", Tap: cfg.Net.Tap, MAC: cfg.Net.MAC}})
	}
	steps = append(steps,
		struct {
			path string
			body any
		}{"/vsock", vsockDev{CID: cid, UDS: cfg.VsockUDS}},
		struct {
			path string
			body any
		}{"/actions", action{Type: actionStart}},
	)
	for _, s := range steps {
		if err := c.do(ctx, http.MethodPut, s.path, s.body, nil); err != nil {
			return fmt.Errorf("configure %s: %w", s.path, err)
		}
	}
	return nil
}

// SetPaused pauses the running guest (PATCH /vm state Paused), or resumes a
// paused one (state Resumed). The monitor keeps the guest's memory either way.
func (c *Client) SetPaused(ctx context.Context, paused bool) error {
	state := "Resumed"
	if paused {
		state = "Paused"
	}
	return c.do(ctx, http.MethodPatch, "/vm", map[string]string{"state": state}, nil)
}

// CtrlAltDel sends Ctrl+Alt+Del to the guest, which Linux treats as a reboot
// request. It is only implemented on amd64: Firecracker has no i8042 on arm64.
func (c *Client) CtrlAltDel(ctx context.Context) error {
	return c.do(ctx, http.MethodPut, "/actions", action{Type: actionCtrlAltDel}, nil)
}
