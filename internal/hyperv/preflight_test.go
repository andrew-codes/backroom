package hyperv

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fixedRunner struct {
	out    string
	err    error
	script string
}

func (f *fixedRunner) Run(_ context.Context, script string) ([]byte, error) {
	f.script = script
	return []byte(f.out), f.err
}

func TestRunPreflight(t *testing.T) {
	r := &fixedRunner{out: `{"service_running":true,"can_manage":false}`}
	p, err := RunPreflight(context.Background(), r)
	if err != nil || !p.ServiceRunning || p.CanManage {
		t.Fatalf("got %+v, %v", p, err)
	}
	if !strings.Contains(r.script, "vmms") || !strings.Contains(r.script, "S-1-5-32-578") {
		t.Errorf("script does not check the service and group: %s", r.script)
	}
}

func TestRunPreflightErrors(t *testing.T) {
	if _, err := RunPreflight(context.Background(), &fixedRunner{err: errors.New("boom")}); err == nil {
		t.Error("runner error not returned")
	}
	if _, err := RunPreflight(context.Background(), &fixedRunner{out: "not json"}); err == nil {
		t.Error("bad output accepted")
	}
}
