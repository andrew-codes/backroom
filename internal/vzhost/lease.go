package vzhost

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// DefaultLeaseFile is where macOS records the DHCP leases it hands to guests on
// the NAT network (bootpd, used by Virtualization.framework). It is readable by
// every user.
const DefaultLeaseFile = "/var/db/dhcpd_leases"

// ErrNoLease means the guest has no address yet, or its lease is gone.
var ErrNoLease = errors.New("the guest has no DHCP lease yet")

// LeaseResolver returns a function that looks up the current IPv4 address of
// the guest with network address mac in the lease file at path. It reads the
// file on every call: the guest gets its address after it boots and may change it.
func LeaseResolver(path, mac string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(path) //nolint:gosec // fixed system path, or a test file
		if err != nil {
			return "", fmt.Errorf("read DHCP leases: %w", err)
		}
		return FindLease(b, mac)
	}
}

// FindLease returns the IP address of the newest lease in data (the contents of
// a dhcpd_leases file) for mac. The file is a list of `{ key=value ... }`
// blocks; hw_address is `1,<mac>` with leading zeros of each octet dropped, and
// lease is a hex expiry time.
func FindLease(data []byte, mac string) (string, error) {
	want, err := net.ParseMAC(mac)
	if err != nil {
		return "", fmt.Errorf("guest mac address: %w", err)
	}
	var best string
	var bestExpiry int64 = -1
	var ip, hw string
	var expiry int64
	flush := func() {
		if ip != "" && sameMAC(hw, want) && expiry > bestExpiry {
			best, bestExpiry = ip, expiry
		}
		ip, hw, expiry = "", "", 0
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch line {
		case "{":
			ip, hw, expiry = "", "", 0
		case "}":
			flush()
		default:
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "ip_address":
				ip = v
			case "hw_address":
				hw = v
			case "lease":
				expiry, _ = strconv.ParseInt(strings.TrimPrefix(v, "0x"), 16, 64)
			}
		}
	}
	if best == "" {
		return "", ErrNoLease
	}
	return best, nil
}

// sameMAC compares a lease's `1,a:b:c:d:e:f` (octets without leading zeros)
// with want.
func sameMAC(hw string, want net.HardwareAddr) bool {
	_, addr, ok := strings.Cut(hw, ",")
	if !ok {
		return false
	}
	parts := strings.Split(addr, ":")
	if len(parts) != len(want) {
		return false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 16, 8)
		if err != nil || byte(n) != want[i] {
			return false
		}
	}
	return true
}
