package rfb

import (
	"bytes"
	"context"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestLiveQEMUVNC runs the client against the real VNC server built into QEMU,
// the server Proxmox's vncproxy relays. It needs qemu-system-x86_64 on PATH and
// skips without it. The guest has no disk: SeaBIOS draws its boot screen, which
// is enough to prove the handshake, the VNC password, Raw decoding and that the
// key and pointer messages are accepted.
func TestLiveQEMUVNC(t *testing.T) {
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("qemu-system-x86_64 is not installed")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "vnc.sock")
	cmd := exec.Command(qemu, "-machine", "q35", "-m", "64", "-nodefaults", "-device", "VGA", "-device", "qemu-xhci", "-device", "usb-tablet", "-device", "usb-kbd",
		"-object", "secret,id=p,data=hunter22", "-vnc", "unix:"+sock+",password-secret=p")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var conn net.Conn
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if conn, err = net.Dial("unix", sock); err == nil {
			break
		}
	}
	if conn == nil {
		t.Fatalf("qemu never listened: %v", err)
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// A wrong password is refused by the real server.
	// QEMU can briefly refuse connections while it sets up the first client, so
	// retry the dial until the same deadline as the first connection.
	var bad net.Conn
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if bad, err = net.Dial("unix", sock); err == nil {
			break
		}
	}
	if bad == nil {
		t.Fatalf("qemu refused the second connection: %v", err)
	}
	if _, err := Open(ctx, bad, "wrong"); err == nil {
		t.Error("the wrong password was accepted")
	}

	c, err := Open(ctx, conn, "hunter22")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	c.Hold = 5 * time.Millisecond
	w, h := c.Size()
	t.Logf("display %dx%d %q", w, h, c.Name())
	// SeaBIOS draws its boot screen within a few seconds; until then it is black.
	lit := false
	for deadline := time.Now().Add(20 * time.Second); !lit && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		shot, err := c.Screenshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(shot))
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
			t.Fatalf("png %v for a %dx%d display", img.Bounds(), w, h)
		}
		for y := 0; y < h && !lit; y++ {
			for x := 0; x < w; x++ {
				if r, g, b, _ := img.At(x, y).RGBA(); r|g|b != 0 {
					lit = true
					break
				}
			}
		}
	}
	if !lit {
		t.Error("the display stayed black: pixels are not being decoded")
	}
	if err := c.Key(ctx, "ctrl+alt+delete"); err != nil {
		t.Errorf("key: %v", err)
	}
	if err := c.Type(ctx, "ls -l\n"); err != nil {
		t.Errorf("type: %v", err)
	}
	if err := c.Move(ctx, w/2, h/2); err != nil {
		t.Errorf("move: %v", err)
	}
	if err := c.Click(ctx, 10, 10, "left"); err != nil {
		t.Errorf("click: %v", err)
	}
	// The session is still good after input.
	if _, err := c.Screenshot(ctx); err != nil {
		t.Errorf("screenshot after input: %v", err)
	}
}
