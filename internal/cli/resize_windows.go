//go:build windows

package cli

import (
	"context"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

// resizePoll is how often a Windows console is checked for a new size; it has
// no SIGWINCH.
const resizePoll = 250 * time.Millisecond

// watchResize sends the size read by get every time it changes, until ctx ends.
func watchResize(ctx context.Context, get func() backend.TermSize) <-chan backend.TermSize {
	ch := make(chan backend.TermSize, 1)
	last := get()
	go func() {
		t := time.NewTicker(resizePoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if sz := get(); sz.Rows > 0 && sz != last {
					last = sz
					select {
					case ch <- sz:
					case <-ctx.Done():
						return
					}
				}
			}
		}
	}()
	return ch
}
