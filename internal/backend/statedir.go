package backend

import (
	"fmt"
	"path/filepath"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

const (
	// agentSocketFile is the unix socket of the guest agent in a VM's directory.
	agentSocketFile = "agent.sock"
	// vsockSocketFile is the unix socket Firecracker maps the guest's vsock to.
	vsockSocketFile = "vsock.sock"

	// maxSocketPath is the shortest sun_path limit among Linux and the BSDs,
	// less the terminating NUL, so a VM directory that fits works everywhere.
	maxSocketPath = 100
	// maxVZSocketPath is macOS's own sun_path limit (104), less the NUL: the vz
	// driver runs nowhere else.
	maxVZSocketPath = 103
)

// CheckStatePath says whether the unix socket the named driver keeps for the VM
// called name, below the state directory home, fits the host's limit. Doctor
// asks it before any VM exists. path is that socket, or "" when the driver has
// none. goos is the host OS: on Windows the desktop drivers use named pipes,
// which have no such limit.
func CheckStatePath(driver, goos, home, name string) (path string, err error) {
	path, limit := stateSocket(driver, goos, home, name)
	return path, checkSocketPath(path, limit)
}

// stateSocket is that socket and the most bytes its path may have, or "" for a
// driver without one. TestStateSocketIsInTheVMDirectory holds it to each
// driver's own directory.
func stateSocket(driver, goos, home, name string) (string, int) {
	switch driver {
	case config.BackendQEMU:
		return filepath.Join(paths.VMs(home), name, agentSocketFile), maxSocketPath
	case config.BackendFirecracker:
		return filepath.Join(home, config.BackendFirecracker, "vms", name, vsockSocketFile), maxSocketPath
	case config.BackendVZ:
		st := vzstore.Store{Root: filepath.Join(home, "vz")}
		return filepath.Join(st.VMDir(name), vzstore.AgentSockFile), maxVZSocketPath
	case config.BackendVirtualBox, config.BackendVMware:
		if goos != "windows" {
			return filepath.Join(paths.Driver(home, driver), name, agentSocketFile), maxSocketPath
		}
	}
	return "", 0
}

// checkSocketPath refuses a unix socket path longer than limit bytes.
func checkSocketPath(path string, limit int) error {
	if len(path) > limit {
		return fmt.Errorf("socket path %q is too long for unix sockets (%d bytes, at most %d); set BACKROOM_HOME to a shorter directory or use a shorter vm name", path, len(path), limit)
	}
	return nil
}
