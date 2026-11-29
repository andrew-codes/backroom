package backend

import (
	"errors"

	"github.com/andrew-codes/backroom/internal/paths"
	"github.com/andrew-codes/backroom/internal/remote"
)

// remoteDrivers offers the proxmox and libvirt drivers whose settings are
// present in the environment or the credentials file. A kind with no settings
// is not offered at all, so a host that never uses a lab pays nothing. A kind
// with incomplete or invalid settings is offered as a driver that fails with
// the reason, so `backend: proxmox` explains what to fix.
func remoteDrivers(src remote.Source) map[string]Factory {
	out := map[string]Factory{}
	for _, kind := range []string{remote.KindProxmox, remote.KindLibvirt} {
		p, err := remote.LoadProfile(src, kind)
		if errors.Is(err, remote.ErrNotConfigured) {
			continue
		}
		out[kind] = func() (Backend, error) {
			if err != nil {
				return nil, err
			}
			return openRemote(p, src)
		}
	}
	return out
}

func openRemote(p remote.Profile, src remote.Source) (Backend, error) {
	host, err := remote.Open(p, src)
	if err != nil {
		return nil, err
	}
	home, err := paths.Home()
	if err != nil {
		return nil, err
	}
	return newRemote(home, host, p.Owner, p.TTL), nil
}
