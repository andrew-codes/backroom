package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/andrew-codes/backroom/internal/input"
	"github.com/andrew-codes/backroom/internal/rfb"
)

// vncReadLimit is the largest websocket message the display relay may send.
// The relay forwards what the VNC server writes in whatever chunks it likes,
// and one raw update of a large display is megabytes.
const vncReadLimit = 64 << 20

// Screenshot implements Host. It reads the guest display over the VNC
// websocket, so nothing about the host's own screen, focus or pointer is
// involved.
func (c *Proxmox) Screenshot(ctx context.Context, name string) ([]byte, error) {
	v, err := c.openDisplay(ctx, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = v.Close() }()
	return v.Screenshot(ctx)
}

// Input implements Host. Keys, text, clicks and moves reach the guest as RFB
// key and pointer events.
func (c *Proxmox) Input(ctx context.Context, name string, ev InputEvent) error {
	// Refuse a bad event before it costs a console ticket.
	var press input.Press
	switch ev.Kind {
	case input.KindKey:
		p, err := input.ParseKey(ev.Keys)
		if err != nil {
			return err
		}
		press = p
	case input.KindType:
		if _, err := input.Text(ev.Keys); err != nil {
			return err
		}
	case input.KindClick, input.KindMove:
		if !input.ValidButton(ev.Button) {
			return fmt.Errorf("unknown button %q", ev.Button)
		}
	default:
		return fmt.Errorf("unknown input kind %q", ev.Kind)
	}
	v, err := c.openDisplay(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = v.Close() }()
	switch ev.Kind {
	case input.KindKey:
		return v.Press(ctx, press)
	case input.KindType:
		return v.Type(ctx, ev.Keys)
	case input.KindMove:
		return v.Move(ctx, ev.X, ev.Y)
	}
	return v.Click(ctx, ev.X, ev.Y, ev.Button)
}

// vncProxy is the answer of POST .../vncproxy.
type vncProxy struct {
	Port     json.Number `json:"port"`
	Ticket   string      `json:"ticket"`
	Password string      `json:"password"`
}

// openDisplay asks vncproxy for a one-shot VNC relay of the guest's display,
// opens its websocket and finishes the RFB handshake. The caller closes it.
func (c *Proxmox) openDisplay(ctx context.Context, name string) (*rfb.Client, error) {
	r, err := c.find(ctx, name)
	if err != nil {
		return nil, err
	}
	vp, err := c.vncProxy(ctx, r.VMID, name)
	if err != nil {
		return nil, err
	}
	// The RFB password is the one-time password when the host made one, else
	// the ticket itself, which is what the web console does.
	password := vp.Password
	if password == "" {
		password = vp.Ticket
	}
	wsURL := c.wsBase + c.vmPath(r.VMID, "/vncwebsocket") + "?" + url.Values{"port": {vp.Port.String()}, "vncticket": {vp.Ticket}}.Encode()
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:   c.hc,
		HTTPHeader:   http.Header{"Authorization": {c.auth}},
		Subprotocols: []string{"binary"},
	})
	if err != nil {
		return nil, fmt.Errorf("open the display of %q: %w", name, c.tlsHint(err))
	}
	ws.SetReadLimit(vncReadLimit)
	// The connection owns its lifetime; closing the rfb client closes it.
	v, err := rfb.Open(ctx, websocket.NetConn(context.Background(), ws, websocket.MessageBinary), password)
	if err != nil {
		return nil, fmt.Errorf("open the display of %q: %w", name, err)
	}
	if c.vncHold > 0 {
		v.Hold = c.vncHold
	}
	if c.vncTypePause > 0 {
		v.TypePause = c.vncTypePause
	}
	return v, nil
}

// vncProxy starts the relay. generate-password keeps the API ticket out of the
// VNC handshake; hosts that predate it refuse the parameter, so it is retried
// without.
func (c *Proxmox) vncProxy(ctx context.Context, vmid int, name string) (vncProxy, error) {
	path := c.vmPath(vmid, "/vncproxy")
	data, err := c.raw(ctx, http.MethodPost, path, url.Values{"websocket": {"1"}, "generate-password": {"1"}})
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == http.StatusBadRequest && strings.Contains(ae.Msg, "generate-password") {
		data, err = c.raw(ctx, http.MethodPost, path, url.Values{"websocket": {"1"}})
	}
	if err != nil {
		err = vmErr(err, name)
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
			return vncProxy{}, fmt.Errorf("vncproxy for %q: %w (the token needs the VM.Console privilege on the guest)", name, err)
		}
		return vncProxy{}, fmt.Errorf("vncproxy for %q: %w", name, err)
	}
	var vp vncProxy
	if err := json.Unmarshal(data, &vp); err != nil || vp.Ticket == "" || vp.Port == "" {
		return vncProxy{}, fmt.Errorf("vncproxy for %q: unexpected answer", name)
	}
	return vp, nil
}
