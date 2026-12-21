package remote

import (
	"strings"
	"testing"
	"time"
)

func TestLabelsRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewLabels("CI Runner 4!", now, 2*time.Hour)
	tags := l.Tags()
	if tags[0] != ManagedTag {
		t.Fatalf("tags = %v", tags)
	}
	for _, tag := range tags {
		if strings.ToLower(tag) != tag || strings.ContainsAny(tag, " ;,_") {
			t.Errorf("tag %q uses characters a hypervisor may refuse", tag)
		}
	}
	got, managed := ParseTags(append([]string{" unrelated "}, tags...))
	if !managed || got.Owner != "ci-runner-4" || !got.Created.Equal(now) || !got.Expires.Equal(now.Add(2*time.Hour)) {
		t.Errorf("ParseTags = %+v, %v", got, managed)
	}
	if got.Expired(now) || !got.Expired(now.Add(2*time.Hour)) || !got.Expired(now.Add(3*time.Hour)) {
		t.Error("Expired boundary")
	}
	if !strings.Contains(l.String(), "ci-runner-4") || !strings.Contains(l.String(), "expires") {
		t.Errorf("String = %q", l.String())
	}
}

// Intent: a machine that did not create a guest learns its OS from the guest's
// tags, so it can copy into a Windows guest whose serial port loses long lines.
func TestGuestOSLabelRoundTrips(t *testing.T) {
	for _, os := range []string{OSLinux, OSWindows} {
		l := NewLabels("ann", time.Unix(1_700_000_000, 0), time.Hour)
		l.GuestOS = os
		got, managed := ParseTags(l.Tags())
		if !managed || got != l {
			t.Errorf("ParseTags(%v) = %+v, %v, want %+v", l.Tags(), got, managed, l)
		}
	}
}

func TestLabelsEdgeCases(t *testing.T) {
	if _, managed := ParseTags([]string{"prod", "bk-owner-ann"}); managed {
		t.Error("a guest without the backroom tag is not ours")
	}
	l := NewLabels("", time.Unix(5, 0), 0)
	if !l.Expires.IsZero() || l.Expired(time.Unix(1<<40, 0)) {
		t.Error("no TTL means it never expires")
	}
	if tags := l.Tags(); len(tags) != 2 {
		t.Errorf("tags = %v", tags)
	}
	if !strings.Contains(l.String(), "never expires") || !strings.Contains(l.String(), "unknown") {
		t.Errorf("String = %q", l.String())
	}
	bad, _ := ParseTags([]string{ManagedTag, "bk-created-x", "bk-expires--4", "bk-expires-0"})
	if !bad.Created.IsZero() || !bad.Expires.IsZero() {
		t.Errorf("garbage timestamps = %+v", bad)
	}
	long := CleanOwner(strings.Repeat("a", 50) + "-")
	if len(long) != 32 || CleanOwner("---") != "" {
		t.Errorf("CleanOwner = %q", long)
	}
}
