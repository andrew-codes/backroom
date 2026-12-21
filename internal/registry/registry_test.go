package registry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

func writeBundle(t *testing.T, osName string, diskSize int) (dir string, disk []byte) {
	t.Helper()
	dir = t.TempDir()
	disk = make([]byte, diskSize)
	if _, err := rand.Read(disk); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"schema": 1, "arch": "arm64", "disk": "disk.raw", "disk_format": "raw"}
	if osName == "windows" {
		m["os"] = "windows"
	} else {
		m["arch"] = "amd64"
		m["kernel"] = "vmlinuz"
		if err := os.WriteFile(filepath.Join(dir, "vmlinuz"), []byte("kernel-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := json.Marshal(m)
	for n, b := range map[string][]byte{"manifest.json": data, "disk.raw": disk} {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, disk
}

// fakeRegistry is an in-process registry that counts and can sabotage blob reads.
type fakeRegistry struct {
	*httptest.Server
	mu        sync.Mutex
	blobGets  int
	failAfter int // fail every blob GET once this many succeeded; -1 means never
	corrupt   bool
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	f := &fakeRegistry{failAfter: -1}
	inner := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/sha256:") {
			f.mu.Lock()
			if f.failAfter >= 0 && f.blobGets >= f.failAfter {
				f.mu.Unlock()
				http.Error(w, "injected failure", http.StatusForbidden)
				return
			}
			f.blobGets++
			corrupt := f.corrupt
			f.mu.Unlock()
			if corrupt {
				rec := httptest.NewRecorder()
				inner.ServeHTTP(rec, r)
				body := rec.Body.Bytes()
				if len(body) > 0 {
					body[0] ^= 0xff
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(body)
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeRegistry) host() string { return strings.TrimPrefix(f.URL, "http://") }

func (f *fakeRegistry) gets() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.blobGets
}

func TestPushPullRoundTripChunked(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, disk := writeBundle(t, "linux", 5000)
	c := New(Options{ChunkSize: 1024})
	digest, err := c.Push(context.Background(), dir, reg.host()+"/team/img:1.0", PushOptions{})
	if err != nil {
		t.Fatal(err)
	}

	store := image.Store{Root: t.TempDir()}
	res, err := c.Pull(context.Background(), store, reg.host()+"/team/img:1.0")
	if err != nil {
		t.Fatal(err)
	}
	if res.Cached || res.Entry.Digest != digest || res.Entry.Name != reg.host()+"/team/img" || res.Entry.Tag != "1.0" {
		t.Fatalf("result = %+v, want fresh pull of %s", res, digest)
	}
	blob, err := store.Resolve(refFor(res.Entry))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(blob, "disk.raw"))
	if err != nil || !bytes.Equal(got, disk) {
		t.Fatalf("disk differs after round trip (err %v)", err)
	}
	if _, err := image.LoadManifest(blob); err != nil {
		t.Fatal(err)
	}
	// 5000 bytes at 1024 per chunk is 5 chunks, plus the manifest and the kernel.
	if reg.gets() != 7 {
		t.Fatalf("blob GETs = %d, want 7", reg.gets())
	}
	if _, err := os.Stat(filepath.Join(store.Root, "tmp", "pull-"+strings.TrimPrefix(digest, "sha256:"))); !os.IsNotExist(err) {
		t.Fatalf("staging dir was not removed: %v", err)
	}

	// A second pull, by tag and by digest, is a cache hit and downloads nothing.
	for _, ref := range []string{reg.host() + "/team/img:1.0", reg.host() + "/team/img@" + digest} {
		before := reg.gets()
		res, err = c.Pull(context.Background(), store, ref)
		if err != nil || !res.Cached || reg.gets() != before {
			t.Fatalf("pull %s: res %+v err %v, extra GETs %d", ref, res, err, reg.gets()-before)
		}
	}
}

func TestPullResumesAfterInterruption(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, disk := writeBundle(t, "linux", 5000)
	c := New(Options{ChunkSize: 1024})
	ref := reg.host() + "/team/img:1.0"
	digest, err := c.Push(context.Background(), dir, ref, PushOptions{})
	if err != nil {
		t.Fatal(err)
	}

	store := image.Store{Root: t.TempDir()}
	reg.failAfter = 3 // manifest, kernel and the first disk chunk arrive, then the registry breaks
	if _, err := c.Pull(context.Background(), store, ref); err == nil || !strings.Contains(err.Error(), "run the same command again to resume") {
		t.Fatalf("interrupted pull error = %v", err)
	}
	if store.Has(digest) {
		t.Fatal("a failed pull must leave nothing in the store")
	}
	done, err := os.ReadFile(filepath.Join(store.Root, "tmp", "pull-"+strings.TrimPrefix(digest, "sha256:"), "done"))
	if err != nil || len(strings.Fields(string(done))) != 3 {
		t.Fatalf("progress log = %q (err %v), want 3 finished chunks", done, err)
	}

	reg.mu.Lock()
	reg.failAfter = -1
	reg.blobGets = 0
	reg.mu.Unlock()
	var lines []string
	c2 := New(Options{ChunkSize: 1024, Progress: func(s string) { lines = append(lines, s) }})
	res, err := c2.Pull(context.Background(), store, ref)
	if err != nil {
		t.Fatal(err)
	}
	if reg.gets() != 4 { // 7 chunks in all, 3 already on disk
		t.Fatalf("resumed pull fetched %d blobs, want 4", reg.gets())
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "resuming:") {
		t.Fatalf("progress = %v, want a resuming line first", lines)
	}
	blob, _ := store.Resolve(refFor(res.Entry))
	got, _ := os.ReadFile(filepath.Join(blob, "disk.raw"))
	if !bytes.Equal(got, disk) {
		t.Fatal("resumed disk differs from the original")
	}
}

func TestPullRejectsCorruptChunk(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, _ := writeBundle(t, "linux", 3000)
	c := New(Options{ChunkSize: 1024})
	ref := reg.host() + "/team/img:1.0"
	digest, err := c.Push(context.Background(), dir, ref, PushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	reg.corrupt = true
	store := image.Store{Root: t.TempDir()}
	if _, err := c.Pull(context.Background(), store, ref); err == nil {
		t.Fatal("pull accepted corrupt data")
	}
	if store.Has(digest) {
		t.Fatal("corrupt image reached the store")
	}
}

func TestPullErrors(t *testing.T) {
	reg := newFakeRegistry(t)
	store := image.Store{Root: t.TempDir()}
	c := New(Options{})
	ctx := context.Background()

	if _, err := c.Pull(ctx, store, "NOT A REF"); err == nil {
		t.Fatal("bad reference accepted")
	}
	if _, err := c.Pull(ctx, store, reg.host()+"/missing:1"); err == nil {
		t.Fatal("missing image accepted")
	}

	// An ordinary container image is not a backroom bundle.
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := name.ParseReference(reg.host() + "/plain:1")
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pull(ctx, store, reg.host()+"/plain:1"); err == nil || !strings.Contains(err.Error(), "not a backroom image") {
		t.Fatalf("plain image error = %v", err)
	}

	// A digest reference the registry cannot serve fails.
	if _, err := c.Pull(ctx, store, reg.host()+"/plain@sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Fatal("unknown digest accepted")
	}
}

func TestPushRefusals(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, _ := writeBundle(t, "linux", 100)
	c := New(Options{})
	ctx := context.Background()
	if _, err := c.Push(ctx, t.TempDir(), reg.host()+"/x:1", PushOptions{}); err == nil {
		t.Fatal("pushed a directory with no manifest")
	}
	if _, err := c.Push(ctx, dir, "NOT A REF", PushOptions{}); err == nil {
		t.Fatal("bad target accepted")
	}
	if _, err := c.Push(ctx, dir, reg.host()+"/x@sha256:"+strings.Repeat("a", 64), PushOptions{}); err == nil {
		t.Fatal("digest target accepted")
	}
	// Unreachable registry (closed server) surfaces as a push error.
	reg.Close()
	if _, err := c.Push(ctx, dir, reg.host()+"/x:1", PushOptions{}); err == nil {
		t.Fatal("push to a dead registry succeeded")
	}
}

func TestWindowsNeverGoesToPublicRegistryByDefault(t *testing.T) {
	dir, _ := writeBundle(t, "windows", 100)
	c := New(Options{Transport: failTransport{}})
	for _, ref := range []string{"ghcr.io/me/win:1", "me/win:1", "docker.io/me/win:1", "quay.io/me/win:1", "us-docker.pkg.dev/p/r/win:1"} {
		_, err := c.Push(context.Background(), dir, ref, PushOptions{})
		if !errors.Is(err, ErrWindowsPublic) {
			t.Errorf("push %s: err = %v, want ErrWindowsPublic", ref, err)
		}
	}
	// The override gets past the guard (and then hits the failing transport).
	_, err := c.Push(context.Background(), dir, "ghcr.io/me/win:1", PushOptions{AllowPublicWindows: true})
	if err == nil || errors.Is(err, ErrWindowsPublic) {
		t.Fatalf("override: err = %v, want a transport error", err)
	}
	// A private-looking registry is not refused.
	reg := newFakeRegistry(t)
	if _, err := New(Options{}).Push(context.Background(), dir, reg.host()+"/win:1", PushOptions{}); err != nil {
		t.Fatalf("push to a private registry: %v", err)
	}
	// A Linux image to ghcr.io passes the guard.
	linux, _ := writeBundle(t, "linux", 100)
	m, _ := image.LoadManifest(linux)
	if err := CheckPush(m, "ghcr.io", false); err != nil {
		t.Fatal(err)
	}
}

type failTransport struct{}

func (failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network disabled in test")
}

func TestPublicLooking(t *testing.T) {
	for host, want := range map[string]bool{
		"ghcr.io": true, "GHCR.IO": true, "index.docker.io": true, "docker.io": true, "quay.io": true,
		"ghcr.io:443": true, "quay.io:443": true, "eu.gcr.io:443": true,
		"gcr.io": true, "eu.gcr.io": true, "europe-docker.pkg.dev": true, "public.ecr.aws": true,
		"harbor.corp.example.com": false, "127.0.0.1:5000": false, "localhost:5000": false, "zot.lan": false,
	} {
		if got := PublicLooking(host); got != want {
			t.Errorf("PublicLooking(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestAuthAgainstPrivateRegistry(t *testing.T) {
	inner := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "ci" || p != "s3cret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	dir, _ := writeBundle(t, "linux", 100)

	anon := New(Options{Keychain: authn.NewMultiKeychain()})
	if _, err := anon.Push(context.Background(), dir, host+"/p/img:1", PushOptions{}); err == nil {
		t.Fatal("anonymous push to a private registry succeeded")
	}
	env := map[string]string{EnvUsername: "ci", EnvPassword: "s3cret", EnvHost: host}
	authed := New(Options{Keychain: Keychain{Getenv: func(k string) string { return env[k] }}})
	if _, err := authed.Push(context.Background(), dir, host+"/p/img:1", PushOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := authed.Pull(context.Background(), image.Store{Root: t.TempDir()}, host+"/p/img:1"); err != nil {
		t.Fatal(err)
	}
}

func TestKeychainOrder(t *testing.T) {
	res := func(host string) authn.Resource {
		r, _ := name.NewRegistry(host)
		return r
	}
	cfg := func(k Keychain, host string) authn.AuthConfig {
		a, err := k.Resolve(res(host))
		if err != nil {
			t.Fatal(err)
		}
		c, _ := a.Authorization()
		return *c
	}
	fallback := authn.NewMultiKeychain() // anonymous
	cases := []struct {
		name string
		env  map[string]string
		host string
		want authn.AuthConfig
	}{
		{"token wins", map[string]string{EnvHost: "ghcr.io", EnvToken: "tok", EnvPassword: "pw", EnvGitHubToken: "gh"}, "ghcr.io", authn.AuthConfig{RegistryToken: "tok"}},
		{"password with default user", map[string]string{EnvHost: "reg.example.com", EnvPassword: "pw"}, "reg.example.com", authn.AuthConfig{Username: "backroom", Password: "pw"}},
		{"password with user", map[string]string{EnvHost: "REG.example.com", EnvPassword: "pw", EnvUsername: "me"}, "reg.example.com", authn.AuthConfig{Username: "me", Password: "pw"}},
		{"host with port", map[string]string{EnvHost: "reg.example.com:8443", EnvToken: "tok"}, "reg.example.com:8443", authn.AuthConfig{RegistryToken: "tok"}},
		{"unset host ignores credentials", map[string]string{EnvToken: "tok", EnvPassword: "pw"}, "reg.example.com", authn.AuthConfig{}},
		{"other host ignores credentials", map[string]string{EnvHost: "reg.example.com", EnvToken: "tok", EnvPassword: "pw"}, "evil.example", authn.AuthConfig{}},
		{"mismatched host still allows github token", map[string]string{EnvHost: "reg.example.com", EnvToken: "tok", EnvGitHubToken: "gh"}, "ghcr.io", authn.AuthConfig{Username: "backroom", Password: "gh"}},
		{"github token on ghcr", map[string]string{EnvGitHubToken: "gh", envGitHubActor: "octo"}, "ghcr.io", authn.AuthConfig{Username: "octo", Password: "gh"}},
		{"github token default user", map[string]string{EnvGitHubToken: "gh"}, "ghcr.io", authn.AuthConfig{Username: "backroom", Password: "gh"}},
		{"github token ignored elsewhere", map[string]string{EnvGitHubToken: "gh"}, "reg.example.com", authn.AuthConfig{}},
	}
	for _, tc := range cases {
		k := Keychain{Getenv: func(s string) string { return tc.env[s] }, Fallback: fallback}
		if got := cfg(k, tc.host); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// Without variables the docker config keychain is consulted (DOCKER_CONFIG).
	dockerDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dockerDir)
	conf := `{"auths":{"reg.example.com":{"auth":"dXNlcjpwYXNz"}}}`
	if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	got := cfg(Keychain{Getenv: func(string) string { return "" }}, "reg.example.com")
	if got.Username != "user" || got.Password != "pass" {
		t.Fatalf("docker config creds = %+v", got)
	}
	// And the real environment is read when Getenv is nil.
	t.Setenv(EnvToken, "envtok")
	t.Setenv(EnvHost, "reg.example.com")
	if got := cfg(Keychain{}, "reg.example.com"); got.RegistryToken != "envtok" {
		t.Fatalf("os env token = %+v", got)
	}
}

func TestHostAndLooksLikeRegistryRef(t *testing.T) {
	h, err := Host("GHCR.io/org/img:1")
	if err != nil || h != "ghcr.io" {
		t.Fatalf("Host = %q, %v", h, err)
	}
	if h, _ := Host("org/img:1"); h != "index.docker.io" {
		t.Fatalf("default host = %q", h)
	}
	if _, err := Host("bad ref"); err == nil {
		t.Fatal("bad ref accepted")
	}
	for n, want := range map[string]bool{
		"ghcr.io/org/img": true, "localhost/img": true, "localhost:5000/img": true, "127.0.0.1:5000/a/b": true,
		"org/img": false, "minimal": false, "macos": false,
	} {
		if got := LooksLikeRegistryRef(n); got != want {
			t.Errorf("LooksLikeRegistryRef(%q) = %v, want %v", n, got, want)
		}
	}
}

func TestPlanFilesValidation(t *testing.T) {
	d := func(title, off, size string, n int64) v1.Descriptor {
		return v1.Descriptor{Size: n, Annotations: map[string]string{AnnotationTitle: title, AnnotationOffset: off, AnnotationFileSize: size}}
	}
	ok := []v1.Descriptor{d("manifest.json", "0", "10", 10), d("disk", "0", "6", 4), d("disk", "4", "6", 2)}
	plan, err := planFiles(ok)
	if err != nil || len(plan) != 2 || len(plan[1].chunks) != 2 {
		t.Fatalf("plan = %+v, err %v", plan, err)
	}
	bad := map[string][]v1.Descriptor{
		"no title":      {d("", "0", "1", 1)},
		"path title":    {d("../etc", "0", "1", 1)},
		"slash":         {d("a/b", "0", "1", 1)},
		"dot":           {d("..", "0", "1", 1)},
		"bad offset":    {d("manifest.json", "x", "1", 1)},
		"neg offset":    {d("manifest.json", "-1", "1", 1)},
		"bad size":      {d("manifest.json", "0", "x", 1)},
		"neg size":      {d("manifest.json", "0", "1", -1)},
		"gap":           {d("manifest.json", "0", "4", 2), d("manifest.json", "3", "4", 1)},
		"size changes":  {d("manifest.json", "0", "4", 2), d("manifest.json", "2", "5", 2)},
		"short file":    {d("manifest.json", "0", "9", 2)},
		"no manifest":   {d("disk", "0", "1", 1)},
		"huge manifest": {d("manifest.json", "0", "2097152", 2097152)},
	}
	for n, layers := range bad {
		if _, err := planFiles(layers); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
}

func TestEmptyFileSurvivesRoundTrip(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, _ := writeBundle(t, "linux", 10)
	if err := os.WriteFile(filepath.Join(dir, "vmlinuz"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(Options{})
	if _, err := c.Push(context.Background(), dir, reg.host()+"/e:1", PushOptions{}); err != nil {
		t.Fatal(err)
	}
	store := image.Store{Root: t.TempDir()}
	res, err := c.Pull(context.Background(), store, reg.host()+"/e:1")
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := store.Resolve(refFor(res.Entry))
	if fi, err := os.Stat(filepath.Join(blob, "vmlinuz")); err != nil || fi.Size() != 0 {
		t.Fatalf("empty kernel: %v %v", fi, err)
	}
}

func TestPullCancelled(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, _ := writeBundle(t, "linux", 3000)
	c := New(Options{ChunkSize: 1024})
	if _, err := c.Push(context.Background(), dir, reg.host()+"/c:1", PushOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	c2 := New(Options{ChunkSize: 1024, Progress: func(string) {
		if calls.Add(1) == 2 {
			cancel()
		}
	}})
	if _, err := c2.Pull(ctx, image.Store{Root: t.TempDir()}, reg.host()+"/c:1"); err == nil {
		t.Fatal("cancelled pull succeeded")
	}
}

func TestReadDoneIgnoresTornLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "done")
	if err := os.WriteFile(p, []byte("0\n1\n2"), 0o600); err != nil {
		t.Fatal(err)
	}
	done, err := readDone(p)
	if err != nil || !done[0] || !done[1] || !done[2] {
		t.Fatalf("done = %v, %v", done, err)
	}
	if _, err := readDone(t.TempDir()); err == nil {
		t.Fatal("reading a directory succeeded")
	}
}

func refFor(e image.Entry) config.ImageRef {
	return config.ImageRef{Name: e.Name, Digest: e.Digest}
}

func TestRepoName(t *testing.T) {
	cases := map[string]string{
		"docker.io/org/img:1": "index.docker.io/org/img",
		"docker.io/img:1":     "index.docker.io/library/img",
		"GHCR.io/org/img:1":   "ghcr.io/org/img",
		"localhost:5000/a/b":  "localhost:5000/a/b",
	}
	for in, want := range cases {
		got, err := RepoName(in)
		if err != nil || got != want {
			t.Errorf("RepoName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestPullRejectsStagedChunkCorruptedAfterLogged(t *testing.T) {
	fr := newFakeRegistry(t)
	dir, disk := writeBundle(t, "linux", 5000)
	c := New(Options{ChunkSize: 1024})
	ref := fr.host() + "/team/img:1.0"
	digest, err := c.Push(context.Background(), dir, ref, PushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	store := image.Store{Root: t.TempDir()}
	fr.failAfter = 3
	if _, err := c.Pull(context.Background(), store, ref); err == nil {
		t.Fatal("interrupted pull succeeded")
	}
	fr.mu.Lock()
	fr.failAfter = -1
	fr.mu.Unlock()
	stage := filepath.Join(store.Root, "tmp", "pull-"+strings.TrimPrefix(digest, "sha256:"))
	f, err := os.OpenFile(filepath.Join(stage, "bundle", "disk.raw"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("damaged"), 0); err != nil { // inside the first, already logged, disk chunk
		t.Fatal(err)
	}
	_ = f.Close()

	if _, err := c.Pull(context.Background(), store, ref); err == nil || !strings.Contains(err.Error(), "does not match its digest") {
		t.Fatalf("pull of a damaged stage = %v", err)
	}
	if store.Has(digest) {
		t.Fatal("a damaged image was committed")
	}
	res, err := c.Pull(context.Background(), store, ref)
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := store.Resolve(refFor(res.Entry))
	got, _ := os.ReadFile(filepath.Join(blob, "disk.raw"))
	if !bytes.Equal(got, disk) {
		t.Fatal("retry did not repair the damaged chunk")
	}
}

func TestPullDoesNotTrustUnmarkedBlobDirectory(t *testing.T) {
	fr := newFakeRegistry(t)
	dir, _ := writeBundle(t, "linux", 100)
	c := New(Options{ChunkSize: 1024})
	ref := fr.host() + "/team/img:1.0"
	digest, err := c.Push(context.Background(), dir, ref, PushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	store := image.Store{Root: t.TempDir()}
	planted := filepath.Join(store.Root, "blobs", strings.TrimPrefix(digest, "sha256:"))
	if err := os.MkdirAll(planted, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(planted, "evil"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := c.Pull(context.Background(), store, ref)
	if err != nil || res.Cached {
		t.Fatalf("pull = %+v, %v; an unmarked directory must not be a cache hit", res, err)
	}
	if _, err := os.Stat(filepath.Join(planted, "evil")); err == nil {
		t.Fatal("unverified contents survived the pull")
	}
	if res, err := c.Pull(context.Background(), store, ref); err != nil || !res.Cached {
		t.Fatalf("second pull = %+v, %v; want a cache hit", res, err)
	}
}

func TestPort5000HintOnForbidden(t *testing.T) {
	forbidden := &transport.Error{StatusCode: http.StatusForbidden}
	for _, host := range []string{"localhost:5000", "127.0.0.1:5000", "[::1]:5000"} {
		if got := port5000Hint(forbidden, host); !strings.Contains(got.Error(), "port 5000 may be taken") || !errors.Is(got, forbidden) {
			t.Errorf("%s: hint missing or error not wrapped: %v", host, got)
		}
	}
	for _, host := range []string{"localhost:5050", "ghcr.io", "reg.example.com:5000"} {
		if got := port5000Hint(forbidden, host); !errors.Is(got, forbidden) || strings.Contains(got.Error(), "5000 may") {
			t.Errorf("%s: unexpected hint: %v", host, got)
		}
	}
	notFound := &transport.Error{StatusCode: http.StatusNotFound}
	if got := port5000Hint(notFound, "localhost:5000"); strings.Contains(got.Error(), "5000 may") {
		t.Errorf("non-403 got a hint: %v", got)
	}
	if got := port5000Hint(errors.New("boom"), "localhost:5000"); strings.Contains(got.Error(), "5000") {
		t.Errorf("non-transport error got a hint: %v", got)
	}
}

// Inspect answers what is in an image from its manifest alone: a Windows disk
// is 20 GB, and doctor asks this of every definition.
func TestInspectReadsOnlyTheManifest(t *testing.T) {
	reg := newFakeRegistry(t)
	dir, disk := writeBundle(t, "linux", 5000)
	ref := reg.host() + "/team/img:1.0"
	// Chunks smaller than the manifest, so it is read in pieces.
	digest, err := New(Options{ChunkSize: 32}).Push(context.Background(), dir, ref, PushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, image.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	want, err := image.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{ref, reg.host() + "/team/img@" + digest} {
		before := reg.gets()
		got, err := New(Options{}).Inspect(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if *got.Manifest != *want || got.DiskSize != uint64(len(disk)) {
			t.Errorf("%s: %+v, manifest %+v", r, got, got.Manifest)
		}
		if n, chunks := reg.gets()-before, int((fi.Size()+31)/32); n != chunks {
			t.Errorf("%s: %d blob reads, want the manifest's %d", r, n, chunks)
		}
	}
}

// The size of a qcow2 is in its header, so doctor can refuse a definition that
// asks for less before anybody downloads the disk (decision 0063).
func TestInspectReadsTheSizeOfAQCOW2(t *testing.T) {
	reg := newFakeRegistry(t)
	push := func(tag, field, file, body string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range map[string]string{
			image.ManifestFile: fmt.Sprintf(`{"schema":1,"arch":"amd64",%q:%q,"disk_format":"qcow2"}`, field, file),
			file:               body,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ref := reg.host() + "/team/img:" + tag
		if _, err := New(Options{ChunkSize: 1 << 20}).Push(context.Background(), dir, ref, PushOptions{}); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	// The start of the file that qemu-img 11.1.2 makes for a 64 GiB disk.
	header := "QFI\xfb\x00\x00\x00\x03\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x10\x00\x00\x00\x10\x00\x00\x00\x00"
	ref := push("good", "disk", "disk.qcow2", header+strings.Repeat("d", 5<<20))
	before := reg.gets()
	got, err := New(Options{}).Inspect(context.Background(), ref)
	if err != nil || got.DiskSize != 64<<30 {
		t.Errorf("size = %d, %v; want %d", got.DiskSize, err, uint64(64<<30))
	}
	if n := reg.gets() - before; n != 2 {
		t.Errorf("%d blob reads, want the manifest and the first of the disk's 6 chunks", n)
	}
	if _, err := New(Options{}).Inspect(context.Background(), push("bad", "disk", "disk.qcow2", strings.Repeat("d", 64))); err == nil || !strings.Contains(err.Error(), "disk.qcow2: not a qcow2 image") {
		t.Errorf("err = %v, want one that names the disk", err)
	}
	// A manifest can carry a disk_format and no disk.
	got, err = New(Options{}).Inspect(context.Background(), push("kernel", "kernel", "vmlinuz", "k"))
	if err != nil || got.DiskSize != 0 {
		t.Errorf("without a disk: size = %d, %v; want 0", got.DiskSize, err)
	}
}

func TestInspectRefusesWhatPullRefuses(t *testing.T) {
	reg := newFakeRegistry(t)
	ctx := context.Background()
	c := New(Options{})
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	plain := reg.host() + "/plain:1"
	r, _ := name.ParseReference(plain)
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ ref, want string }{
		{"NOT A REF", "registry reference"},
		{reg.host() + "/missing:1", "missing"},
		{plain, "not a backroom image"},
		{reg.host() + "/plain@sha256:" + strings.Repeat("0", 64), "pull"},
		{namesMissingFile(t, reg), "is missing from the bundle"},
	} {
		if _, err := c.Inspect(ctx, tc.ref); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Inspect(%s) = %v, want %q", tc.ref, err, tc.want)
		}
		if _, err := c.Pull(ctx, image.Store{Root: t.TempDir()}, tc.ref); err == nil {
			t.Errorf("Pull accepts %s, which Inspect refuses", tc.ref)
		}
	}

	dir, _ := writeBundle(t, "linux", 100)
	ref := reg.host() + "/corrupt:1"
	if _, err := c.Push(ctx, dir, ref, PushOptions{}); err != nil {
		t.Fatal(err)
	}
	reg.corrupt = true
	if _, err := c.Inspect(ctx, ref); err == nil {
		t.Error("accepted a manifest that does not match its digest")
	}
}

// namesMissingFile pushes an image whose manifest.json names a file that the
// image does not hold. Push refuses to make one, so it is built by hand.
func namesMissingFile(t *testing.T, reg *fakeRegistry) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), image.ManifestFile)
	if err := os.WriteFile(p, []byte(`{"schema":1,"arch":"amd64","disk":"disk.raw","disk_format":"raw"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	layers, err := chunkLayers(p, image.ManifestFile, DefaultChunkSize)
	if err != nil {
		t.Fatal(err)
	}
	img := mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), ConfigMediaType)
	if img, err = mutate.Append(img, mutate.Addendum{Layer: layers[0].layer, Annotations: layers[0].annotations}); err != nil {
		t.Fatal(err)
	}
	ref := reg.host() + "/holes:1"
	r, _ := name.ParseReference(ref)
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestMemFileRefusesMoreThanItsSize(t *testing.T) {
	m := make(memFile, 4)
	if n, err := m.WriteAt([]byte("abcd"), 0); n != 4 || err != nil {
		t.Errorf("fits: %d, %v", n, err)
	}
	for _, off := range []int64{-1, 2, 5} {
		if _, err := m.WriteAt([]byte("xyz"), off); err == nil {
			t.Errorf("wrote 3 bytes at %d of a 4 byte file", off)
		}
	}
}
