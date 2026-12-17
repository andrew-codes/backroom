//go:build linux || darwin

package backend

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// Doctor judges the socket path before the driver made the VM's directory, so
// the two must agree on where that is.
func TestStateSocketIsInTheVMDirectory(t *testing.T) {
	home := t.TempDir()
	dirs := map[string]string{
		config.BackendQEMU:        newQEMU(home).vmDir("web"),
		config.BackendFirecracker: (&firecrackerBackend{home: home}).vmDir("web"),
		config.BackendVZ:          (&vzstore.Store{Root: filepath.Join(home, "vz")}).VMDir("web"),
		config.BackendVirtualBox:  (&desktopBackend{home: home, ctl: namedDesktop{name: config.BackendVirtualBox}}).vmDir("web"),
		config.BackendVMware:      (&desktopBackend{home: home, ctl: namedDesktop{name: config.BackendVMware}}).vmDir("web"),
	}
	for _, driver := range config.Backends {
		sock, _ := stateSocket(driver, "linux", home, "web")
		want, has := dirs[driver]
		if !has {
			if sock != "" {
				t.Errorf("%s: socket %q, want none", driver, sock)
			}
			continue
		}
		if filepath.Dir(sock) != want {
			t.Errorf("%s: socket %q is not in the VM directory %q", driver, sock, want)
		}
	}
	for _, driver := range []string{config.BackendVirtualBox, config.BackendVMware} {
		if sock, _ := stateSocket(driver, "windows", home, "web"); sock != "" {
			t.Errorf("%s on windows uses a named pipe, got socket %q", driver, sock)
		}
	}
}

func TestCheckStatePath(t *testing.T) {
	long := "/" + strings.Repeat("d", 90)
	for _, tc := range []struct {
		driver, home string
		ok           bool
	}{
		{config.BackendQEMU, "/h", true},
		{config.BackendQEMU, long, false},
		{config.BackendHyperV, long, true},
		{config.BackendProxmox, long, true},
	} {
		path, err := CheckStatePath(tc.driver, "linux", tc.home, "web")
		if (err == nil) != tc.ok {
			t.Errorf("%s in %s: path %q, err %v", tc.driver, tc.home, path, err)
		}
		if err != nil && !strings.Contains(err.Error(), "BACKROOM_HOME") {
			t.Errorf("%s: %v does not say how to shorten it", tc.driver, err)
		}
	}
}
