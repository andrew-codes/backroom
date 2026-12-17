// Command backroom-agent runs inside a Windows guest and serves exec requests
// from the host over COM1, which Hyper-V exposes to the host as a named pipe.
// Run it as a service or a startup task.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/version"
)

func main() {
	dev := flag.String("dev", `\\.\COM1`, "serial port connected to the host")
	logPath := flag.String("log", "", "append the agent's log to this file (the scheduled task has no console): its lifecycle, each request by op and id, each reply frame and each serial read and write")
	flag.Parse()
	logf := func(format string, args ...any) {
		fmt.Fprintln(os.Stderr, "backroom-agent:", fmt.Sprintf(format, args...))
	}
	if *logPath != "" {
		lf, err := os.OpenFile(*logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // path chosen by the image
		if err == nil {
			defer func() { _ = lf.Close() }()
			var mu sync.Mutex // the trace logs from many goroutines; keep each line whole
			logf = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				fmt.Fprintln(lf, time.Now().Format(agent.TraceTime), fmt.Sprintf(format, args...))
			}
			// The trace goes to the file only: without -log the agent stays quiet.
			agent.SetTrace(logf)
		}
	}
	logf("starting, serving %s (%s)", *dev, buildInfo())
	agent.AdoptStaging()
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

// buildInfo names the build, so a log says which agent wrote it. The Makefile's
// agent targets set the version and commit; a plain go build leaves them "dev"
// and "unknown".
func buildInfo() string {
	return fmt.Sprintf("version %s, commit %s, %s", version.Version, version.Commit, runtime.Version())
}
