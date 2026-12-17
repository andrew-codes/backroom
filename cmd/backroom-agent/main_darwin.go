//go:build darwin && cgo

// Command backroom-agent runs inside a macOS guest and serves exec requests
// from the host over a virtio socket. It is installed once as a LaunchDaemon;
// see docs/backends/macos.md.
package main

/*
#include <stdint.h>
#include <string.h>
#include <unistd.h>
#include <sys/socket.h>
#include <sys/vsock.h>
#include <errno.h>
#include <fcntl.h>

// accept_vsock returns the new fd, or -errno (read in the same call).
static int accept_vsock(int lfd) {
	int c = accept(lfd, NULL, NULL);
	if (c < 0) return -errno;
	fcntl(c, F_SETFD, FD_CLOEXEC);
	return c;
}

// listen_vsock returns a listening AF_VSOCK socket on port, or -1.
static int listen_vsock(uint32_t port) {
	int fd = socket(AF_VSOCK, SOCK_STREAM, 0);
	if (fd < 0) return -1;
	fcntl(fd, F_SETFD, FD_CLOEXEC);
	struct sockaddr_vm sa;
	memset(&sa, 0, sizeof sa);
	sa.svm_len = sizeof sa;
	sa.svm_family = AF_VSOCK;
	sa.svm_port = port;
	sa.svm_cid = VMADDR_CID_ANY;
	if (bind(fd, (struct sockaddr *)&sa, sizeof sa) < 0 || listen(fd, 16) < 0) {
		close(fd);
		return -1;
	}
	return fd;
}
*/
import "C"

import (
	"context"
	"fmt"
	"log"
	"os"
	"syscall"

	"github.com/andrew-codes/backroom/internal/agent"
	"github.com/andrew-codes/backroom/internal/vzctl"
)

func main() {
	fd := C.listen_vsock(C.uint32_t(vzctl.AgentPort))
	if fd < 0 {
		log.Fatalf("backroom-agent: cannot listen on vsock port %d", vzctl.AgentPort)
	}
	fmt.Fprintf(os.Stderr, "backroom-agent: listening on vsock port %d\n", vzctl.AgentPort)
	agent.AdoptStaging()
	for {
		c := C.accept_vsock(fd)
		if c < 0 {
			if errno := syscall.Errno(-c); errno != syscall.EINTR && errno != syscall.ECONNABORTED {
				log.Fatalf("backroom-agent: accept: %v", errno)
			}
			continue
		}
		f := os.NewFile(uintptr(c), "vsock-conn")
		go func() {
			defer func() { _ = f.Close() }()
			_ = agent.Serve(context.Background(), f)
		}()
	}
}
