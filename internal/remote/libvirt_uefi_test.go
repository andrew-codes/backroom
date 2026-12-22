package remote

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests hold the driver to one report: on libvirt a branch named its
// source's UEFI variable file, so both guests' QEMU wrote one file, and
// removing the branch deleted the file its source still used.

// uefiGuest is a guest of one run of the check below and where it came from.
type uefiGuest struct {
	name, dom string
	parent    *uefiGuest
	// older is a branch made the way backroom made them before this check: it
	// names its source's UEFI variable file.
	older bool
}

// olderBranch defines name as a branch of src the way backroom did before a
// branch got its own UEFI variable file: the source's definition with a new
// name, labels and disk, and the source's file.
func olderBranch(f *fakeVirsh, src *uefiGuest, name string) *uefiGuest {
	def := f.domains[src.dom].xml
	dom := libvirtDomainFor(name, libvirtHasTPM([]byte(def)))
	def = strings.Replace(def, "<name>"+src.dom+"</name>", "<name>"+dom+"</name>", 1)
	def = fakeDescRe.ReplaceAllString(def, "<description>"+libvirtTagsPrefix+libvirtTags(name, dom, NewLabels("ci", time.Unix(1700000000, 0), time.Hour))+"</description>")
	def = strings.ReplaceAll(def, "/pool/"+libvirtGuestVol(src.dom), "/pool/"+libvirtGuestVol(dom))
	f.vols[libvirtGuestVol(dom)] = ""
	f.domains[dom] = &fakeDom{xml: def, state: "shut off"}
	return &uefiGuest{name: name, dom: dom, parent: src, older: true}
}

// copy is a second host in the state of f, for a check that tries several
// next steps from one state.
func (f *fakeVirsh) copy() *fakeVirsh {
	c := *f
	c.calls = nil
	c.domains = make(map[string]*fakeDom, len(f.domains))
	for n, d := range f.domains {
		dc := *d
		c.domains[n] = &dc
	}
	c.vols = maps.Clone(f.vols)
	c.uefiVars = maps.Clone(f.uefiVars)
	return &c
}

// uefiHost is a host in one state of the check below, and how it got there.
type uefiHost struct {
	f      *fakeVirsh
	guests []*uefiGuest // oldest first
	steps  []string
}

func TestLibvirtGivesEachBranchItsOwnUEFIVariables(t *testing.T) {
	// Every sequence of 5 steps on a host with at most 3 guests at a time. A
	// step ups a new guest (Windows or arm64 Linux, which both boot UEFI),
	// branches a guest as this backroom does or as an older one did, or downs a
	// guest.
	const steps, maxGuests = 5, 3
	ctx := t.Context()
	base := libvirtSpec(t, "base")
	sequences := 0
	var explore func(h uefiHost)
	explore = func(h uefiHost) {
		if len(h.steps) == steps {
			sequences++
			return
		}
		var next []string
		if len(h.guests) < maxGuests {
			next = append(next, "up windows", "up arm64")
			for i := range h.guests {
				next = append(next, fmt.Sprint("branch ", i), fmt.Sprint("older branch ", i))
			}
		}
		for i := range h.guests {
			next = append(next, fmt.Sprint("down ", i))
		}
		for _, step := range next {
			f := h.f.copy()
			l := NewLibvirt(libvirtProfile(), f)
			guests := slices.Clone(h.guests)
			made := fmt.Sprint(len(h.steps) + 1)
			seq := append(slices.Clone(h.steps), step)
			op, at, _ := strings.Cut(step, " ")
			if op == "older" {
				op, at, _ = strings.Cut(at, " ")
				op = "older " + op
			}
			if strings.HasPrefix(step, "up ") {
				at = ""
			}
			i, _ := strconv.Atoi(at)
			var err error
			switch op {
			case "up":
				spec := base
				spec.Name, spec.GuestOS = "windows-guest-with-a-long-name-"+made, OSWindows
				if step == "up arm64" {
					spec.Name, spec.GuestOS, spec.Arch = "arm-"+made, OSLinux, ArchARM64
				}
				if err = l.Create(ctx, spec); err == nil {
					err = l.Start(ctx, spec.Name)
				}
				g, _ := l.Get(ctx, spec.Name)
				guests = append(guests, &uefiGuest{name: spec.Name, dom: g.ID})
			case "branch":
				src := guests[i]
				name := src.name + "-b" + made
				if err = l.Stop(ctx, src.name); err == nil {
					err = l.Clone(ctx, src.name, name, base.Labels)
				}
				if err == nil {
					err = l.Start(ctx, name)
				}
				g, _ := l.Get(ctx, name)
				guests = append(guests, &uefiGuest{name: name, dom: g.ID, parent: src})
			case "older branch":
				src := guests[i]
				if err = l.Stop(ctx, src.name); err == nil {
					g := olderBranch(f, src, src.name+"-o"+made)
					guests = append(guests, g)
					err = l.Start(ctx, g.name)
				}
			case "down":
				gone := guests[i]
				before := maps.Clone(f.uefiVars)
				guests = slices.Delete(guests, i, i+1)
				if err = l.Delete(ctx, gone.name); err != nil {
					break
				}
				own := fakeUEFIVarsDir + "/" + gone.dom + "_VARS.fd"
				if f.uefiVars[own] {
					t.Fatalf("%v: down %s left its own UEFI variable file %s", seq, gone.name, own)
				}
				for _, g := range guests {
					file := f.domains[g.dom].uefiVars()
					// The one case this change leaves as it was: a branch an
					// older backroom made shares its source's file, and
					// removing that source deletes it.
					if g.older && file == own {
						continue
					}
					if before[file] && !f.uefiVars[file] {
						t.Fatalf("%v: down %s deleted %s, which %s still names", seq, gone.name, file, g.name)
					}
				}
			}
			if err != nil {
				t.Fatalf("%v: %v", seq, err)
			}
			// Every guest but an older branch names a file of its own.
			owner := map[string]string{}
			for _, g := range guests {
				file := f.domains[g.dom].uefiVars()
				if file == "" {
					t.Fatalf("%v: %s names no UEFI variable file", seq, g.name)
				}
				if g.older {
					continue
				}
				if other, ok := owner[file]; ok {
					t.Fatalf("%v: %s and %s both name %s", seq, other, g.name, file)
				}
				owner[file] = g.name
			}
			explore(uefiHost{f: f, guests: guests, steps: seq})
		}
	}
	explore(uefiHost{f: newFakeVirsh()})
	t.Logf("%d sequences of %d steps", sequences, steps)
}
