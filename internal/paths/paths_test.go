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

func TestHomeLinuxFallbackToHomeDir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("XDG fallback is Linux-only")
	}
	home := t.TempDir()
	t.Setenv(EnvHome, "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", home)
	got, err := Home()
	if want := filepath.Join(home, ".local", "share", "backroom"); err != nil || got != want {
		t.Errorf("Home = %q, %v; want %q", got, err, want)
	}
	t.Setenv("HOME", "")
	if _, err := Home(); err == nil {
		t.Error("Home with no HOME: want error")
	}
}

func TestDriverIsNotVMs(t *testing.T) {
	if got := Driver("/h", "virtualbox"); got != filepath.Join("/h", "virtualbox") || got == VMs("/h") {
		t.Errorf("Driver = %q", got)
	}
}

func TestUTMDir(t *testing.T) {
	if got := UTM("/h"); got != filepath.Join("/h", "utm") {
		t.Errorf("UTM = %q", got)
	}
}
