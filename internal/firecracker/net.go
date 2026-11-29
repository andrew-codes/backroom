package firecracker

import (
	"fmt"
	"net/netip"
)

// Each guest gets its own /30 inside 172.16.0.0/16: the host end on the tap
// and the guest end behind it, 16384 of them. This is the addressing the
// Firecracker network guide uses.
const (
	// MaxNetIndex is the highest subnet index.
	MaxNetIndex = 1<<14 - 1
	// Prefix is the length of each guest subnet.
	Prefix = 30
)

// Net is the addressing of one guest's link to the host.
type Net struct {
	Index   int
	Tap     string
	HostIP  netip.Addr
	GuestIP netip.Addr
	MAC     string
}

// NetFor returns the addressing for subnet index (0 to MaxNetIndex).
func NetFor(index int) (Net, error) {
	if index < 0 || index > MaxNetIndex {
		return Net{}, fmt.Errorf("network index %d is out of range 0-%d", index, MaxNetIndex)
	}
	base := index * 4
	host := netip.AddrFrom4([4]byte{172, 16, byte(base >> 8), byte(base&0xff) + 1})
	guest := netip.AddrFrom4([4]byte{172, 16, byte(base >> 8), byte(base&0xff) + 2})
	g := guest.As4()
	return Net{
		Index:   index,
		Tap:     fmt.Sprintf("bkfc%d", index),
		HostIP:  host,
		GuestIP: guest,
		// A locally administered unicast address that carries the guest IP, as
		// in the Firecracker network guide.
		MAC: fmt.Sprintf("06:00:%02x:%02x:%02x:%02x", g[0], g[1], g[2], g[3]),
	}, nil
}

// Subnet is the guest's /30 in CIDR form.
func (n Net) Subnet() string {
	return netip.PrefixFrom(n.HostIP.Prev(), Prefix).String()
}

// Mask is the dotted netmask of the guest subnet.
const Mask = "255.255.255.252"

// KernelIPArg is the kernel command line option that configures eth0 at boot
// (CONFIG_IP_PNP): ip=<client>::<gateway>:<netmask>::<device>:off.
func (n Net) KernelIPArg() string {
	return fmt.Sprintf("ip=%s::%s:%s::eth0:off", n.GuestIP, n.HostIP, Mask)
}
