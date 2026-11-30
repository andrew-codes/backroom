package remote

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// PVE publishes a VM's name and status only when the node's statistics daemon
// next runs, but its tags at once. A guest this process made a moment ago must
// still be found by name, or a second create makes a duplicate and a delete
// cannot find what it just made.
func TestProxmoxNewGuestIsFoundBeforeTheStatisticsDaemonRuns(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	spec := testSpec(t, "fresh")
	if err := c.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, spec); !errors.Is(err, ErrExists) {
		t.Fatalf("second Create = %v, want ErrExists (a duplicate would be made)", err)
	}
	g, err := c.Get(ctx, "fresh")
	if err != nil || g.State != StateStopped {
		t.Fatalf("Get = %+v, %v", g, err)
	}
	if all, err := c.List(ctx); err != nil || len(all) != 1 || all[0].Name != "fresh" || all[0].State != StateStopped {
		t.Fatalf("List = %+v, %v", all, err)
	}
	if err := c.Clone(ctx, "fresh", "fresh-c", spec.Labels); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if err := c.Clone(ctx, "fresh", "fresh-c", spec.Labels); !errors.Is(err, ErrExists) {
		t.Fatalf("second Clone = %v, want ErrExists", err)
	}
	// Once the daemon has published them, the answers are the same.
	f.statd()
	if all, err := c.List(ctx); err != nil || len(all) != 2 {
		t.Fatalf("List after the daemon ran = %+v, %v", all, err)
	}
	if err := c.Start(ctx, "fresh-c"); err != nil {
		t.Fatalf("Start of the clone: %v", err)
	}
	for _, n := range []string{"fresh-c", "fresh"} {
		if err := c.Delete(ctx, n); err != nil {
			t.Fatalf("Delete %s: %v", n, err)
		}
	}
	if len(f.vms) != 0 {
		t.Errorf("guests left: %+v", f.vms)
	}
}

// A lagging guest is completed from its config and status; templates and
// foreign VMs stay out of the listing.
func TestProxmoxLaggingGuestEdges(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	f.add(&fakeVM{name: "x", tags: "backroom", lag: true, status: "running"})
	f.add(&fakeVM{name: "t", tags: "backroom", lag: true, template: true})
	f.add(&fakeVM{name: "untagged", tags: "prod", lag: true})
	gone := f.add(&fakeVM{name: "gone", tags: "backroom", lag: true})
	gone.broken = true // its config is unreadable, as a VM destroyed mid-listing
	// A guest destroyed while the list was read has no config any more: it
	// drops out instead of failing the listing.
	all, err := c.List(ctx)
	if err != nil || len(all) != 1 || all[0].Name != "x" {
		t.Fatalf("List = %+v, %v", all, err)
	}
	gone.broken = false
	all, err = c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]State{}
	for _, g := range all {
		names[g.Name] = g.State
	}
	if names["x"] != StateRunning || len(names) != 2 || names["gone"] != StateStopped {
		t.Errorf("List = %+v (the template and the untagged VM stay out)", names)
	}
}

func TestProxmoxCloneMustCarryTheRequestedName(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	spec := testSpec(t, "src")
	if err := c.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.cloneKeepsName = true
	f.mu.Unlock()
	err := c.Clone(ctx, "src", "src-c", spec.Labels)
	if err == nil || !strings.Contains(err.Error(), `came out named "src"`) {
		t.Fatalf("Clone = %v", err)
	}
	if len(f.vms) != 1 {
		t.Errorf("the misnamed clone was left behind: %+v", f.vms)
	}
}

func TestProxmoxCloneCleansUpWhenTheReadBackFails(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	spec := testSpec(t, "src")
	if err := c.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.cloneUnreadable = true
	f.mu.Unlock()
	err := c.Clone(ctx, "src", "src-c", spec.Labels)
	if err == nil || !strings.Contains(err.Error(), "read back clone") {
		t.Fatalf("Clone = %v", err)
	}
	if len(f.vms) != 1 {
		t.Errorf("the clone was left behind after a failed read-back: %+v", f.vms)
	}
}

func TestProxmoxDeleteReportsEveryFailure(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	vm := f.add(&fakeVM{name: "doomed", tags: "backroom", status: "running"})

	f.failOps["qmstop"] = "ERROR: can't lock file"
	err := c.Delete(ctx, "doomed")
	if err == nil || !strings.Contains(err.Error(), "stop") || !strings.Contains(err.Error(), "can't lock file") || !strings.Contains(err.Error(), "vmid 100") {
		t.Fatalf("stop failure: %v", err)
	}
	delete(f.failOps, "qmstop")

	vm.status = "stopped"
	f.failOps["qmdestroy"] = "ERROR: storage 'local-lvm' is busy"
	if err := c.Delete(ctx, "doomed"); err == nil || !strings.Contains(err.Error(), "delete") || !strings.Contains(err.Error(), "is busy") || !strings.Contains(err.Error(), "vmid 100") {
		t.Fatalf("destroy failure: %v", err)
	}
	// By id the same failure is reported, not swallowed.
	g, _ := c.Get(ctx, "doomed")
	if err := c.DeleteGuest(ctx, g); err == nil || !strings.Contains(err.Error(), "is busy") {
		t.Fatalf("DeleteGuest failure: %v", err)
	}

	// A task that finished with warnings did its work.
	f.failOps["qmdestroy"] = "WARNINGS: 1"
	if err := c.Delete(ctx, "doomed"); err != nil {
		t.Fatalf("destroy with warnings: %v", err)
	}
	if len(f.vms) != 0 {
		t.Errorf("guest left: %+v", f.vms)
	}
	if err := c.Delete(ctx, "doomed"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete = %v, want ErrNotFound", err)
	}
}

func TestProxmoxDeleteByNameRefusesTwinsAndByIDRemovesOne(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	f.add(&fakeVM{name: "twin", tags: "backroom"})
	f.add(&fakeVM{name: "twin", tags: "backroom"})
	err := c.Delete(ctx, "twin")
	if err == nil || !strings.Contains(err.Error(), "2 guests are named") {
		t.Fatalf("Delete of twins: %v", err)
	}
	if len(f.vms) != 2 {
		t.Fatal("Delete touched a guest it could not tell apart")
	}
	all, err := c.List(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("List = %+v, %v", all, err)
	}
	for _, g := range all {
		if err := c.DeleteGuest(ctx, g); err != nil {
			t.Fatalf("DeleteGuest %s: %v", g.ID, err)
		}
	}
	if len(f.vms) != 0 {
		t.Errorf("left: %+v", f.vms)
	}
}
