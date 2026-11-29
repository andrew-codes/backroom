package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	reg "github.com/andrew-codes/backroom/internal/registry"
)

func TestRegistryPushPullAndUpAutoPull(t *testing.T) {
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	src := image.Store{Root: t.TempDir()}
	f := newFake()
	d := f.deps(t, src)
	if code, _, e := execWith(t, d, "image", "import", bundle(t), "base:latest"); code != ExitOK {
		t.Fatalf("import: %s", e)
	}

	target := host + "/team/base:1.0"
	code, out, e := execWith(t, d, "-o", "json", "image", "push", "base", target, "--chunk-size", "1MiB")
	var pushed struct{ Reference, Digest string }
	if code != ExitOK || json.Unmarshal([]byte(out), &pushed) != nil || !strings.HasPrefix(pushed.Digest, "sha256:") {
		t.Fatalf("push: code=%d out=%q err=%q", code, out, e)
	}
	if code, out, _ = execWith(t, d, "image", "push", "base:latest", target); code != ExitOK || !strings.HasPrefix(out, target+" sha256:") {
		t.Fatalf("text push: code=%d out=%q", code, out)
	}

	// A fresh machine: pull by digest, then the cache answers.
	dst := image.Store{Root: t.TempDir()}
	d2 := newFake().deps(t, dst)
	code, out, e = execWith(t, d2, "-o", "json", "image", "pull", host+"/team/base@"+pushed.Digest)
	var pulled struct {
		Image  image.Entry
		Cached bool
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &pulled) != nil || pulled.Cached || pulled.Image.Digest != pushed.Digest {
		t.Fatalf("pull: code=%d out=%q err=%q", code, out, e)
	}
	if code, out, _ = execWith(t, d2, "image", "pull", target); code != ExitOK || !strings.HasSuffix(strings.TrimSpace(out), pushed.Digest) {
		t.Fatalf("text pull: code=%d out=%q", code, out)
	}

	// up on a machine that has nothing pulls the pinned image first.
	f3 := newFake()
	empty := image.Store{Root: t.TempDir()}
	cfg := writeConfig(t, fmt.Sprintf("version: 1\nname: demo\nimage:\n  name: %s/team/base\n  digest: %s\n", host, pushed.Digest))
	code, out, e = execWith(t, f3.deps(t, empty), "--config", cfg, "up")
	if code != ExitOK || len(f3.created) != 1 || !strings.Contains(f3.created[0].ImagePath, strings.TrimPrefix(pushed.Digest, "sha256:")) {
		t.Fatalf("up: code=%d out=%q err=%q created=%+v", code, out, e, f3.created)
	}
	if !strings.Contains(e, "pulled "+pushed.Digest) {
		t.Fatalf("progress not reported on stderr: %q", e)
	}
	// By tag works as well.
	f4 := newFake()
	cfg = writeConfig(t, fmt.Sprintf("version: 1\nname: demo\nimage: {name: %s/team/base, tag: \"1.0\"}\n", host))
	if code, _, e = execWith(t, f4.deps(t, image.Store{Root: t.TempDir()}), "--config", cfg, "up"); code != ExitOK || len(f4.created) != 1 {
		t.Fatalf("up by tag: code=%d err=%q", code, e)
	}
}

func TestRegistryCommandErrors(t *testing.T) {
	store := image.Store{Root: t.TempDir()}
	d := newFake().deps(t, store)
	if code, _, e := execWith(t, d, "image", "push", "nope:1", "localhost:1/x:1"); code != ExitError || !strings.Contains(e, "not found") {
		t.Fatalf("push of a missing image: code=%d err=%q", code, e)
	}
	if code, _, e := execWith(t, d, "image", "import", bundle(t), "base:latest"); code != ExitOK {
		t.Fatalf("import: %s", e)
	}
	if code, _, e := execWith(t, d, "image", "push", "base", "x", "--chunk-size", "lots"); code != ExitError || !strings.Contains(e, "--chunk-size") {
		t.Fatalf("bad chunk size: code=%d err=%q", code, e)
	}
	if code, _, e := execWith(t, d, "image", "push", "base", "localhost:1/x:1", "--insecure"); code != ExitError || e == "" {
		t.Fatalf("push to a dead registry: code=%d err=%q", code, e)
	}
	if code, _, e := execWith(t, d, "image", "pull", "localhost:1/x:1"); code != ExitError || e == "" {
		t.Fatalf("pull from a dead registry: code=%d err=%q", code, e)
	}
	// Without a store, push and pull fail on it.
	broken := Deps{Backend: d.Backend, Images: func() (image.Store, error) { return image.Store{}, fmt.Errorf("store is gone") }}
	for _, args := range [][]string{{"image", "push", "a", "localhost:1/x:1"}, {"image", "pull", "localhost:1/x:1"}} {
		if code, _, e := execWith(t, broken, args...); code != ExitError || !strings.Contains(e, "store is gone") {
			t.Errorf("%v: code=%d err=%q", args, code, e)
		}
	}
	// An image that is not in the store and not a registry name stays a plain not-found.
	f := newFake()
	cfg := writeConfig(t, validYAML)
	if code, _, e := execWith(t, f.deps(t, image.Store{Root: t.TempDir()}), "-c", cfg, "up"); code != ExitError || !strings.Contains(e, "not found") {
		t.Fatalf("up: %d %q", code, e)
	}
}

func TestPushRefusesWindowsToPublicRegistry(t *testing.T) {
	store := image.Store{Root: t.TempDir()}
	staged := t.TempDir()
	for n, b := range map[string]string{
		"manifest.json": `{"schema":1,"arch":"arm64","os":"windows","disk":"d.raw","disk_format":"raw"}`,
		"d.raw":         "disk",
	} {
		if err := os.WriteFile(filepath.Join(staged, n), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dg := "sha256:" + strings.Repeat("c", 64)
	if _, err := store.Commit(staged, dg, "win", "11"); err != nil {
		t.Fatal(err)
	}
	d := newFake().deps(t, store)
	code, _, e := execWith(t, d, "image", "push", "win:11", "ghcr.io/me/win:11")
	if code != ExitError || !strings.Contains(e, "Windows") || !strings.Contains(e, "--allow-public-windows") {
		t.Fatalf("code=%d err=%q", code, e)
	}
}

func TestEnsureImageLeavesLocalNamesAlone(t *testing.T) {
	store := image.Store{Root: t.TempDir()}
	d := Deps{Registry: reg.New}
	_, err := ensureImage(context.Background(), d, store, config.ImageRef{Name: "org/img", Tag: "1"})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
	if o := registryOptions(Deps{Err: os.Stderr}, false, 0); o.Insecure {
		t.Fatal("insecure by default")
	}
	t.Setenv(envInsecure, "true")
	if o := registryOptions(Deps{Err: os.Stderr}, false, 0); !o.Insecure {
		t.Fatal("env var ignored")
	}
}

func TestEnsureImageResolvesNormalizedPulledName(t *testing.T) {
	store := image.Store{Root: t.TempDir()}
	d := newFake().deps(t, store)
	if code, _, e := execWith(t, d, "image", "import", bundle(t), "base:latest"); code != ExitOK {
		t.Fatalf("import: %s", e)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("list: %v %v", entries, err)
	}
	for _, tc := range []struct{ repo, name string }{
		{"index.docker.io/org/img", "docker.io/org/img"},
		{"index.docker.io/library/img", "docker.io/img"},
	} {
		if _, err := store.Tag(tc.repo, "1", entries[0].Digest); err != nil {
			t.Fatal(err)
		}
		// No registry is reachable: a hit must come from the store alone.
		got, err := ensureImage(context.Background(), Deps{Registry: reg.New}, store, config.ImageRef{Name: tc.name, Tag: "1"})
		if err != nil || got == "" {
			t.Errorf("ensureImage(%s) = %q, %v", tc.name, got, err)
		}
	}
}

func TestAutoPullSendsEnvCredentialsOnlyToConfiguredHost(t *testing.T) {
	var authed, anon atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			anon.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		authed.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	t.Setenv(reg.EnvPassword, "s3cret")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	pull := func(envHost string) {
		t.Helper()
		t.Setenv(reg.EnvHost, envHost)
		_, err := ensureImage(context.Background(), Deps{Registry: reg.New}, image.Store{Root: t.TempDir()}, config.ImageRef{Name: host + "/team/base", Tag: "1"})
		if err == nil {
			t.Fatal("pull of a missing image succeeded")
		}
	}
	for _, h := range []string{"", "other.example.com"} {
		pull(h)
		if authed.Load() != 0 || anon.Load() == 0 {
			t.Fatalf("BACKROOM_REGISTRY_HOST=%q: authed=%d anon=%d, want credentials withheld after a challenge", h, authed.Load(), anon.Load())
		}
	}
	pull(host)
	if authed.Load() == 0 {
		t.Fatal("credentials not sent to the configured host")
	}
}
