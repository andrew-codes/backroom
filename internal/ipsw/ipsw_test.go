package ipsw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func server(t *testing.T, body []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestFetchCachesAndVerifies(t *testing.T) {
	body := []byte("pretend ipsw bytes")
	srv, hits := server(t, body)
	c := &Cache{Dir: t.TempDir()}
	var last int64
	e, err := c.Fetch(context.Background(), srv.URL+"/a.ipsw", "", func(d, _ int64) { last = d })
	if err != nil {
		t.Fatal(err)
	}
	if e.SHA256 != sum(body) || e.Cached || last != int64(len(body)) {
		t.Fatalf("entry %+v progress %d", e, last)
	}
	// Second fetch of the same url and by digest hit the cache.
	e2, err := c.Fetch(context.Background(), srv.URL+"/a.ipsw", "", nil)
	if err != nil || !e2.Cached {
		t.Fatalf("second fetch: %+v %v", e2, err)
	}
	e3, err := c.Fetch(context.Background(), srv.URL+"/other", sum(body), nil)
	if err != nil || !e3.Cached || hits.Load() != 1 {
		t.Fatalf("by digest: %+v %v hits=%d", e3, err, hits.Load())
	}
}

func TestFetchDigestMismatch(t *testing.T) {
	srv, _ := server(t, []byte("x"))
	c := &Cache{Dir: t.TempDir()}
	_, err := c.Fetch(context.Background(), srv.URL, sum([]byte("y")), nil)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
	ents, _ := os.ReadDir(c.Dir)
	for _, e := range ents {
		if filepath.Ext(e.Name()) == ".ipsw" || filepath.Ext(e.Name()) == ".partial" {
			t.Errorf("leftover file %s", e.Name())
		}
	}
}

func TestCorruptCacheIsDetected(t *testing.T) {
	body := []byte("good")
	srv, hits := server(t, body)
	c := &Cache{Dir: t.TempDir()}
	e, err := c.Fetch(context.Background(), srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.Path, []byte("bad!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Lookup(e.SHA256); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want mismatch, got %v", err)
	}
	// The corrupt file was removed, so a fetch re-downloads.
	e2, err := c.Fetch(context.Background(), srv.URL, e.SHA256, nil)
	if err != nil || e2.Cached || hits.Load() != 2 {
		t.Fatalf("refetch: %+v %v hits=%d", e2, err, hits.Load())
	}
}

func TestFetchHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c := &Cache{Dir: t.TempDir()}
	if _, err := c.Fetch(context.Background(), srv.URL, "", nil); err == nil {
		t.Fatal("want error")
	}
}

func TestImport(t *testing.T) {
	src := filepath.Join(t.TempDir(), "x.ipsw")
	_ = os.WriteFile(src, []byte("local"), 0o600)
	c := &Cache{Dir: t.TempDir()}
	e, err := c.Import(src, sum([]byte("local")))
	if err != nil || e.SHA256 != sum([]byte("local")) {
		t.Fatalf("%+v %v", e, err)
	}
	if _, err := c.Import(src, sum([]byte("other"))); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want mismatch, got %v", err)
	}
	if _, err := c.Import(src, "zz"); err == nil {
		t.Fatal("want invalid digest error")
	}
}

func TestValidDigest(t *testing.T) {
	if ValidDigest("abc") || ValidDigest(sum(nil)+"0") || !ValidDigest(sum(nil)) {
		t.Fatal("ValidDigest wrong")
	}
}
