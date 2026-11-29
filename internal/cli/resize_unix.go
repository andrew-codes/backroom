//go:build !windows

package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/andrew-codes/backroom/internal/backend"
)

// watchResize sends the size read by get every time the terminal is resized,
// until ctx ends.
func watchResize(ctx context.Context, get func() backend.TermSize) <-chan backend.TermSize {
	ch := make(chan backend.TermSize, 1)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH)
	go func() {
		defer signal.Stop(sig)
		for {
			select {
			case <-ctx.Done():
				return
			case <-sig:
				if sz := get(); sz.Rows > 0 {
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
