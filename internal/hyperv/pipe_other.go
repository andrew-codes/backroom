//go:build !windows

package hyperv

import (
	"context"
	"errors"
	"io"
)

// DialPipe always fails off Windows: Hyper-V named pipes exist only there.
func DialPipe(context.Context, string) (io.ReadWriteCloser, error) {
	return nil, errors.New("hyper-v named pipes are only available on Windows")
}
