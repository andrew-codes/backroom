// Command backroom-agent runs inside a guest and serves exec requests from the
// host over a serial port, or over a virtio socket with -vsock-port (arm64
// Linux guests on a Mac). It can be PID 1 of an initramfs or a service.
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
	flag.Parse()

	isInit := os.Getpid() == 1
	if isInit {
		if err := agent.InitSystem(); err != nil {
			fmt.Fprintln(os.Stderr, "backroom-agent: init:", err)
		}
		fmt.Println("backroom guest agent starting")
	}
	agent.AdoptStaging()
	if *port > 0 {
		serveVsock(uint32(*port), isInit) //nolint:gosec // flag value is a port number
		return
	}
	for {
		f, err := agent.OpenChannel(*dev)
		if err == nil {
			if isInit {
				fmt.Println("backroom guest ready on", *dev)
			}
			err = agent.Serve(context.Background(), f)
			_ = f.Close()
		}
		if !isInit && err != nil {
			fmt.Fprintln(os.Stderr, "backroom-agent:", err)
			os.Exit(1)
		}
		// PID 1 must never exit: the kernel would panic.
		time.Sleep(time.Second)
	}
}

// serveVsock serves the host's connections to a virtio socket port. As PID 1 it
// retries forever, since the kernel would panic if init exited; the guest
// kernel may need a moment to bring vsock up.
func serveVsock(port uint32, isInit bool) {
	for {
		l, err := agent.ListenVsock(port)
		if err == nil {
			if isInit {
				fmt.Println("backroom guest ready on vsock port", port)
			}
			err = agent.ServeAccepted(context.Background(), l)
			_ = l.Close()
		}
		if !isInit {
			fmt.Fprintln(os.Stderr, "backroom-agent:", err)
			os.Exit(1)
		}
		time.Sleep(time.Second)
	}
}
