package image

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func TestImportFailureModes(t *testing.T) {
	ctx := context.Background()
	data := makeTar(t, false, goodFiles...)

	// The store root is a regular file, so no directory can be created in it.
	rootFile := filepath.Join(t.TempDir(), "root")
	if err := os.WriteFile(rootFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Store{Root: rootFile}).Import(ctx, bytes.NewReader(data), "a", "1", ""); err == nil {
		t.Error("an unusable store root must fail")
	}

	s := Store{Root: t.TempDir()}
	if _, err := s.Import(ctx, failingReader{}, "a", "1", ""); err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("read error not reported: %v", err)
	}

	// A file squatting where the ref directory belongs makes the ref unwritable,
	// and the failed import must not leave a ref behind.
	if err := os.MkdirAll(filepath.Join(s.Root, "refs"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "refs", "blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Import(ctx, bytes.NewReader(data), "blocked", "1", ""); err == nil {
		t.Error("an unwritable ref must fail the import")
	}
}

func TestImportBadGzip(t *testing.T) {
	s := Store{Root: t.TempDir()}
	good := makeTar(t, true, goodFiles...)
	for name, body := range map[string][]byte{
		"bad header": {0x1f, 0x8b, 0, 0, 0, 0},
		"truncated":  good[:len(good)/2],
		"one byte":   {0x1f},
	} {
		if _, err := s.Import(context.Background(), bytes.NewReader(body), "a", "1", ""); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	// A gzip stream holding garbage instead of a tar.
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, _ = io.WriteString(gw, strings.Repeat("not a tar ", 200))
	_ = gw.Close()
	if _, err := s.Import(context.Background(), &buf, "a", "1", ""); err == nil || !strings.Contains(err.Error(), "tar") {
		t.Errorf("garbage gzip err = %v", err)
	}
}

func TestImportURLFailures(t *testing.T) {
	s := Store{Root: t.TempDir()}
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens any more
	if _, err := s.ImportURL(context.Background(), url+"/x", "a", "1", ""); err == nil || !strings.Contains(err.Error(), "download image") {
		t.Errorf("unreachable server err = %v", err)
	}
	if _, err := s.ImportURL(context.Background(), "http://bad host/", "a", "1", ""); err == nil {
		t.Error("malformed URL must fail")
	}
}

func TestListSkipsDamagedStore(t *testing.T) {
	s := Store{Root: t.TempDir()}
	refs := filepath.Join(s.Root, "refs")
	if err := os.MkdirAll(filepath.Join(refs, "good"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refs, "stray-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refs, "good", "v1"), []byte("sha256:"+strings.Repeat("c", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refs, "good", "v2"), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if list[0].Tag != "v1" || list[0].Size != 0 || list[1].Digest != "garbage" {
		t.Errorf("list = %+v", list)
	}
	if _, err := s.Resolve(config.ImageRef{Name: "good", Tag: "v2"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a damaged ref must be an invalid digest error, got %v", err)
	}
}

func TestManifestHelpers(t *testing.T) {
	for in, want := range map[string]bool{"a": true, "a.b": true, "": false, ".": false, "..": false, "a/b": false, `a\b`: false} {
		if flatName(in) != want {
			t.Errorf("flatName(%q) = %v", in, !want)
		}
	}
}
