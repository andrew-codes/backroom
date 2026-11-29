package backend

import (
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

// A Linux host offers firecracker next to qemu, and qemu stays the default.
func TestLinuxRoutedOffersFirecracker(t *testing.T) {
	t.Setenv("BACKROOM_HOME", t.TempDir())
	b, err := Routed()
	if err != nil {
		t.Fatal(err)
	}
	r := b.(*Router)
	if r.def != config.BackendQEMU {
		t.Errorf("default = %q", r.def)
	}
	fc, err := r.get(config.BackendFirecracker)
	if err != nil {
		t.Fatal(err)
	}
	if fc.Name() != config.BackendFirecracker {
		t.Errorf("driver = %q", fc.Name())
	}
}
