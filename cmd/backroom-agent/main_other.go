//go:build !linux && !windows && !(darwin && cgo)

// Command backroom-agent runs inside a Linux or Windows guest; it does nothing elsewhere.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "backroom-agent only runs on Linux and Windows guests")
	os.Exit(1)
}
