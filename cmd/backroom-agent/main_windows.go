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
	logPath := flag.String("log", "", "append the agent's lifecycle messages to this file (the scheduled task has no console)")
	flag.Parse()
	logf := func(format string, args ...any) {
		fmt.Fprintln(os.Stderr, "backroom-agent:", fmt.Sprintf(format, args...))
	}
	if *logPath != "" {
		lf, err := os.OpenFile(*logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // path chosen by the image
		if err == nil {
			defer func() { _ = lf.Close() }()
			logf = func(format string, args ...any) {
				fmt.Fprintln(lf, time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
			}
		}
	}
	logf("starting, serving %s", *dev)
	for {
		f, err := agent.OpenSerial(*dev)
		if err == nil {
			logf("opened %s", *dev)
			err = agent.Serve(context.Background(), f)
			_ = f.Close()
		}
		if err != nil {
			logf("%v", err)
			time.Sleep(time.Second)
			continue
		}
		// The host disconnected (each request is a connection). Reopen at once:
		// data sent while the port is closed is lost.
		time.Sleep(50 * time.Millisecond)
	}
}
