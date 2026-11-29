package vzhost

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const leases = `{
	name=old
	ip_address=192.168.64.41
	hw_address=1,2:e0:3:3d:46:38
	identifier=1,2:e0:3:3d:46:38
	lease=0x6b0b0000
}
{
	ip_address=192.168.64.44
	hw_address=1,2:e0:3:3d:46:38
	lease=0x6b0b9317
}
{
	ip_address=192.168.64.43
	hw_address=1,e2:17:4c:b4:11:54
	lease=0x6b0b9999
}
{
	ip_address=192.168.64.50
	hw_address=garbage
	lease=0x6b0b9999
}
`

func TestFindLeasePicksTheNewestForTheMAC(t *testing.T) {
	// The lease file drops leading zeros; the spec's MAC does not.
	ip, err := FindLease([]byte(leases), "02:e0:03:3d:46:38")
	if err != nil || ip != "192.168.64.44" {
		t.Fatalf("ip = %q, %v", ip, err)
	}
	if ip, err = FindLease([]byte(leases), "E2:17:4C:B4:11:54"); err != nil || ip != "192.168.64.43" {
		t.Fatalf("upper case: %q, %v", ip, err)
	}
}

func TestFindLeaseErrors(t *testing.T) {
	if _, err := FindLease([]byte(leases), "02:00:00:00:00:01"); !errors.Is(err, ErrNoLease) {
		t.Errorf("unknown mac: %v", err)
	}
	if _, err := FindLease(nil, "02:00:00:00:00:01"); !errors.Is(err, ErrNoLease) {
		t.Errorf("empty file: %v", err)
	}
	if _, err := FindLease([]byte(leases), "nonsense"); err == nil {
		t.Error("bad mac must fail")
	}
}

func TestLeaseResolverReadsTheFileEachCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "leases")
	resolve := LeaseResolver(path, "02:e0:03:3d:46:38")
	if _, err := resolve(); err == nil {
		t.Fatal("a missing file must fail")
	}
	if err := os.WriteFile(path, []byte(leases), 0o600); err != nil {
		t.Fatal(err)
	}
	if ip, err := resolve(); err != nil || ip != "192.168.64.44" {
		t.Fatalf("ip = %q, %v", ip, err)
	}
}
