package backend

import (
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

func TestDarwinOffersUTM(t *testing.T) {
	f, ok := optionalDrivers()[config.BackendUTM]
	if !ok {
		t.Fatal("utm is not an optional driver on macOS")
	}
	t.Setenv("BACKROOM_HOME", t.TempDir())
	b, err := f()
	if err != nil || b.Name() != "utm" {
		t.Errorf("factory = %v, %v", b, err)
	}
}
