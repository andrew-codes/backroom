//go:build !(darwin && arm64 && cgo)

// Command backroom-vzhost runs one macOS guest with Apple's Virtualization
// framework. It only builds on darwin/arm64 with cgo; elsewhere it is a stub so
// that `go build ./...` and `go vet ./...` stay green on every OS.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "backroom-vzhost: requires darwin/arm64 built with cgo")
	os.Exit(2)
}
