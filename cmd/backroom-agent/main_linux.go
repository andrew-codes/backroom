// Command backroom-agent runs inside a guest and serves exec requests from the
// host over a serial port, or over a virtio socket with -vsock-port (arm64
// Linux guests on a Mac). It can be PID 1 of an initramfs or a service. As PID 1
// it starts a second process of itself, which serves (see agent.RunInit).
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
	dev := flag.String("dev", "/dev/ttyS0", "serial device connected to the host")
	port := flag.Uint("vsock-port", 0, "serve on this virtio socket port instead of the serial device (1024 for the vz driver)")
	underInit := flag.Bool("under-init", false, "set by PID 1 for the agent it starts")
	flag.Parse()

	if os.Getpid() == 1 {
		if err := agent.InitSystem(); err != nil {
			fmt.Fprintln(os.Stderr, "backroom-agent: init:", err)
		}
		fmt.Println("backroom guest agent starting")
		agent.RunInit(append([]string{os.Args[0], "-under-init"}, os.Args[1:]...))
	}
	agent.AdoptStaging()
	if *port > 0 {
		serveVsock(uint32(*port), *underInit) //nolint:gosec // flag value is a port number
		return
	}
	for {
		f, err := agent.OpenChannel(*dev)
		if err == nil {
			if *underInit {
				fmt.Println("backroom guest ready on", *dev)
			}
			err = agent.Serve(context.Background(), f)
			_ = f.Close()
		}
		if !*underInit && err != nil {
			fmt.Fprintln(os.Stderr, "backroom-agent:", err)
			os.Exit(1)
		}
		time.Sleep(time.Second)
	}
}

// serveVsock serves the host's connections to a virtio socket port. Under PID 1
// it retries forever, since the guest kernel may need a moment to bring vsock
// up.
func serveVsock(port uint32, underInit bool) {
	for {
		l, err := agent.ListenVsock(port)
		if err == nil {
			if underInit {
				fmt.Println("backroom guest ready on vsock port", port)
			}
			err = agent.ServeAccepted(context.Background(), l)
			_ = l.Close()
		}
		if !underInit {
			fmt.Fprintln(os.Stderr, "backroom-agent:", err)
			os.Exit(1)
		}
		time.Sleep(time.Second)
	}
}
