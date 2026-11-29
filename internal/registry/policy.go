package registry

import (
	"fmt"
	"net"
	"strings"

	"github.com/andrew-codes/backroom/internal/image"
)

// publicHosts are registries that host public content by default or where a
// repository's visibility cannot be told from the reference. A Windows image
// is not redistributable, so pushing one there needs an explicit flag.
var publicHosts = []string{
	"index.docker.io", "docker.io", "registry-1.docker.io",
	"ghcr.io", "quay.io", "gcr.io", "public.ecr.aws",
	"registry.gitlab.com", "registry.hub.docker.com",
}

// publicSuffixes are host suffixes of multi-tenant public registries.
var publicSuffixes = []string{".gcr.io", ".pkg.dev"}

// PublicLooking reports whether host is a registry where a repository is
// public by default or may be made public with one click.
func PublicLooking(host string) bool {
	host = strings.ToLower(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	for _, h := range publicHosts {
		if host == h {
			return true
		}
	}
	for _, s := range publicSuffixes {
		if strings.HasSuffix(host, s) {
			return true
		}
	}
	return false
}

// ErrWindowsPublic means a Windows image was about to go to a public-looking
// registry without the explicit override.
var ErrWindowsPublic = fmt.Errorf("refusing to push a Windows image to a public-looking registry")

// CheckPush enforces that backroom never publishes a Windows image to a public
// registry by default. Windows images are not redistributable: push them only
// to a private registry. allowPublic is the explicit override.
func CheckPush(m *image.Manifest, host string, allowPublic bool) error {
	if m.GuestOS() != image.OSWindows || allowPublic || !PublicLooking(host) {
		return nil
	}
	return fmt.Errorf("%w: %s hosts public repositories and Windows images are not redistributable; "+
		"push to a private registry, or pass --allow-public-windows if %s is private and you accept the risk", ErrWindowsPublic, host, host)
}
