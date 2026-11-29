package remote

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/rfb/rfbtest"
)

func vncHost(t *testing.T, srv *rfbtest.Server) (*fakePVE, *Proxmox) {
	t.Helper()
	f := newFakePVE(t)
	f.vnc = srv
	c := newTestHost(t, f, nil)
	c.vncHold, c.vncTypePause = time.Millisecond, time.Nanosecond
	mustCreate(t, c, "g")
	if err := c.Start(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	return f, c
}

func TestProxmoxScreenshot(t *testing.T) {
	srv := &rfbtest.Server{Width: 16, Height: 9, Password: vncPassword}
	f, c := vncHost(t, srv)
	b, err := c.Screenshot(context.Background(), "g")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds().Size(); got.X != 16 || got.Y != 9 {
		t.Errorf("size %v", got)
	}
	r, g, bl, _ := img.At(3, 2).RGBA()
	if byte(r>>8) != 21 || byte(g>>8) != 22 || byte(bl>>8) != 5 {
		t.Errorf("pixel %d %d %d", r>>8, g>>8, bl>>8)
	}
	if len(f.vncForms) != 1 || f.vncForms[0].Get("websocket") != "1" || f.vncForms[0].Get("generate-password") != "1" {
		t.Errorf("vncproxy asked with %v", f.vncForms)
	}
	// Each call is its own console session.
	if _, err := c.Screenshot(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	if len(f.vncForms) != 2 {
		t.Errorf("%d vncproxy calls", len(f.vncForms))
	}
}

func TestProxmoxScreenshotOlderHostUsesTheTicket(t *testing.T) {
	srv := &rfbtest.Server{Width: 4, Height: 4, Password: vncTicket}
	f := newFakePVE(t)
	f.vnc, f.noGenPass = srv, true
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "g")
	if err := c.Start(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Screenshot(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	if len(f.vncForms) != 2 || f.vncForms[1].Get("generate-password") != "" {
		t.Errorf("forms %v: expected a retry without generate-password", f.vncForms)
	}
}

func TestProxmoxInput(t *testing.T) {
	srv := &rfbtest.Server{Width: 200, Height: 100, Password: vncPassword}
	_, c := vncHost(t, srv)
	ctx := context.Background()
	for _, ev := range []InputEvent{
		{Kind: "key", Keys: "ctrl+c"},
		{Kind: "type", Keys: "hi"},
		{Kind: "move", X: 50, Y: 40},
		{Kind: "click", X: 60, Y: 45, Button: "right"},
		{Kind: "click", X: 61, Y: 46},
	} {
		if err := c.Input(ctx, "g", ev); err != nil {
			t.Fatalf("%+v: %v", ev, err)
		}
	}
	downs := 0
	for _, k := range srv.Keys() {
		if k.Down {
			downs++
		}
	}
	// ctrl+c is two presses down, "hi" two more.
	if downs != 4 || len(srv.Keys()) != 8 {
		t.Errorf("keys %v", srv.Keys())
	}
	pts := srv.Pointers()
	if len(pts) != 7 || pts[0].X != 50 || pts[0].Y != 40 || pts[2].Mask != 4 || pts[5].Mask != 1 {
		t.Errorf("pointer events %v", pts)
	}
}

func TestProxmoxInputRefusedBeforeAnyTicket(t *testing.T) {
	f, c := vncHost(t, &rfbtest.Server{Width: 20, Height: 10, Password: vncPassword})
	ctx := context.Background()
	for _, ev := range []InputEvent{
		{Kind: "key", Keys: "ctrl+nope"},
		{Kind: "type", Keys: "é"},
		{Kind: "click", X: 1, Y: 1, Button: "side"},
		{Kind: "tap"},
	} {
		if err := c.Input(ctx, "g", ev); err == nil {
			t.Errorf("%+v accepted", ev)
		}
	}
	if len(f.vncForms) != 0 {
		t.Errorf("a refused event still opened %d console sessions", len(f.vncForms))
	}
	// A point off the display is only known once connected.
	err := c.Input(ctx, "g", InputEvent{Kind: "move", X: 20, Y: 0})
	if err == nil || !strings.Contains(err.Error(), "outside the 20x10") {
		t.Errorf("off-display move: %v", err)
	}
}

func TestProxmoxDisplayFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("unknown guest", func(t *testing.T) {
		_, c := vncHost(t, &rfbtest.Server{Width: 4, Height: 4, Password: vncPassword})
		if _, err := c.Screenshot(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("got %v", err)
		}
		if err := c.Input(ctx, "nope", InputEvent{Kind: "key", Keys: "a"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("guest without a display", func(t *testing.T) {
		f, c := vncHost(t, nil)
		f.vnc = nil
		_, err := c.Screenshot(ctx, "g")
		if err == nil || !strings.Contains(err.Error(), `vncproxy for "g"`) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("token without the console privilege", func(t *testing.T) {
		f, c := vncHost(t, &rfbtest.Server{Width: 4, Height: 4, Password: vncPassword})
		f.failOps["vncproxy"] = "no"
		_, err := c.Screenshot(ctx, "g")
		if err == nil || !strings.Contains(err.Error(), "VM.Console") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("answer without a ticket", func(t *testing.T) {
		f, c := vncHost(t, &rfbtest.Server{Width: 4, Height: 4})
		f.vncTicketless = true
		_, err := c.Screenshot(ctx, "g")
		if err == nil || !strings.Contains(err.Error(), "unexpected answer") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("relay refused", func(t *testing.T) {
		f, c := vncHost(t, &rfbtest.Server{Width: 4, Height: 4, Password: vncPassword})
		f.refuseWS = true
		_, err := c.Screenshot(ctx, "g")
		if err == nil || !strings.Contains(err.Error(), `open the display of "g"`) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("wrong password", func(t *testing.T) {
		_, c := vncHost(t, &rfbtest.Server{Width: 4, Height: 4, Password: "other"})
		_, err := c.Screenshot(ctx, "g")
		if err == nil || !strings.Contains(err.Error(), "rejected the password") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("not running", func(t *testing.T) {
		f := newFakePVE(t)
		f.vnc = &rfbtest.Server{Width: 4, Height: 4}
		c := newTestHost(t, f, nil)
		mustCreate(t, c, "g")
		if _, err := c.Screenshot(ctx, "g"); err == nil {
			t.Error("a stopped guest has a display")
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		_, c := vncHost(t, &rfbtest.Server{Width: 4, Height: 4, Password: vncPassword, Fault: rfbtest.FaultSilent})
		cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if _, err := c.Screenshot(cctx, "g"); err == nil {
			t.Error("a silent display answered")
		}
	})
}
