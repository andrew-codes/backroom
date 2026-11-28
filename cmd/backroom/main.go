// Command backroom defines and controls ephemeral local virtual machines.
package main

import (
	"os"

	"github.com/andrew-codes/backroom/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
}
