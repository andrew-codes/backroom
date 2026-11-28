// Package version holds build metadata injected at link time.
package version

// Set via -ldflags "-X github.com/andrew-codes/backroom/internal/version.Version=...".
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)
