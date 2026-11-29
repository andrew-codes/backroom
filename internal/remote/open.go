package remote

import "fmt"

// Open builds the Host for a resolved profile. It does not touch the network;
// Host.Check does.
func Open(p Profile, src Source) (Host, error) {
	switch p.Kind {
	case KindProxmox:
		return NewProxmox(p, src)
	case KindLibvirt:
		return NewLibvirt(p, ExecVirsh()), nil
	}
	return nil, fmt.Errorf("unknown remote kind %q", p.Kind)
}
