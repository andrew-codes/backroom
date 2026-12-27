package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Decision 0080 relies on this: a host that stops a macOS guest hangs up on a
// halt that flushes the disks for longer than the host waits for an answer, and
// the guest must still go down.
func TestExecOutlivesAHostThatHangsUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	c, wait := serveSessions(t)
	dir := t.TempDir()
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	ctx, hangUp := context.WithTimeout(context.Background(), 30*time.Second)
	defer hangUp()
	go func() {
		for !exists("started") && ctx.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		hangUp()
	}()
	const script = `cd "$0"; : >started; until [ -e left ]; do sleep 0.05; done; : >finished`
	if _, err := c.Exec(ctx, []string{"sh", "-c", script, dir}, nil, "", ""); err == nil {
		t.Fatal("the host got an answer, so it did not hang up on a running command")
	}
	if err := os.WriteFile(filepath.Join(dir, "left"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wait()
	if !exists("started") || !exists("finished") {
		t.Errorf("started %t, finished %t after the host hung up", exists("started"), exists("finished"))
	}
}
