package rfbtest_test

import (
	"context"
	"testing"

	"github.com/andrew-codes/backroom/internal/rfb"
	"github.com/andrew-codes/backroom/internal/rfb/rfbtest"
)

// The fake is exercised mostly through internal/rfb's tests; this keeps its own
// package honest about what it records and serves.
func TestServerRecordsWhatTheClientSends(t *testing.T) {
	s := &rfbtest.Server{Width: 6, Height: 4, Password: "pw", Chatter: true, Split: true,
		Pixel: func(x, y int) (byte, byte, byte) { return 1, 2, 3 }}
	ctx := context.Background()
	c, err := rfb.Open(ctx, s.Pipe(), "pw")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	c.Hold, c.TypePause = 0, 0
	if _, err := c.Screenshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Key(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := c.Click(ctx, 2, 3, "left"); err != nil {
		t.Fatal(err)
	}
	if len(s.Keys()) != 2 || len(s.Pointers()) != 3 || s.Requests() != 3 {
		t.Errorf("keys %v pointers %v requests %d", s.Keys(), s.Pointers(), s.Requests())
	}
	if len(s.PixelFormat()) != 16 || len(s.Encodings()) != 2 {
		t.Errorf("format %v encodings %v", s.PixelFormat(), s.Encodings())
	}
}
