package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
)

// readySleep pauses between probe attempts; tests replace it.
var readySleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// readyResult describes a finished readiness wait.
type readyResult struct {
	Ready    bool          `json:"ready"`
	Attempts int           `json:"attempts"`
	Elapsed  time.Duration `json:"-"`
}

// waitReady runs the definition's ready probe in the guest until it exits 0.
// Without a probe the guest is ready as soon as its agent answers, which `up`
// has already waited for. It fails after r.Retries failed attempts, naming the
// last failure, or as soon as ctx ends.
func waitReady(ctx context.Context, b backend.Backend, name string, r *config.Ready) (readyResult, error) {
	if r == nil {
		return readyResult{Ready: true}, nil
	}
	start := time.Now()
	var last string
	for attempt := 1; ; attempt++ {
		code, detail := probeOnce(ctx, b, name, r)
		if err := ctx.Err(); err != nil {
			return readyResult{Attempts: attempt}, err
		}
		if code == 0 && detail == "" {
			return readyResult{Ready: true, Attempts: attempt, Elapsed: time.Since(start)}, nil
		}
		last = detail
		if attempt >= r.Retries {
			return readyResult{Attempts: attempt, Elapsed: time.Since(start)}, fmt.Errorf(
				"vm %q was not ready: probe %q failed %d times over %s; last attempt: %s",
				name, strings.Join(r.Command, " "), attempt, time.Since(start).Round(time.Millisecond), last)
		}
		if err := readySleep(ctx, time.Duration(r.Interval)); err != nil {
			return readyResult{Attempts: attempt}, err
		}
	}
}

// probeOnce runs the probe command once. The probe never gets the definition's
// secrets (decision 0025). A non-empty detail means it failed.
func probeOnce(ctx context.Context, b backend.Backend, name string, r *config.Ready) (int, string) {
	actx, cancel := context.WithTimeout(ctx, time.Duration(r.Timeout))
	defer cancel()
	res, err := b.Exec(actx, name, backend.ExecRequest{Command: r.Command, SkipSecrets: true})
	switch {
	case err != nil && actx.Err() != nil && ctx.Err() == nil:
		return -1, fmt.Sprintf("no answer within %s", time.Duration(r.Timeout))
	case err != nil:
		return -1, err.Error()
	case res.ExitCode != 0:
		d := fmt.Sprintf("exit code %d", res.ExitCode)
		if msg := strings.TrimSpace(string(res.Stderr)); msg != "" {
			d += ": " + msg
		}
		return res.ExitCode, d
	}
	return 0, ""
}
