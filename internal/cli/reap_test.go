package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/backend"
)

type reapBackend struct {
	backend.Backend
	got  []backend.Reaped
	err  error
	opts backend.ReapOptions
}

func (r *reapBackend) Reap(_ context.Context, o backend.ReapOptions) ([]backend.Reaped, error) {
	r.opts = o
	return r.got, r.err
}

func reapDeps(b backend.Backend) Deps {
	return Deps{Backend: func() (backend.Backend, error) { return b, nil }}
}

func TestReapTextAndFlags(t *testing.T) {
	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	rb := &reapBackend{Backend: backend.NewStub("x"), got: []backend.Reaped{
		{Driver: "proxmox", Name: "old", Owner: "ann", Expires: exp, Expired: true, Deleted: true},
		{Driver: "libvirt", Name: "forever", Deleted: false},
	}}
	code, out, errText := execWith(t, reapDeps(rb), "reap", "--owner", "ann", "--dry-run")
	if code != ExitOK || errText != "" {
		t.Fatalf("code %d, err %q", code, errText)
	}
	if !rb.opts.DryRun || rb.opts.Owner != "ann" || rb.opts.All {
		t.Errorf("opts = %+v", rb.opts)
	}
	for _, want := range []string{"DRIVER", "proxmox", "old", "ann", "(expired)", "would delete", "never", "-"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	rb.opts = backend.ReapOptions{}
	_, out, _ = execWith(t, reapDeps(rb), "reap")
	if !strings.Contains(out, "deleted") || !strings.Contains(out, "kept") {
		t.Errorf("real run output:\n%s", out)
	}
}

func TestReapJSONAndEmpty(t *testing.T) {
	rb := &reapBackend{Backend: backend.NewStub("x")}
	code, out, _ := execWith(t, reapDeps(rb), "-o", "json", "reap", "--dry-run")
	var doc struct {
		DryRun bool             `json:"dry_run"`
		Guests []backend.Reaped `json:"guests"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != ExitOK || !doc.DryRun || doc.Guests == nil || len(doc.Guests) != 0 {
		t.Errorf("json = %q (%v), code %d", out, err, code)
	}
	_, out, _ = execWith(t, reapDeps(rb), "reap")
	if strings.TrimSpace(out) != "no leaked guests" {
		t.Errorf("empty = %q", out)
	}
}

func TestReapOwnerIsNormalized(t *testing.T) {
	rb := &reapBackend{Backend: backend.NewStub("x")}
	if code, _, errText := execWith(t, reapDeps(rb), "reap", "--owner", "CI_Bot", "--dry-run"); code != ExitOK {
		t.Fatalf("code %d, %q", code, errText)
	}
	if rb.opts.Owner != "ci-bot" {
		t.Errorf("owner = %q, want the label form ci-bot", rb.opts.Owner)
	}
	rb.opts = backend.ReapOptions{Owner: "untouched"}
	code, _, errText := execWith(t, reapDeps(rb), "reap", "--owner", "!!!", "--all")
	if code != ExitError || !strings.Contains(errText, "--owner") || rb.opts.Owner != "untouched" {
		t.Errorf("an owner that cleans to nothing must not sweep everyone: code %d, %q, opts %+v", code, errText, rb.opts)
	}
}

func TestReapErrors(t *testing.T) {
	// --all without --owner is refused before anything is deleted.
	rb := &reapBackend{Backend: backend.NewStub("x")}
	code, _, errText := execWith(t, reapDeps(rb), "reap", "--all")
	if code != ExitError || !strings.Contains(errText, "--owner") {
		t.Errorf("--all alone: code %d, %q", code, errText)
	}
	// A backend without Reap says so, with the not-implemented exit code.
	code, _, errText = execWith(t, reapDeps(backend.NewStub("vz")), "reap")
	if code != ExitNotImplemented || !strings.Contains(errText, "no remote guests") {
		t.Errorf("no reaper: code %d, %q", code, errText)
	}
	// A failed delete is shown in the table and fails the command.
	rb = &reapBackend{Backend: backend.NewStub("x"), got: []backend.Reaped{{Driver: "proxmox", Name: "stuck", Error: "locked"}}}
	code, out, _ := execWith(t, reapDeps(rb), "reap")
	if code != ExitError || !strings.Contains(out, "failed: locked") {
		t.Errorf("failed delete: code %d, %q", code, out)
	}
	// A sweep error still shows what was reaped.
	rb = &reapBackend{Backend: backend.NewStub("x"), got: []backend.Reaped{{Driver: "proxmox", Name: "gone", Deleted: true}}, err: errors.New("libvirt: down")}
	code, out, errText = execWith(t, reapDeps(rb), "reap")
	if code != ExitError || !strings.Contains(out, "gone") || !strings.Contains(errText, "libvirt: down") {
		t.Errorf("sweep error: code %d, %q, %q", code, out, errText)
	}
	// A backend that cannot be built.
	d := Deps{Backend: func() (backend.Backend, error) { return nil, errors.New("no backend") }}
	if code, _, _ := execWith(t, d, "reap"); code != ExitError {
		t.Errorf("code %d", code)
	}
}

func TestNotSupportedExitCode(t *testing.T) {
	code, _, errText := execWith(t, Deps{Backend: func() (backend.Backend, error) {
		return nil, errors.Join(errors.New("screenshot"), backend.ErrNotSupported)
	}}, "-o", "json", "ls")
	if code != ExitError || !strings.Contains(errText, `"not_supported"`) {
		t.Errorf("code %d, %q", code, errText)
	}
}
