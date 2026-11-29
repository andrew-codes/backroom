// Command backroom-agent runs inside a Windows guest and serves exec requests
// from the host over COM1, which Hyper-V exposes to the host as a named pipe.
// Run it as a service or a startup task.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
)

func main() {
	dev := flag.String("dev", `\\.\COM1`, "serial port connected to the host")
	flag.Parse()
	for {
		f, err := agent.OpenSerial(*dev)
		if err == nil {
			err = agent.Serve(context.Background(), f)
			_ = f.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "backroom-agent:", err)
			time.Sleep(time.Second)
			continue
		}
		// The host disconnected (each request is a connection). Reopen at once:
		// data sent while the port is closed is lost.
		time.Sleep(50 * time.Millisecond)
	}
}
