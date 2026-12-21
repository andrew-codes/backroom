package remote

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Labels mark a guest as created by backroom, say who made it and when it
// expires. They are stored on the guest itself (a Proxmox tag, libvirt
// metadata), so any backroom with access to the hypervisor can find a guest
// another one leaked.
type Labels struct {
	// Owner is who created the guest: a short token, for `reap --owner`.
	Owner   string
	Created time.Time
	// Expires is when `reap` may remove the guest. Zero means never.
	Expires time.Time
	// GuestOS is OSLinux or OSWindows, so a machine that did not create the
	// guest knows how to talk to its agent. Empty on a guest created before
	// this label existed.
	GuestOS string
}

// Expired reports whether the guest is past its TTL at now.
func (l Labels) Expired(now time.Time) bool {
	return !l.Expires.IsZero() && !now.Before(l.Expires)
}

// ManagedTag marks every guest backroom created.
const ManagedTag = "backroom"

const (
	ownerPrefix   = "bk-owner-"
	createdPrefix = "bk-created-"
	expiresPrefix = "bk-expires-"
	guestOSPrefix = "bk-os-"
)

var ownerBad = regexp.MustCompile(`[^a-z0-9]+`)

// CleanOwner reduces s to the lowercase letters and digits a label can carry.
func CleanOwner(s string) string {
	s = strings.Trim(ownerBad.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 32 {
		s = strings.Trim(s[:32], "-")
	}
	return s
}

// Tags renders the labels as tags of lowercase letters, digits and dashes, the
// alphabet every hypervisor accepts.
func (l Labels) Tags() []string {
	tags := []string{ManagedTag}
	if o := CleanOwner(l.Owner); o != "" {
		tags = append(tags, ownerPrefix+o)
	}
	if !l.Created.IsZero() {
		tags = append(tags, createdPrefix+strconv.FormatInt(l.Created.Unix(), 10))
	}
	if !l.Expires.IsZero() {
		tags = append(tags, expiresPrefix+strconv.FormatInt(l.Expires.Unix(), 10))
	}
	if l.GuestOS != "" {
		tags = append(tags, guestOSPrefix+l.GuestOS)
	}
	return tags
}

// ParseTags reads labels back from tags and reports whether the guest is
// backroom's: only a guest carrying ManagedTag is.
func ParseTags(tags []string) (Labels, bool) {
	var l Labels
	managed := false
	for _, t := range tags {
		t = strings.TrimSpace(t)
		switch {
		case t == ManagedTag:
			managed = true
		case strings.HasPrefix(t, ownerPrefix):
			l.Owner = strings.TrimPrefix(t, ownerPrefix)
		case strings.HasPrefix(t, createdPrefix):
			l.Created = unixTag(strings.TrimPrefix(t, createdPrefix))
		case strings.HasPrefix(t, expiresPrefix):
			l.Expires = unixTag(strings.TrimPrefix(t, expiresPrefix))
		case strings.HasPrefix(t, guestOSPrefix):
			l.GuestOS = strings.TrimPrefix(t, guestOSPrefix)
		}
	}
	return l, managed
}

func unixTag(s string) time.Time {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

// NewLabels returns labels for a guest created at now that lives for ttl. A
// ttl of zero or less never expires.
func NewLabels(owner string, now time.Time, ttl time.Duration) Labels {
	l := Labels{Owner: CleanOwner(owner), Created: now.UTC().Truncate(time.Second)}
	if ttl > 0 {
		l.Expires = l.Created.Add(ttl)
	}
	return l
}

// String is a one-line description for messages.
func (l Labels) String() string {
	exp := "never expires"
	if !l.Expires.IsZero() {
		exp = "expires " + l.Expires.Format(time.RFC3339)
	}
	return fmt.Sprintf("owner %s, %s", orNone(l.Owner), exp)
}

func orNone(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
