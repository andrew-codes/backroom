package cli

import (
	"fmt"
	"testing"

	"github.com/andrew-codes/backroom/internal/backend"
)

func TestClassifyNotSupported(t *testing.T) {
	err := fmt.Errorf("screenshot: %w: a container has no display", backend.ErrNotSupported)
	code, _, exit := classify(err)
	if code != codeNotSupported || exit != ExitError {
		t.Fatalf("classify = %q, %d", code, exit)
	}
	// Not supported is a fact about the driver, unlike not implemented, which is exit 2.
	if _, _, exit := classify(fmt.Errorf("x: %w", backend.ErrNotImplemented)); exit != ExitNotImplemented {
		t.Errorf("not implemented must keep exit %d", ExitNotImplemented)
	}
}
