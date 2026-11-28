// Package ipsw downloads and caches macOS restore images (IPSW files) and
// verifies their SHA-256 digest. It is pure Go and unit-tested on every OS.
//
// Apple publishes no SHA-256 for restore images, so the digest is computed
// while downloading and recorded in the cache index (trust on first use). A
// caller that knows the expected digest passes it as Want and a mismatch fails
// the fetch. A cached file is re-hashed before every reuse.
package ipsw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrDigestMismatch is returned when a file does not match the expected digest.
var ErrDigestMismatch = errors.New("restore image digest mismatch")

// Entry is one cached restore image.
type Entry struct {
	// Path is the cached file, named <sha256>.ipsw.
	Path   string
	SHA256 string
	Size   int64
	// Cached is true when no download was needed.
	Cached bool
}

// Progress receives bytes done and total (total is -1 if unknown).
type Progress func(done, total int64)

// Cache is a directory of restore images.
type Cache struct {
	Dir    string
	Client *http.Client
	mu     sync.Mutex
}

func (c *Cache) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return http.DefaultClient
}

// ValidDigest reports whether s is a 64-character lowercase hex SHA-256.
func ValidDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && s == strings.ToLower(s)
}

// Path returns the cache path for a digest.
func (c *Cache) Path(digest string) string { return filepath.Join(c.Dir, digest+".ipsw") }

// HashFile returns the SHA-256 of path.
func HashFile(path string) (string, int64, error) {
	f, err := os.Open(path) //nolint:gosec // caller-provided path is the point
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Lookup returns the cached entry for digest after re-hashing it, or
// os.ErrNotExist.
func (c *Cache) Lookup(digest string) (Entry, error) {
	if !ValidDigest(digest) {
		return Entry{}, fmt.Errorf("invalid sha256 %q", digest)
	}
	p := c.Path(digest)
	got, n, err := HashFile(p)
	if err != nil {
		return Entry{}, err
	}
	if got != digest {
		_ = os.Remove(p)
		return Entry{}, fmt.Errorf("%w: cached %s hashes to %s (removed)", ErrDigestMismatch, filepath.Base(p), got)
	}
	return Entry{Path: p, SHA256: got, Size: n, Cached: true}, nil
}

// Import copies a local restore image into the cache. want may be empty.
func (c *Cache) Import(src, want string) (Entry, error) {
	if want != "" && !ValidDigest(want) {
		return Entry{}, fmt.Errorf("invalid sha256 %q", want)
	}
	if want != "" {
		if e, err := c.Lookup(want); err == nil {
			return e, nil
		}
	}
	in, err := os.Open(src) //nolint:gosec // user-provided path
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = in.Close() }()
	return c.store(in, want, -1, nil)
}

// Fetch returns the restore image at url, downloading it if no cached file
// has digest want. If want is empty the url is always downloaded (Apple's
// URLs change per build, so the download is the only way to learn the digest)
// unless the cache index already maps this url.
func (c *Cache) Fetch(ctx context.Context, url, want string, progress Progress) (Entry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if want != "" {
		if !ValidDigest(want) {
			return Entry{}, fmt.Errorf("invalid sha256 %q", want)
		}
		if e, err := c.Lookup(want); err == nil {
			return e, nil
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrDigestMismatch) {
			return Entry{}, err
		}
	} else if d := c.indexed(url); d != "" {
		if e, err := c.Lookup(d); err == nil {
			return e, nil
		}
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return Entry{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return Entry{}, err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Entry{}, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	e, err := c.store(resp.Body, want, resp.ContentLength, progress)
	if err != nil {
		return Entry{}, err
	}
	e.Cached = false
	if err := c.record(url, e.SHA256); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// store streams r into the cache, hashing as it goes, and renames the result
// to <sha256>.ipsw only if it matches want (when given) and the length.
func (c *Cache) store(r io.Reader, want string, total int64, progress Progress) (Entry, error) {
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return Entry{}, err
	}
	tmp, err := os.CreateTemp(c.Dir, "download-*.partial")
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	var done int64
	buf := make([]byte, 1<<20)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			if _, err := tmp.Write(buf[:n]); err != nil {
				_ = tmp.Close()
				return Entry{}, err
			}
			done += int64(n)
			if progress != nil {
				progress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = tmp.Close()
			return Entry{}, rerr
		}
	}
	if err := tmp.Close(); err != nil {
		return Entry{}, err
	}
	if total >= 0 && done != total {
		return Entry{}, fmt.Errorf("download truncated: got %d of %d bytes", done, total)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && got != want {
		return Entry{}, fmt.Errorf("%w: want %s, got %s", ErrDigestMismatch, want, got)
	}
	dst := c.Path(got)
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return Entry{}, err
	}
	return Entry{Path: dst, SHA256: got, Size: done}, nil
}

func (c *Cache) indexPath() string { return filepath.Join(c.Dir, "index.json") }

func (c *Cache) indexed(url string) string {
	var idx map[string]string
	if err := readJSON(c.indexPath(), &idx); err != nil {
		return ""
	}
	return idx[url]
}

func (c *Cache) record(url, digest string) error {
	idx := map[string]string{}
	_ = readJSON(c.indexPath(), &idx)
	idx[url] = digest
	return writeJSON(c.indexPath(), idx)
}
