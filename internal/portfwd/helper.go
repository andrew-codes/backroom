package portfwd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// HelperCommand is the hidden backroom command that serves forwards for a
// driver that has no hypervisor-side forwarding (firecracker).
const HelperCommand = "__portfwd"

// HelperArgs builds the command line of the helper process: the command name
// followed by the flags RunHelper parses.
func HelperArgs(guestIP, readyFile string, forwards []Forward) []string {
	args := []string{HelperCommand, "-guest", guestIP, "-ready", readyFile}
	for _, f := range forwards {
		args = append(args, "-forward", FormatForward(f))
	}
	return args
}

// FormatForward is the "host:guest[/proto]" text ParseForward reads.
func FormatForward(f Forward) string {
	s := strconv.Itoa(f.Host) + ":" + strconv.Itoa(f.Guest)
	if f.Protocol != "" {
		s += "/" + f.Protocol
	}
	return s
}

type forwardFlags []Forward

func (f *forwardFlags) String() string { return fmt.Sprint(*f) }

func (f *forwardFlags) Set(v string) error {
	fw, err := ParseForward(v)
	if err != nil {
		return err
	}
	*f = append(*f, fw)
	return nil
}

// ParseForward parses "host:guest" or "host:guest/proto".
func ParseForward(s string) (Forward, error) {
	spec, proto, _ := strings.Cut(s, "/")
	h, g, ok := strings.Cut(spec, ":")
	if !ok {
		return Forward{}, fmt.Errorf("forward %q: want host:guest[/proto]", s)
	}
	host, herr := strconv.Atoi(h)
	guest, gerr := strconv.Atoi(g)
	if herr != nil || gerr != nil || host < 1 || host > 65535 || guest < 1 || guest > 65535 {
		return Forward{}, fmt.Errorf("forward %q: ports must be 1-65535", s)
	}
	return Forward{Host: host, Guest: guest, Protocol: proto}, nil
}

// RunHelper binds the forwards named by args (see HelperArgs, without the
// command name), writes the ready file and serves until ctx ends. A forward
// that cannot bind is an error before the ready file exists.
func RunHelper(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet(HelperCommand, flag.ContinueOnError)
	fs.SetOutput(stderr)
	guest := fs.String("guest", "", "guest IP address")
	ready := fs.String("ready", "", "file created once the forwards are bound")
	var fws forwardFlags
	fs.Var(&fws, "forward", "host:guest[/proto], repeatable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *guest == "" || len(fws) == 0 {
		return errors.New("portfwd: -guest and at least one -forward are required")
	}
	f, err := Start(fws, func() (string, error) { return *guest, nil })
	if err != nil {
		return err
	}
	defer f.Close()
	if *ready != "" {
		if err := os.WriteFile(*ready, []byte("ok\n"), 0o600); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return nil
}
