//go:build !windows

package agent

import (
	"context"
	"os"
	"os/user"
	"strings"
	"testing"
)

func TestExecUser(t *testing.T) {
	c := serveOn(t)
	ctx := context.Background()
	cur, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	// Running as the current user needs no privilege on any host.
	r, err := c.Exec(ctx, []string{"sh", "-c", `id -u; echo "$USER"`}, nil, "", cur.Uid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(r.Stdout), cur.Uid+"\n"+cur.Username) {
		t.Errorf("stdout = %q", r.Stdout)
	}
	// A request's own env wins over the user's defaults.
	r, err = c.Exec(ctx, []string{"sh", "-c", `echo "$HOME"`}, map[string]string{"HOME": "/custom"}, "", cur.Username)
	if err != nil || string(r.Stdout) != "/custom\n" {
		t.Errorf("HOME: %q, %v", r.Stdout, err)
	}
	for _, bad := range []string{"no-such-user-xyz", "4294967299"} {
		if _, err := c.Exec(ctx, []string{"true"}, nil, "", bad); err == nil || !strings.Contains(err.Error(), "user") {
			t.Errorf("user %q: err = %v", bad, err)
		}
	}
	if os.Geteuid() == 0 {
		r, err := c.Exec(ctx, []string{"id", "-u"}, nil, "", "65534")
		if err != nil || strings.TrimSpace(string(r.Stdout)) != "65534" {
			t.Errorf("uid 65534: %q, %v", r.Stdout, err)
		}
	}
}
