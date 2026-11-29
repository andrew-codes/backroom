package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/andrew-codes/backroom/internal/remote"
)

// ReapOptions selects which remote guests Reap acts on.
type ReapOptions struct {
	// Owner limits the sweep to guests of this owner. Empty means every owner,
	// which is what removes guests another machine leaked.
	Owner string
	// All also takes guests that have not expired. Without it only guests past
	// their TTL, or labelled without one that has passed, are taken.
	All bool
	// DryRun lists what would be removed and removes nothing.
	DryRun bool
}

// Reaped is one guest a sweep found.
type Reaped struct {
	Driver  string    `json:"driver"`
	Name    string    `json:"name"`
	Owner   string    `json:"owner,omitempty"`
	Created time.Time `json:"created,omitzero"`
	Expires time.Time `json:"expires,omitzero"`
	// Expired is true when the guest was past its TTL.
	Expired bool `json:"expired"`
	// Deleted is true once the guest is gone; always false on a dry run.
	Deleted bool `json:"deleted"`
	// Error says why a delete failed.
	Error string `json:"error,omitempty"`
}

// Reaper is implemented by drivers whose guests can outlive the process that
// made them, so they can be swept up later.
type Reaper interface {
	// Reap finds the backroom guests on the hypervisor that opts selects and,
	// unless opts.DryRun, deletes them. A guest that fails to delete is reported
	// with its error and the sweep goes on.
	Reap(ctx context.Context, opts ReapOptions) ([]Reaped, error)
}

// Reap implements Reaper over the hypervisor's backroom label: it does not
// look at the local records, so it removes guests made by other machines.
func (b *remoteBackend) Reap(ctx context.Context, opts ReapOptions) ([]Reaped, error) {
	gs, err := b.host.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list %s guests: %w", b.kind, err)
	}
	now := b.now()
	var out []Reaped
	for _, g := range gs {
		if opts.Owner != "" && g.Labels.Owner != opts.Owner {
			continue
		}
		expired := g.Labels.Expired(now)
		if !expired && !opts.All {
			continue
		}
		r := Reaped{Driver: b.kind, Name: g.Name, Owner: g.Labels.Owner, Created: g.Labels.Created, Expires: g.Labels.Expires, Expired: expired}
		if !opts.DryRun {
			if err := b.host.Delete(ctx, g.Name); err != nil && !errors.Is(err, remote.ErrNotFound) {
				r.Error = err.Error()
			} else {
				r.Deleted = true
				_ = os.RemoveAll(b.dir(g.Name))
			}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
