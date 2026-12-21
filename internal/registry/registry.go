// Package registry pushes and pulls image bundles as OCI artifacts.
//
// A bundle becomes one OCI image manifest whose config media type is
// ConfigMediaType. Each bundle file is a run of layers titled with the file
// name; a large file (a 20 GB Windows disk) is split into chunk layers of at
// most Options.ChunkSize bytes so a registry or proxy never sees one huge blob
// and an interrupted pull resumes at the next chunk. The manifest digest is the
// image digest.
package registry

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/andrew-codes/backroom/internal/image"
)

// Media types and annotations of a bundle artifact.
const (
	ConfigMediaType = "application/vnd.backroom.image.config.v1+json"
	FileMediaType   = "application/vnd.backroom.image.file.v1"

	// AnnotationTitle names the bundle file a layer belongs to.
	AnnotationTitle = "org.opencontainers.image.title"
	// AnnotationOffset is the byte offset of a chunk inside its file.
	AnnotationOffset = "org.backroom.image.chunk.offset"
	// AnnotationFileSize is the whole file's size, repeated on each chunk.
	AnnotationFileSize = "org.backroom.image.file.size"
)

// DefaultChunkSize is the largest layer pushed. 20 GB is 160 chunks; a failed
// pull repeats at most one chunk of work.
const DefaultChunkSize = 128 << 20

const (
	maxManifestFile = 1 << 20
	chunkAttempts   = 3
)

// Options configure a Client.
type Options struct {
	// Keychain supplies credentials. The zero value uses Keychain{}.
	Keychain authn.Keychain
	// ChunkSize is the largest layer in bytes; zero means DefaultChunkSize.
	ChunkSize int64
	// Insecure allows plain HTTP to a registry that is not loopback or private.
	Insecure bool
	// Transport carries the registry requests; nil means the default.
	Transport http.RoundTripper
	// Progress, when set, receives one line per completed step.
	Progress func(string)
}

// Client pushes and pulls bundles.
type Client struct{ o Options }

// New returns a Client.
func New(o Options) *Client {
	if o.Keychain == nil {
		o.Keychain = Keychain{}
	}
	if o.ChunkSize <= 0 {
		o.ChunkSize = DefaultChunkSize
	}
	return &Client{o}
}

func (c *Client) progress(format string, args ...any) {
	if c.o.Progress != nil {
		c.o.Progress(fmt.Sprintf(format, args...))
	}
}

func (c *Client) nameOpts() []name.Option {
	if c.o.Insecure {
		return []name.Option{name.Insecure}
	}
	return nil
}

func (c *Client) remoteOpts(ctx context.Context) []remote.Option {
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(c.o.Keychain)}
	if c.o.Transport != nil {
		opts = append(opts, remote.WithTransport(c.o.Transport))
	}
	return opts
}

// PushOptions tune Push.
type PushOptions struct {
	// AllowPublicWindows overrides the refusal to push a Windows image to a
	// public-looking registry.
	AllowPublicWindows bool
}

// Push uploads the bundle in dir to ref (name:tag, or name@digest to skip tagging
// is not supported; push needs a tag) and returns the image digest. A blob the
// registry already has is not uploaded again, so a repeated push resumes.
func (c *Client) Push(ctx context.Context, dir, ref string, po PushOptions) (string, error) {
	m, err := image.LoadManifest(dir)
	if err != nil {
		return "", err
	}
	r, err := name.ParseReference(ref, c.nameOpts()...)
	if err != nil {
		return "", fmt.Errorf("registry reference %q: %w", ref, err)
	}
	if _, isDigest := r.(name.Digest); isDigest {
		return "", fmt.Errorf("push target %q must be name:tag, not a digest", ref)
	}
	if err := CheckPush(m, strings.ToLower(r.Context().RegistryStr()), po.AllowPublicWindows); err != nil {
		return "", err
	}

	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, ConfigMediaType)
	files := []string{image.ManifestFile}
	for _, f := range []string{m.Kernel, m.Initrd, m.UEFIVars, m.Disk} {
		if f != "" {
			files = append(files, f)
		}
	}
	for _, f := range files {
		layers, err := chunkLayers(filepath.Join(dir, f), f, c.o.ChunkSize)
		if err != nil {
			return "", err
		}
		for _, l := range layers {
			img, err = mutate.Append(img, mutate.Addendum{Layer: l.layer, Annotations: l.annotations})
			if err != nil {
				return "", fmt.Errorf("add %s: %w", f, err)
			}
		}
		c.progress("prepared %s (%d chunk(s))", f, len(layers))
	}
	if err := remote.Write(r, img, c.remoteOpts(ctx)...); err != nil {
		return "", fmt.Errorf("push %s: %w", ref, port5000Hint(err, r.Context().RegistryStr()))
	}
	d, err := img.Digest()
	if err != nil {
		return "", err
	}
	c.progress("pushed %s", ref)
	return d.String(), nil
}

// port5000Hint adds a hint to a 403 from a registry on loopback port 5000.
// Another service often owns that port (macOS AirPlay Receiver answers there),
// so the 403 does not come from a registry at all.
func port5000Hint(err error, host string) error {
	var te *transport.Error
	if !errors.As(err, &te) || te.StatusCode != http.StatusForbidden {
		return err
	}
	switch strings.ToLower(host) {
	case "localhost:5000", "127.0.0.1:5000", "[::1]:5000":
		return fmt.Errorf("%w (port 5000 may be taken by another service, such as macOS AirPlay Receiver; run the registry on another port, for example 5050)", err)
	}
	return err
}

// Result is a completed pull.
type Result struct {
	Entry  image.Entry
	Cached bool
}

// Pull fetches ref into the store. A bundle already in the store (matched by
// image digest) is reused with no download. Every chunk is verified against its
// layer digest as it arrives and the manifest digest against the reference.
// Finished chunks are kept in a staging directory, so after an interruption
// the next Pull of the same image continues with the first missing chunk.
func (c *Client) Pull(ctx context.Context, store image.Store, ref string) (Result, error) {
	r, img, digest, err := c.resolve(ctx, ref)
	if err != nil {
		return Result{}, err
	}
	repo := strings.ToLower(r.Context().RegistryStr()) + "/" + r.Context().RepositoryStr()
	tag := ""
	if t, ok := r.(name.Tag); ok {
		tag = t.TagStr()
	}
	if store.Has(digest) {
		e, err := tagCached(store, repo, tag, digest)
		if err != nil {
			return Result{}, err
		}
		c.progress("%s already in the local store", digest)
		return Result{Entry: e, Cached: true}, nil
	}

	plan, err := planImage(ref, img)
	if err != nil {
		return Result{}, err
	}

	stage, err := store.PullDir(digest)
	if err != nil {
		return Result{}, err
	}
	if err := c.fetch(ctx, img, plan, stage); err != nil {
		return Result{}, fmt.Errorf("pull %s: %w (run the same command again to resume)", ref, err)
	}
	if err := verifyStage(filepath.Join(stage, "bundle"), filepath.Join(stage, "done"), plan); err != nil {
		return Result{}, fmt.Errorf("pull %s: %w (run the same command again to fetch the damaged chunks)", ref, err)
	}
	e, err := store.Commit(filepath.Join(stage, "bundle"), digest, repo, tag)
	if err != nil {
		return Result{}, err
	}
	_ = os.RemoveAll(stage)
	c.progress("pulled %s", digest)
	return Result{Entry: e}, nil
}

// Inspection is what Inspect learned about an image.
type Inspection struct {
	Manifest *image.Manifest
	// DiskSize is the size in bytes that a guest sees of the bundle's disk. It is
	// 0 without a disk, and for a format that keeps the size deep inside the file.
	DiskSize uint64
}

// Inspect reads the bundle manifest of the image ref names and the size of its
// disk, and leaves the rest, which can be a 20 GB disk, in the registry. It
// writes nothing. It refuses what Pull refuses before the download.
func (c *Client) Inspect(ctx context.Context, ref string) (Inspection, error) {
	_, img, _, err := c.resolve(ctx, ref)
	if err != nil {
		return Inspection{}, err
	}
	plan, err := planImage(ref, img)
	if err != nil {
		return Inspection{}, err
	}
	byTitle := map[string]plannedFile{}
	for _, f := range plan {
		byTitle[f.title] = f
	}
	mf := byTitle[image.ManifestFile]
	data := make(memFile, mf.size)
	for _, ch := range mf.chunks {
		if err := c.fetchChunk(ctx, img, data, ch); err != nil {
			return Inspection{}, fmt.Errorf("pull %s: %s: %w", ref, mf.title, err)
		}
	}
	m, err := image.ParseManifest(data, func(name string) bool {
		_, has := byTitle[name]
		return has
	})
	if err != nil {
		return Inspection{}, fmt.Errorf("pull %s: %w", ref, err)
	}
	in := Inspection{Manifest: m}
	if m.Disk != "" {
		if in.DiskSize, err = c.diskSize(ctx, img, byTitle[m.Disk], m.DiskFormat); err != nil {
			return Inspection{}, fmt.Errorf("pull %s: %s: %w", ref, m.Disk, err)
		}
	}
	return in, nil
}

// diskSize is Inspection.DiskSize for the disk f. The header of a qcow2 is read
// from the start of its first chunk and the rest of that chunk is not fetched,
// so its digest stays unchecked until a pull.
func (c *Client) diskSize(ctx context.Context, img v1.Image, f plannedFile, format string) (uint64, error) {
	switch format {
	case "raw":
		return uint64(f.size), nil //nolint:gosec // planFiles refuses a negative size
	case "qcow2":
		var size uint64
		err := retry(ctx, func() error {
			rc, err := openChunk(img, f.chunks[0])
			if err != nil {
				return err
			}
			defer func() { _ = rc.Close() }()
			size, err = image.QCOW2VirtualSize(rc)
			return err
		})
		return size, err
	}
	return 0, nil
}

// resolve asks the registry for the image ref names and its digest, which must
// be the one ref pins, if it pins one.
func (c *Client) resolve(ctx context.Context, ref string) (name.Reference, v1.Image, string, error) {
	r, err := name.ParseReference(ref, c.nameOpts()...)
	if err != nil {
		return nil, nil, "", fmt.Errorf("registry reference %q: %w", ref, err)
	}
	img, err := remote.Image(r, c.remoteOpts(ctx)...)
	if err != nil {
		return nil, nil, "", fmt.Errorf("pull %s: %w", ref, port5000Hint(err, r.Context().RegistryStr()))
	}
	digest, err := img.Digest()
	if err != nil {
		return nil, nil, "", err
	}
	if want, ok := r.(name.Digest); ok && want.DigestStr() != digest.String() {
		return nil, nil, "", fmt.Errorf("pull %s: registry returned manifest %s", ref, digest)
	}
	return r, img, digest.String(), nil
}

// planImage is the files of the bundle in img.
func planImage(ref string, img v1.Image) ([]plannedFile, error) {
	mf, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	if string(mf.Config.MediaType) != ConfigMediaType {
		return nil, fmt.Errorf("pull %s: not a backroom image (config media type %q)", ref, mf.Config.MediaType)
	}
	plan, err := planFiles(mf.Layers)
	if err != nil {
		return nil, fmt.Errorf("pull %s: %w", ref, err)
	}
	return plan, nil
}

// memFile holds a small file in memory. Its length is the file's size, so a
// chunk that would run past the end is an error.
type memFile []byte

func (m memFile) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off > int64(len(m)) {
		return 0, io.ErrShortWrite
	}
	n := copy(m[off:], p)
	if n < len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

func tagCached(store image.Store, repo, tag, digest string) (image.Entry, error) {
	return store.Tag(repo, tag, digest)
}

// chunk is one layer of a planned file.
type chunk struct {
	index  int // position in the manifest's layers
	offset int64
	desc   v1.Descriptor
}

type plannedFile struct {
	title  string
	size   int64
	chunks []chunk
}

// planFiles groups manifest layers into files and checks they are well formed:
// flat names, contiguous chunks covering the stated size exactly.
func planFiles(layers []v1.Descriptor) ([]plannedFile, error) {
	var files []plannedFile
	byTitle := map[string]int{}
	for i, d := range layers {
		if d.Size < 0 {
			return nil, fmt.Errorf("layer %d has a negative size", i)
		}
		title := d.Annotations[AnnotationTitle]
		if title == "" || title != filepath.Base(title) || strings.ContainsAny(title, `/\`) || title == "." || title == ".." {
			return nil, fmt.Errorf("layer %d: %q is not a flat file name", i, title)
		}
		off, err := strconv.ParseInt(d.Annotations[AnnotationOffset], 10, 64)
		if err != nil || off < 0 {
			return nil, fmt.Errorf("layer %d (%s): bad chunk offset", i, title)
		}
		size, err := strconv.ParseInt(d.Annotations[AnnotationFileSize], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("layer %d (%s): bad file size", i, title)
		}
		idx, seen := byTitle[title]
		if !seen {
			idx = len(files)
			byTitle[title] = idx
			files = append(files, plannedFile{title: title, size: size})
		}
		f := &files[idx]
		var next int64
		if n := len(f.chunks); n > 0 {
			next = f.chunks[n-1].offset + f.chunks[n-1].desc.Size
		}
		if f.size != size || off != next {
			return nil, fmt.Errorf("layer %d (%s): chunks are not contiguous", i, title)
		}
		f.chunks = append(f.chunks, chunk{index: i, offset: off, desc: d})
	}
	for _, f := range files {
		var total int64
		for _, ch := range f.chunks {
			total += ch.desc.Size
		}
		if total != f.size {
			return nil, fmt.Errorf("%s: chunks add up to %d bytes, the file is %d", f.title, total, f.size)
		}
	}
	if _, ok := byTitle[image.ManifestFile]; !ok {
		return nil, fmt.Errorf("the image has no %s", image.ManifestFile)
	}
	if f := files[byTitle[image.ManifestFile]]; f.size > maxManifestFile {
		return nil, fmt.Errorf("%s is %d bytes, too large", image.ManifestFile, f.size)
	}
	return files, nil
}

// fetch downloads the planned files into stage/bundle, skipping chunks the
// stage's progress log already lists.
func (c *Client) fetch(ctx context.Context, img v1.Image, plan []plannedFile, stage string) error {
	bundle := filepath.Join(stage, "bundle")
	if err := os.MkdirAll(bundle, 0o750); err != nil {
		return err
	}
	done, err := readDone(filepath.Join(stage, "done"))
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(stage, "done"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // staging dir we created
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()

	var total, have int64
	for _, f := range plan {
		for _, ch := range f.chunks {
			total += ch.desc.Size
			if done[ch.index] {
				have += ch.desc.Size
			}
		}
	}
	if have > 0 {
		c.progress("resuming: %d of %d bytes already downloaded", have, total)
	}
	for _, f := range plan {
		out, err := os.OpenFile(filepath.Join(bundle, f.title), os.O_CREATE|os.O_RDWR, 0o640) //nolint:gosec // title validated flat
		if err != nil {
			return err
		}
		if err := out.Truncate(f.size); err != nil {
			_ = out.Close()
			return err
		}
		for _, ch := range f.chunks {
			if done[ch.index] {
				continue
			}
			if err := c.fetchChunk(ctx, img, out, ch); err != nil {
				_ = out.Close()
				return fmt.Errorf("%s chunk at byte %d: %w", f.title, ch.offset, err)
			}
			if err := out.Sync(); err != nil {
				_ = out.Close()
				return err
			}
			if _, err := fmt.Fprintf(log, "%d\n", ch.index); err != nil {
				_ = out.Close()
				return err
			}
			have += ch.desc.Size
			c.progress("downloaded %d of %d bytes", have, total)
		}
		if err := out.Close(); err != nil {
			return err
		}
	}
	return log.Sync()
}

func (c *Client) fetchChunk(ctx context.Context, img v1.Image, out io.WriterAt, ch chunk) error {
	return retry(ctx, func() error { return c.copyChunk(img, out, ch) })
}

// retry runs a read of one chunk until it works, chunkAttempts times at most.
func retry(ctx context.Context, read func() error) error {
	var err error
	for attempt := 0; attempt < chunkAttempts; attempt++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = read(); err == nil {
			return nil
		}
	}
	return err
}

func openChunk(img v1.Image, ch chunk) (io.ReadCloser, error) {
	layer, err := img.LayerByDigest(ch.desc.Digest)
	if err != nil {
		return nil, err
	}
	return layer.Compressed()
}

func (c *Client) copyChunk(img v1.Image, out io.WriterAt, ch chunk) error {
	rc, err := openChunk(img, ch)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	// The reader fails with a digest or size error at the end of a corrupt chunk.
	n, err := io.Copy(io.NewOffsetWriter(out, ch.offset), rc)
	if err != nil {
		return err
	}
	if n != ch.desc.Size {
		return fmt.Errorf("short chunk: got %d of %d bytes", n, ch.desc.Size)
	}
	return nil
}

// verifyStage re-hashes every chunk of the staged files against its layer
// digest, including chunks a resumed pull took from the done log. Chunks that
// differ are dropped from the log so the next pull fetches them again.
func verifyStage(bundle, donePath string, plan []plannedFile) error {
	done, err := readDone(donePath)
	if err != nil {
		return err
	}
	var bad []string
	for _, f := range plan {
		in, err := os.Open(filepath.Join(bundle, f.title)) //nolint:gosec // title validated flat
		if err != nil {
			return err
		}
		for _, ch := range f.chunks {
			h := sha256.New()
			n, err := io.Copy(h, io.NewSectionReader(in, ch.offset, ch.desc.Size))
			if err != nil {
				_ = in.Close()
				return err
			}
			if n != ch.desc.Size || ch.desc.Digest.Algorithm != "sha256" || hex.EncodeToString(h.Sum(nil)) != ch.desc.Digest.Hex {
				delete(done, ch.index)
				bad = append(bad, fmt.Sprintf("%s at byte %d", f.title, ch.offset))
			}
		}
		_ = in.Close()
	}
	if len(bad) == 0 {
		return nil
	}
	var b strings.Builder
	for i := range done {
		fmt.Fprintf(&b, "%d\n", i)
	}
	if err := os.WriteFile(donePath, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return fmt.Errorf("staged data does not match its digest: %s", strings.Join(bad, ", "))
}

func readDone(path string) (map[int]bool, error) {
	done := map[int]bool{}
	f, err := os.Open(path) //nolint:gosec // staging dir we created
	if errors.Is(err, os.ErrNotExist) {
		return done, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// A torn last line from a crash is ignored: that chunk is just fetched again.
		if n, err := strconv.Atoi(sc.Text()); err == nil {
			done[n] = true
		}
	}
	return done, sc.Err()
}

type fileLayer struct {
	path   string
	offset int64
	size   int64
	digest v1.Hash
}

type plannedLayer struct {
	layer       v1.Layer
	annotations map[string]string
}

// chunkLayers splits the file at path into layers of at most chunkSize bytes.
// An empty file is one empty layer so the file still exists after a pull.
func chunkLayers(path, title string, chunkSize int64) ([]plannedLayer, error) {
	f, err := os.Open(path) //nolint:gosec // path comes from a validated bundle manifest
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := fi.Size()
	var out []plannedLayer
	for off := int64(0); off < size || (size == 0 && off == 0); {
		n := min(chunkSize, size-off)
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(f, off, n)); err != nil {
			return nil, fmt.Errorf("hash %s: %w", title, err)
		}
		fl := &fileLayer{path: path, offset: off, size: n, digest: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(h.Sum(nil))}}
		out = append(out, plannedLayer{layer: fl, annotations: map[string]string{
			AnnotationTitle:    title,
			AnnotationOffset:   strconv.FormatInt(off, 10),
			AnnotationFileSize: strconv.FormatInt(size, 10),
		}})
		off += n
		if size == 0 {
			break
		}
	}
	return out, nil
}

func (l *fileLayer) Digest() (v1.Hash, error)             { return l.digest, nil }
func (l *fileLayer) DiffID() (v1.Hash, error)             { return l.digest, nil }
func (l *fileLayer) Size() (int64, error)                 { return l.size, nil }
func (l *fileLayer) MediaType() (types.MediaType, error)  { return FileMediaType, nil }
func (l *fileLayer) Compressed() (io.ReadCloser, error)   { return l.open() }
func (l *fileLayer) Uncompressed() (io.ReadCloser, error) { return l.open() }

func (l *fileLayer) open() (io.ReadCloser, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	return &sectionCloser{Reader: io.NewSectionReader(f, l.offset, l.size), f: f}, nil
}

type sectionCloser struct {
	io.Reader
	f *os.File
}

func (s *sectionCloser) Close() error { return s.f.Close() }
