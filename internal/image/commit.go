package image

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
)

// Has reports whether a bundle with the given manifest digest was committed by
// a verified registry pull and is stored. A directory that image import made
// under an archive digest has no marker and does not count, so a registry pull
// never reuses it as a verified image.
func (s Store) Has(digest string) bool {
	m := digestPattern.FindStringSubmatch(digest)
	if m == nil || !dirExists(filepath.Join(s.Root, "blobs", m[1])) {
		return false
	}
	_, err := os.Stat(s.verifiedMarker(m[1]))
	return err == nil
}

func (s Store) verifiedMarker(hex string) string {
	return filepath.Join(s.Root, "verified", hex)
}

// PullDir returns the staging directory for a registry pull of the bundle
// with the given manifest digest, creating it. The path depends only on the
// digest, so a pull that was interrupted finds its earlier work and resumes.
func (s Store) PullDir(digest string) (string, error) {
	m := digestPattern.FindStringSubmatch(digest)
	if m == nil {
		return "", fmt.Errorf("invalid digest %q", digest)
	}
	dir := filepath.Join(s.Root, "tmp", "pull-"+m[1])
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	return dir, nil
}

// Commit validates the bundle directory staged and moves it into the store as
// digest, then points name:tag at it (when tag is not empty). The caller has
// already verified every file against the registry digests. A failed commit
// leaves nothing in the store.
func (s Store) Commit(staged, digest, name, tag string) (Entry, error) {
	m := digestPattern.FindStringSubmatch(digest)
	if m == nil {
		return Entry{}, fmt.Errorf("invalid digest %q", digest)
	}
	if p := (config.ImageRef{Name: name, Tag: tagOrLatest(tag), Digest: digest}).Validate(); len(p) > 0 {
		return Entry{}, errors.New(strings.Join(p, "; "))
	}
	if _, err := LoadManifest(staged); err != nil {
		return Entry{}, err
	}
	blob := filepath.Join(s.Root, "blobs", m[1])
	if !s.Has(digest) {
		if err := os.MkdirAll(filepath.Dir(blob), 0o750); err != nil {
			return Entry{}, err
		}
		if err := os.RemoveAll(blob); err != nil {
			return Entry{}, err
		}
		if err := os.Rename(staged, blob); err != nil {
			return Entry{}, fmt.Errorf("store image: %w", err)
		}
		marker := s.verifiedMarker(m[1])
		if err := os.MkdirAll(filepath.Dir(marker), 0o750); err != nil {
			return Entry{}, err
		}
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			return Entry{}, err
		}
	}
	if tag != "" {
		if err := s.writeRef(name, tag, digest); err != nil {
			return Entry{}, err
		}
	}
	return Entry{Name: name, Tag: tag, Digest: digest, Size: dirSize(blob)}, nil
}

func tagOrLatest(tag string) string {
	if tag == "" {
		return "latest"
	}
	return tag
}

// Tag points name:tag at a bundle already in the store (tag may be empty, which
// only reports the entry) and returns its entry.
func (s Store) Tag(name, tag, digest string) (Entry, error) {
	m := digestPattern.FindStringSubmatch(digest)
	if m == nil || !dirExists(filepath.Join(s.Root, "blobs", m[1])) {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, digest)
	}
	if tag != "" {
		if err := s.writeRef(name, tag, digest); err != nil {
			return Entry{}, err
		}
	}
	return Entry{Name: name, Tag: tag, Digest: digest, Size: dirSize(filepath.Join(s.Root, "blobs", m[1]))}, nil
}
