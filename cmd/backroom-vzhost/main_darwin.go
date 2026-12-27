//go:build darwin && arm64 && cgo

// Command backroom-vzhost runs one macOS guest with Apple's Virtualization
// framework and serves the control socket the backroom CLI talks to. All logic
// lives in internal/vzhost; this file is the cgo binding.
//
//	backroom-vzhost latest
//	backroom-vzhost newid --out FILE
//	backroom-vzhost install --ipsw FILE --out IMAGEDIR [--disk-gib N]
//	backroom-vzhost setup-way --image IMAGEDIR [--accept-macos-license]
//	backroom-vzhost provision --image IMAGEDIR --user U --full-name N --accept-macos-license
//	backroom-vzhost prepare --image IMAGEDIR --share DIR
//	backroom-vzhost run --dir VMDIR [--gui]
//
// It must be code-signed with the com.apple.security.virtualization
// entitlement (make build does this).
package main

import (
	"os"
	"runtime"

	"github.com/andrew-codes/backroom/internal/vzhost"
)

func init() {
	// AppKit must run on the process's first thread.
	runtime.LockOSThread()
}

func main() {
	os.Exit(vzhost.Main(framework{}, vzhost.DefaultEnv(), os.Args[1:]))
}
