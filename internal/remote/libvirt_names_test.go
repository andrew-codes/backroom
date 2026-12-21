package remote

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests hold the driver to one report: a Windows guest named over 18
// characters did not start on libvirt, while backroom accepts names of 63.

// maxGuestName is the longest name backroom accepts, a DNS label.
const maxGuestName = 63

func TestLibvirtStartsAWindowsGuestWhateverItsNameLength(t *testing.T) {
	l, _ := newTestLibvirt(t)
	ctx := t.Context()
	spec := libvirtSpec(t, "source")
	spec.GuestOS = OSWindows
	if err := l.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= maxGuestName; n++ {
		spec.Name = strings.Repeat("a", n)
		if err := l.Create(ctx, spec); err != nil {
			t.Fatalf("create with a name of %d characters: %v", n, err)
		}
		if err := l.Start(ctx, spec.Name); err != nil {
			t.Errorf("start with a name of %d characters: %v", n, err)
		}
		branch := strings.Repeat("b", n)
		if err := l.Clone(ctx, "source", branch, spec.Labels); err != nil {
			t.Fatalf("branch with a name of %d characters: %v", n, err)
		}
		if err := l.Start(ctx, branch); err != nil {
			t.Errorf("start a branch with a name of %d characters: %v", n, err)
		}
	}
}

// guestNames makes the names of guests that share one host: a few stems, as
// jobs and scripts make them, each with several endings, so that many names
// start alike and differ only where a domain name may be cut.
func guestNames(rng *rand.Rand) []string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	word := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = letters[rng.IntN(len(letters))]
		}
		return string(b)
	}
	var names []string
	for range 2 {
		stem := word(1 + rng.IntN(30))
		if rng.IntN(2) == 0 {
			stem = fmt.Sprintf("bkv-%d-%d", rng.IntN(1<<22), 1797285075+rng.IntN(1000))
		}
		for _, end := range []string{"", "-b", "-" + word(1), "-" + word(1+rng.IntN(20)), word(maxGuestName - len(stem))} {
			if name := stem + end; !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func TestLibvirtKeepsEachGuestUnderItsOwnName(t *testing.T) {
	const hosts, seed = 100, 10
	rng := rand.New(rand.NewPCG(seed, 0))
	ctx := t.Context()
	base := libvirtSpec(t, "base")
	for host := range hosts {
		l, f := newTestLibvirt(t)
		// Each guest gets a creation time of its own, so one answering for
		// another shows.
		created := map[string]time.Time{}
		for i, name := range guestNames(rng) {
			spec := base
			spec.Name = name
			spec.GuestOS = []string{OSLinux, OSWindows}[rng.IntN(2)]
			created[name] = time.Unix(1700000000+int64(i), 0).UTC()
			spec.Labels = NewLabels("ci", created[name], time.Hour)
			if err := l.Create(ctx, spec); err != nil {
				t.Fatalf("host %d: create %s guest %q: %v", host, spec.GuestOS, name, err)
			}
			for _, spec.GuestOS = range []string{OSLinux, OSWindows} {
				if err := l.Create(ctx, spec); !errors.Is(err, ErrExists) {
					t.Fatalf("host %d: a second, %s guest %q: %v", host, spec.GuestOS, name, err)
				}
			}
		}
		for len(created) > 0 {
			listed, err := l.List(ctx)
			if err != nil || len(listed) != len(created) {
				t.Fatalf("host %d: %d guests listed, %d exist: %v", host, len(listed), len(created), err)
			}
			for _, g := range listed {
				want, ok := created[g.Name]
				if !ok || !g.Labels.Created.Equal(want) {
					t.Fatalf("host %d: listed %q created %s, want %s", host, g.Name, g.Labels.Created, want)
				}
				if got, err := l.Get(ctx, g.Name); err != nil || got.ID != g.ID {
					t.Fatalf("host %d: Get(%q) = %+v, %v, want domain %q", host, g.Name, got, err, g.ID)
				}
			}
			// By name as `down` does, or by ID as `reap` does.
			gone := listed[rng.IntN(len(listed))]
			if rng.IntN(2) == 0 {
				err = l.Delete(ctx, gone.Name)
			} else {
				err = l.DeleteGuest(ctx, gone)
			}
			if err != nil {
				t.Fatalf("host %d: delete %q: %v", host, gone.Name, err)
			}
			delete(created, gone.Name)
			if _, err := l.Get(ctx, gone.Name); !errors.Is(err, ErrNotFound) {
				t.Fatalf("host %d: %q after its delete: %v", host, gone.Name, err)
			}
		}
		for vol := range f.vols {
			if vol != "backroom-abababababababab.qcow2" {
				t.Fatalf("host %d: volume %q left with no guest", host, vol)
			}
		}
	}
}

// A guest outlives the backroom that made it, so another version has to look
// for it under the same domain name.
func TestLibvirtDomainNamesStayTheSameAcrossVersions(t *testing.T) {
	for _, tt := range []struct{ guestOS, name, domain string }{
		{OSWindows, "winshot-eighteen-c", "backroom-winshot-eighteen-c"},
		// The hash is the start of `printf %s <name> | sha256sum`.
		{OSWindows, "winshot-nineteen-ch", "backroom-winshot.2622f74cca"},
		{OSWindows, "bkv-2114955-1797285075", "backroom-bkv-211.a611633757"},
		{OSLinux, "bkv-2114955-1797285075", "backroom-bkv-2114955-1797285075"},
	} {
		l, f := newTestLibvirt(t)
		spec := libvirtSpec(t, tt.name)
		spec.GuestOS = tt.guestOS
		if err := l.Create(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		if f.domains[tt.domain] == nil {
			t.Errorf("%s guest %q has domain %q, want %q", tt.guestOS, tt.name, slices.Collect(maps.Keys(f.domains)), tt.domain)
		}
	}
}

// Whoever can define a domain on the hypervisor writes its description, and
// backroom uses a guest's name in file paths.
func TestLibvirtIgnoresANameTagOfAnotherDomain(t *testing.T) {
	outside := "winshot-/../../../../home/user"
	for _, tt := range []struct{ domain, tag, want string }{
		{"backroom-intruder", "bkv-2114955-1797285075", "intruder"},
		{"backroom-bkv-211.a611633757", "someone-elses-long-name", "bkv-211.a611633757"},
		{libvirtDomainFor(outside, true), outside, strings.TrimPrefix(libvirtDomainFor(outside, true), "backroom-")},
	} {
		l, f := newTestLibvirt(t)
		f.domains[tt.domain] = &fakeDom{state: "running", xml: "<domain><name>" + tt.domain + "</name><description>backroom-tags: backroom bk-owner-eve bk-name-" + tt.tag + "</description></domain>"}
		gs, err := l.List(t.Context())
		if err != nil || len(gs) != 1 || gs[0].Name != tt.want {
			t.Errorf("domain %q tagged %q is listed as %+v, %v; want %q", tt.domain, tt.tag, gs, err, tt.want)
		}
		if g, err := l.Get(t.Context(), "bkv-2114955-1797285075"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get found %+v, %v on a host without that guest", g, err)
		}
	}
}
