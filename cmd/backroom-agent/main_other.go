//go:build !linux

// Command backroom-agent runs inside a Linux guest; it does nothing elsewhere.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "backroom-agent only runs on Linux guests")
	os.Exit(1)
}
