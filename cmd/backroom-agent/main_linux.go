// Command backroom-agent runs inside a guest and serves exec requests from the
// host over a serial port. It can be PID 1 of an initramfs or a service.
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
	flag.Parse()

	isInit := os.Getpid() == 1
	if isInit {
		if err := agent.InitSystem(); err != nil {
			fmt.Fprintln(os.Stderr, "backroom-agent: init:", err)
		}
		fmt.Println("backroom guest agent starting")
	}
	for {
		f, err := agent.OpenSerial(*dev)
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
