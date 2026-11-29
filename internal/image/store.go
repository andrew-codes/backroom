package image

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/andrew-codes/backroom/internal/config"
)

// ErrNotFound means the referenced image is not in the store.
var ErrNotFound = errors.New("image not found")

var digestPattern = regexp.MustCompile(`^sha256:([0-9a-f]{64})$`)

// Entry is one tagged image in the store.
type Entry struct {
	Name   string `json:"name"`
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
	Size   uint64 `json:"size"`
}

// Store is a content-addressed image cache rooted at Root:
//
//	blobs/<hex>/        extracted bundle, named by the sha256 of the archive
//	refs/<name>/<tag>   file holding the digest a tag points at
type Store struct{ Root string }

// ImportFile imports the bundle archive at path. See Import.
func (s Store) ImportFile(ctx context.Context, path, name, tag, wantDigest string) (Entry, error) {
	f, err := os.Open(path) //nolint:gosec // user-chosen file
	if err != nil {
		return Entry{}, fmt.Errorf("open image: %w", err)
	}
	defer func() { _ = f.Close() }()
	return s.Import(ctx, f, name, tag, wantDigest)
}

// ImportURL downloads an http(s) bundle archive and imports it. See Import.
func (s Store) ImportURL(ctx context.Context, rawURL, name, tag, wantDigest string) (Entry, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return Entry{}, fmt.Errorf("image url %q: want http or https", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Entry{}, err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // user-chosen URL
	if err != nil {
		return Entry{}, fmt.Errorf("download image: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Entry{}, fmt.Errorf("download image: %s", resp.Status)
	}
	return s.Import(ctx, resp.Body, name, tag, wantDigest)
}

// Import reads a bundle archive (tar or tar.gz) from r, verifies its sha256
// against wantDigest when given, extracts it into the store and points
// name:tag at it (tag defaults to latest). The digest is that of the archive as supplied.
func (s Store) Import(ctx context.Context, r io.Reader, name, tag, wantDigest string) (Entry, error) {
	if tag == "" {
		tag = "latest"
	}
	if p := (config.ImageRef{Name: name, Tag: tag, Digest: wantDigest}).Validate(); len(p) > 0 {
		return Entry{}, errors.New(strings.Join(p, "; "))
	}

	tmpRoot := filepath.Join(s.Root, "tmp")
	if err := os.MkdirAll(tmpRoot, 0o750); err != nil {
		return Entry{}, err
	}
	work, err := os.MkdirTemp(tmpRoot, "import-")
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	archive := filepath.Join(work, "archive")
	digest, err := copyHashed(ctx, archive, r)
	if err != nil {
		return Entry{}, err
	}
	if wantDigest != "" && digest != wantDigest {
		return Entry{}, fmt.Errorf("digest mismatch: archive is %s, expected %s", digest, wantDigest)
	}

	hexSum := strings.TrimPrefix(digest, "sha256:")
	blob := filepath.Join(s.Root, "blobs", hexSum)
	if _, err := os.Stat(blob); err != nil {
		staged := filepath.Join(work, "bundle")
		if err := extract(archive, staged); err != nil {
			return Entry{}, err
		}
		if _, err := LoadManifest(staged); err != nil {
			return Entry{}, err
		}
		if err := os.MkdirAll(filepath.Dir(blob), 0o750); err != nil {
			return Entry{}, err
		}
		if err := os.Rename(staged, blob); err != nil && !dirExists(blob) {
			return Entry{}, fmt.Errorf("store image: %w", err)
		}
	}

	if err := s.writeRef(name, tag, digest); err != nil {
		return Entry{}, err
	}
	return Entry{Name: name, Tag: tag, Digest: digest, Size: dirSize(blob)}, nil
}

// Resolve returns the bundle directory ref points at. A digest wins over a tag.
func (s Store) Resolve(ref config.ImageRef) (string, error) {
	digest := ref.Digest
	if digest == "" {
		d, err := s.readRef(ref.Name, ref.Tag)
		if err != nil {
			return "", err
		}
		digest = d
	}
	m := digestPattern.FindStringSubmatch(digest)
	if m == nil {
		return "", fmt.Errorf("invalid digest %q", digest)
	}
	dir := filepath.Join(s.Root, "blobs", m[1])
	if !dirExists(dir) {
		return "", fmt.Errorf("%w: %s (run backroom image import)", ErrNotFound, describe(ref))
	}
	return dir, nil
}

// List returns every tagged image, sorted by name then tag.
func (s Store) List() ([]Entry, error) {
	names, err := os.ReadDir(filepath.Join(s.Root, "refs"))
	if errors.Is(err, os.ErrNotExist) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, n := range names {
		name, err := url.PathUnescape(n.Name())
		if err != nil || !n.IsDir() {
			continue
		}
		tags, err := os.ReadDir(filepath.Join(s.Root, "refs", n.Name()))
		if err != nil {
			return nil, err
		}
		for _, t := range tags {
			d, err := s.readRef(name, t.Name())
			if err != nil {
				continue
			}
			e := Entry{Name: name, Tag: t.Name(), Digest: d}
			if m := digestPattern.FindStringSubmatch(d); m != nil {
				e.Size = dirSize(filepath.Join(s.Root, "blobs", m[1]))
			}
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Tag < out[j].Tag
	})
	return out, nil
}

func describe(ref config.ImageRef) string {
	switch {
	case ref.Digest != "":
		return ref.Digest
	default:
		return ref.Name + ":" + ref.Tag
	}
}

func (s Store) refPath(name, tag string) string {
	return filepath.Join(s.Root, "refs", escapeName(name), tag)
}

// escapeName makes an image name safe as one directory name on every OS: a
// registry host:port would otherwise put a colon in a Windows path.
func escapeName(name string) string {
	return strings.ReplaceAll(url.PathEscape(name), ":", "%3A")
}

func (s Store) readRef(name, tag string) (string, error) {
	data, err := os.ReadFile(s.refPath(name, tag))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: %s:%s (run backroom image import)", ErrNotFound, name, tag)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (s Store) writeRef(name, tag, digest string) error {
	p := s.refPath(name, tag)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(digest+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// copyHashed writes r to path and returns "sha256:<hex>" of the bytes.
func copyHashed(ctx context.Context, path string, r io.Reader) (string, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // temp dir we created
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), &ctxReader{ctx: ctx, r: r})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("read image: %w", err)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// extract unpacks a tar or tar.gz of flat regular files into dst.
func extract(archive, dst string) error {
	f, err := os.Open(archive) //nolint:gosec // temp file we created
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	var src io.Reader = f
	magic := make([]byte, 2)
	if _, err := io.ReadFull(f, magic); err != nil {
		return errors.New("image archive is empty or truncated")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("image archive: %w", err)
		}
		defer func() { _ = gz.Close() }()
		src = gz
	}

	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	tr := tar.NewReader(src)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("image archive is not a valid tar: %w", err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("image archive entry %q: only regular files are allowed", h.Name)
		}
		if !flatName(name) || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("image archive entry %q: bundles are flat, no subdirectories", h.Name)
		}
		out, err := os.OpenFile(filepath.Join(dst, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640) //nolint:gosec // name validated flat
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr) //nolint:gosec // size is bounded by the verified archive
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func dirSize(dir string) uint64 {
	var n uint64
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil {
			n += uint64(fi.Size()) //nolint:gosec // file sizes are never negative
		}
	}
	return n
}
