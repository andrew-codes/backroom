package backend

import (
	"os"
	"os/exec"
	"runtime"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/hostcmd"
	"github.com/andrew-codes/backroom/internal/hyperv"
	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/vbox"
	"github.com/andrew-codes/backroom/internal/vmware"
)

// desktopDrivers are VirtualBox and VMware, offered on every host: they are
// the fallback where the native hypervisor is missing. Building one never
// fails and never runs the tool, so a host without them still routes every
// other driver; the tool is looked up when a command first needs it.
func desktopDrivers() map[string]Factory {
	return map[string]Factory{
		config.BackendVirtualBox: newVirtualBoxDefault,
		config.BackendVMware:     newVMwareDefault,
	}
}

func systemFinder() hostcmd.Finder {
	return hostcmd.Finder{
		LookPath: exec.LookPath,
		Exists: func(p string) bool {
			_, err := os.Stat(p)
			return err == nil
		},
		Getenv: os.Getenv,
	}
}

func newVirtualBoxDefault() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	// A tool that cannot be found stays "VBoxManage", so the command fails with
	// the system's own message when a VM is first used.
	bin, _ := systemFinder().Find(vbox.EnvBin, "VBoxManage", vbox.InstallPaths(runtime.GOOS))
	ctl := &vbox.Manage{Runner: hostcmd.ExecRunner{}, Bin: bin}
	return newDesktop(home, ctl, runtime.GOOS == "windows", hyperv.DialPipe), nil
}

func newVMwareDefault() (Backend, error) {
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	bin, _ := systemFinder().Find(vmware.EnvBin, "vmrun", vmware.InstallPaths(runtime.GOOS))
	product := os.Getenv(vmware.EnvProduct)
	if product == "" {
		product = vmware.DefaultProduct(runtime.GOOS)
	}
	ctl := &vmware.Vmrun{Runner: hostcmd.ExecRunner{}, Bin: bin, Product: product, VMs: paths.Driver(home, config.BackendVMware)}
	return newDesktop(home, ctl, runtime.GOOS == "windows", hyperv.DialPipe), nil
}
