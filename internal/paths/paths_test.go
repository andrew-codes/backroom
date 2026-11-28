package paths

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestHomeOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvHome, dir)
	got, err := Home()
	if err != nil || got != dir {
		t.Fatalf("Home = %q, %v", got, err)
	}
	if Images(got) != filepath.Join(dir, "images") || VMs(got) != filepath.Join(dir, "vms") {
		t.Errorf("Images/VMs wrong: %q %q", Images(got), VMs(got))
	}
}

func TestHomeDefault(t *testing.T) {
	t.Setenv(EnvHome, "")
	if runtime.GOOS == "linux" {
		xdg := t.TempDir()
		t.Setenv("XDG_DATA_HOME", xdg)
		if got, _ := Home(); got != filepath.Join(xdg, "backroom") {
			t.Errorf("Home = %q", got)
		}
	}
	got, err := Home()
	if err != nil || filepath.Base(got) != "backroom" {
		t.Errorf("Home = %q, %v", got, err)
	}
}
