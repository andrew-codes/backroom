//go:build !windows

package hyperv

import (
	"context"
	"testing"
)

func TestDialPipeUnsupported(t *testing.T) {
	if _, err := DialPipe(context.Background(), `\\.\pipe\x`); err == nil {
		t.Error("want error off Windows")
	}
}
