package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

type file struct {
	name, body string
	typeflag   byte
}

func makeTar(t *testing.T, gz bool, files ...file) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w interface {
		Write([]byte) (int, error)
	} = &buf
	var gw *gzip.Writer
	if gz {
		gw = gzip.NewWriter(&buf)
		w = gw
	}
	tw := tar.NewWriter(w)
	for _, f := range files {
		tf := f.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		h := &tar.Header{Name: f.name, Mode: 0o644, Typeflag: tf}
		if tf == tar.TypeReg {
			h.Size = int64(len(f.body))
		}
		if tf == tar.TypeSymlink {
			h.Linkname = "/etc/passwd"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg {
			_, _ = tw.Write([]byte(f.body))
		}
	}
	_ = tw.Close()
	if gw != nil {
		_ = gw.Close()
	}
	return buf.Bytes()
}

var goodFiles = []file{
	{name: "manifest.json", body: `{"schema":1,"arch":"amd64","kernel":"vmlinuz","initrd":"initrd.img","cmdline":"console=tty0"}`},
	{name: "vmlinuz", body: "kernel"},
	{name: "initrd.img", body: "initrd"},
}

func digestOf(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func TestImportResolveList(t *testing.T) {
	s := Store{Root: t.TempDir()}
	for _, gz := range []bool{false, true} {
		data := makeTar(t, gz, goodFiles...)
		e, err := s.Import(context.Background(), bytes.NewReader(data), "ubuntu/base", "1.0", digestOf(data))
		if err != nil {
			t.Fatalf("gz=%v: %v", gz, err)
		}
		if e.Digest != digestOf(data) || e.Name != "ubuntu/base" || e.Tag != "1.0" || e.Size == 0 {
			t.Errorf("entry = %+v", e)
		}
		byTag, err := s.Resolve(config.ImageRef{Name: "ubuntu/base", Tag: "1.0"})
		if err != nil {
			t.Fatal(err)
		}
		byDigest, err := s.Resolve(config.ImageRef{Name: "other", Digest: e.Digest})
		if err != nil || byDigest != byTag {
			t.Fatalf("by digest = %q, %v; by tag = %q", byDigest, err, byTag)
		}
		m, err := LoadManifest(byTag)
		if err != nil || m.Kernel != "vmlinuz" || m.Cmdline != "console=tty0" {
			t.Fatalf("manifest = %+v, %v", m, err)
		}
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].Name != "ubuntu/base" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	// Re-importing the same bytes under a new tag reuses the blob.
	data := makeTar(t, false, goodFiles...)
	if _, err := s.Import(context.Background(), bytes.NewReader(data), "ubuntu/base", "", ""); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.List(); len(list) != 2 || list[1].Tag != "latest" {
		t.Errorf("list = %+v", list)
	}
}

func TestImportRejects(t *testing.T) {
	data := makeTar(t, false, goodFiles...)
	tests := map[string]struct {
		body  []byte
		name  string
		want  string
		wantD string
	}{
		"digest mismatch": {data, "base", "digest mismatch", "sha256:" + strings.Repeat("a", 64)},
		"bad name":        {data, "Bad Name", "image.name", ""},
		"empty":           {nil, "base", "empty or truncated", ""},
		"not a tar":       {bytes.Repeat([]byte("x"), 2048), "base", "not a valid tar", ""},
		"subdirectory":    {makeTar(t, false, file{name: "d/manifest.json", body: "{}"}), "base", "flat", ""},
		"traversal":       {makeTar(t, false, file{name: "../x", body: "x"}), "base", "flat", ""},
		"symlink":         {makeTar(t, false, file{name: "link", typeflag: tar.TypeSymlink}), "base", "only regular files", ""},
		"no manifest":     {makeTar(t, false, file{name: "vmlinuz", body: "k"}), "base", "manifest", ""},
		"missing kernel": {makeTar(t, false, file{name: "manifest.json", body: `{"schema":1,"arch":"amd64","kernel":"vmlinuz"}`}),
			"base", "missing from the bundle", ""},
		"wrong arch": {makeTar(t, false, file{name: "manifest.json", body: `{"schema":1,"arch":"mips","kernel":"k"}`}, file{name: "k", body: "k"}),
			"base", "arch", ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			s := Store{Root: t.TempDir()}
			_, err := s.Import(context.Background(), bytes.NewReader(tc.body), tc.name, "v1", tc.wantD)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if list, _ := s.List(); len(list) != 0 {
				t.Errorf("a rejected import left refs behind: %+v", list)
			}
		})
	}
}

func TestResolveNotFound(t *testing.T) {
	s := Store{Root: t.TempDir()}
	for _, ref := range []config.ImageRef{
		{Name: "nope", Tag: "1"},
		{Name: "nope", Digest: "sha256:" + strings.Repeat("b", 64)},
	} {
		if _, err := s.Resolve(ref); !errors.Is(err, ErrNotFound) {
			t.Errorf("%+v: err = %v", ref, err)
		}
	}
	if _, err := s.Resolve(config.ImageRef{Name: "x", Digest: "../../etc"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("malformed digest must be rejected as invalid, got %v", err)
	}
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Errorf("empty store list = %+v, %v", list, err)
	}
}

func TestImportFileAndURL(t *testing.T) {
	data := makeTar(t, true, goodFiles...)
	path := filepath.Join(t.TempDir(), "img.tgz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s := Store{Root: t.TempDir()}
	if _, err := s.ImportFile(context.Background(), path, "a", "1", digestOf(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportFile(context.Background(), path+".missing", "a", "1", ""); err == nil {
		t.Error("missing file must fail")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/img.tgz" {
			_, _ = w.Write(data)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if _, err := s.ImportURL(context.Background(), srv.URL+"/img.tgz", "b", "1", digestOf(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportURL(context.Background(), srv.URL+"/nope", "b", "2", ""); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("404 err = %v", err)
	}
	if _, err := s.ImportURL(context.Background(), "ftp://x/y", "b", "3", ""); err == nil {
		t.Error("non-http scheme must fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Import(ctx, bytes.NewReader(data), "c", "1", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled import err = %v", err)
	}
}

func TestManifestDiskImage(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("disk.qcow2", "d")
	write(ManifestFile, `{"schema":1,"arch":"amd64","disk":"disk.qcow2","disk_format":"qcow2"}`)
	if m, err := LoadManifest(dir); err != nil || m.Disk != "disk.qcow2" {
		t.Fatalf("%+v, %v", m, err)
	}
	for _, f := range []string{"vmdk", "vdi", "vhd"} {
		write("disk."+f, "d")
		write(ManifestFile, `{"schema":1,"arch":"amd64","disk":"disk.`+f+`","disk_format":"`+f+`"}`)
		if m, err := LoadManifest(dir); err != nil || m.DiskFormat != f {
			t.Errorf("%s disk: %+v, %v", f, m, err)
		}
	}
	write("base.vhdx", "d")
	write(ManifestFile, `{"schema":1,"arch":"amd64","disk":"base.vhdx","disk_format":"vhdx"}`)
	if m, err := LoadManifest(dir); err != nil || m.DiskFormat != "vhdx" {
		t.Fatalf("vhdx: %+v, %v", m, err)
	}
	write("rootfs.tar.gz", "d")
	write(ManifestFile, `{"schema":1,"arch":"amd64","disk":"rootfs.tar.gz","disk_format":"rootfs"}`)
	if m, err := LoadManifest(dir); err != nil || m.DiskFormat != DiskRootFS {
		t.Fatalf("rootfs: %+v, %v", m, err)
	}
	for body, want := range map[string]string{
		`{"schema":1,"arch":"arm64","os":"windows","disk":"rootfs.tar.gz","disk_format":"rootfs"}`:           "root file system for WSL2",
		`{"schema":1,"arch":"amd64","kernel":"rootfs.tar.gz","disk":"rootfs.tar.gz","disk_format":"rootfs"}`: "root file system for WSL2",
		`{"schema":2,"arch":"amd64","kernel":"x"}`:                                                           "schema",
		`{"schema":1,"arch":"amd64"}`:                                                                        "kernel or disk",
		`{"schema":1,"arch":"amd64","initrd":"i","disk":"disk.qcow2","disk_format":"raw"}`:                   "need a kernel",
		`{"schema":1,"arch":"amd64","disk":"disk.qcow2","disk_format":"bogus"}`:                              "disk_format",
		`{"schema":1,"arch":"amd64","disk":"../disk.qcow2","disk_format":"raw"}`:                             "without separators",
		`not json`: "parse",
	} {
		write(ManifestFile, body)
		if _, err := LoadManifest(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
	if _, err := LoadManifest(t.TempDir()); err == nil {
		t.Error("missing manifest must fail")
	}
}

func TestManifestWindowsARM64(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("win.qcow2", "d")
	write("vars.fd", "v")
	good := `{"schema":1,"arch":"arm64","os":"windows","disk":"win.qcow2","disk_format":"qcow2","uefi_vars":"vars.fd"}`
	write(ManifestFile, good)
	m, err := LoadManifest(dir)
	if err != nil || m.GuestOS() != OSWindows || m.UEFIVars != "vars.fd" {
		t.Fatalf("%+v, %v", m, err)
	}
	write(ManifestFile, `{"schema":1,"arch":"arm64","disk":"win.qcow2","disk_format":"raw"}`)
	if m, err := LoadManifest(dir); err != nil || m.GuestOS() != OSLinux || m.Arch != "arm64" {
		t.Fatalf("arm64 linux image: %+v, %v", m, err)
	}
	write(ManifestFile, `{"schema":1,"arch":"amd64","os":"windows","disk":"win.qcow2","disk_format":"qcow2"}`)
	if m, err := LoadManifest(dir); err != nil || m.GuestOS() != OSWindows || m.Arch != "amd64" {
		t.Fatalf("windows amd64 image: %+v, %v", m, err)
	}
	if (&Manifest{}).GuestOS() != OSLinux {
		t.Error("default guest os must be linux")
	}
	for body, want := range map[string]string{
		`{"schema":1,"arch":"amd64","os":"beos","disk":"win.qcow2","disk_format":"qcow2"}`:                       "os",
		`{"schema":1,"arch":"arm64","os":"windows","kernel":"win.qcow2"}`:                                        "kernel is not allowed",
		`{"schema":1,"arch":"amd64","disk":"win.qcow2","disk_format":"qcow2","uefi_vars":"vars.fd"}`:             "uefi_vars",
		`{"schema":1,"arch":"arm64","os":"windows","disk":"win.qcow2","disk_format":"qcow2","uefi_vars":"x.fd"}`: "missing from the bundle",
	} {
		write(ManifestFile, body)
		if _, err := LoadManifest(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
}

func TestCommitTagAndHas(t *testing.T) {
	s := Store{Root: t.TempDir()}
	staged := t.TempDir()
	for n, b := range map[string]string{"manifest.json": `{"schema":1,"arch":"amd64","kernel":"k"}`, "k": "kernel"} {
		if err := os.WriteFile(filepath.Join(staged, n), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dg := "sha256:" + strings.Repeat("a", 64)
	if s.Has(dg) {
		t.Fatal("empty store has the image")
	}
	e, err := s.Commit(staged, dg, "localhost:5000/team/img", "1.0")
	if err != nil || !s.Has(dg) || e.Size == 0 {
		t.Fatalf("commit: %+v %v", e, err)
	}
	// The ref file name must not hold a colon: Windows cannot create one.
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].Name != "localhost:5000/team/img" || list[0].Tag != "1.0" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if strings.Contains(s.refPath("localhost:5000/team/img", "1.0"), ":5000") {
		t.Fatal("ref path keeps the colon")
	}
	if _, err := s.Tag("other", "2", dg); err != nil {
		t.Fatal(err)
	}
	if e, err := s.Tag("other", "", dg); err != nil || e.Tag != "" {
		t.Fatalf("tagless: %+v %v", e, err)
	}
	if _, err := s.Tag("other", "2", "sha256:"+strings.Repeat("b", 64)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tag of a missing image: %v", err)
	}
	if _, err := s.Tag("other", "2", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tag of a bad digest: %v", err)
	}
	if _, err := s.Commit(staged, "nope", "x", "1"); err == nil {
		t.Fatal("bad digest accepted")
	}
	if _, err := s.Commit(staged, dg, "BAD NAME", "1"); err == nil {
		t.Fatal("bad name accepted")
	}
	other := "sha256:" + strings.Repeat("d", 64)
	if _, err := s.Commit(t.TempDir(), other, "x", "1"); err == nil {
		t.Fatal("bundle without a manifest accepted")
	}
	if _, err := s.PullDir("nope"); err == nil {
		t.Fatal("bad digest accepted by PullDir")
	}
	dir, err := s.PullDir(dg)
	if err != nil || !strings.HasSuffix(dir, "pull-"+strings.Repeat("a", 64)) {
		t.Fatalf("pull dir = %q, %v", dir, err)
	}
	// A commit of an already stored digest keeps the stored bundle and still tags.
	again := t.TempDir()
	_ = os.WriteFile(filepath.Join(again, "manifest.json"), []byte(`{"schema":1,"arch":"amd64","kernel":"k"}`), 0o600)
	_ = os.WriteFile(filepath.Join(again, "k"), []byte("kernel"), 0o600)
	if _, err := s.Commit(again, dg, "x", ""); err != nil {
		t.Fatal(err)
	}
}

func anyFile(string) bool { return true }

func TestManifestTPMOnlyForWindows(t *testing.T) {
	no := false
	for arch, wantOK := range map[string]bool{"amd64": true, "arm64": true} {
		m := &Manifest{Schema: 1, Arch: arch, OS: OSWindows, Disk: "d", DiskFormat: "qcow2", TPM: &no}
		if err := m.validate(anyFile); wantOK && err != nil && strings.Contains(err.Error(), "tpm") {
			t.Errorf("%s Windows tpm err = %v", arch, err)
		}
	}
	linux := &Manifest{Schema: 1, Arch: "amd64", Disk: "d", DiskFormat: "qcow2", TPM: &no}
	if err := linux.validate(anyFile); err == nil || !strings.Contains(err.Error(), "tpm") {
		t.Errorf("Linux tpm err = %v", err)
	}
}

func TestManifestAgentChannel(t *testing.T) {
	base := Manifest{Schema: 1, Arch: "amd64", Kernel: "k", Initrd: "i"}
	good := base
	good.AgentChannel = AgentVirtioSerial
	if err := good.validate(anyFile); err != nil {
		t.Errorf("amd64 Linux virtio-serial: %v", err)
	}
	for name, m := range map[string]Manifest{
		"unknown channel": {Schema: 1, Arch: "amd64", Kernel: "k", Initrd: "i", AgentChannel: "vsock"},
		"arm64":           {Schema: 1, Arch: "arm64", Kernel: "k", Initrd: "i", AgentChannel: AgentVirtioSerial},
		"windows":         {Schema: 1, Arch: "amd64", OS: OSWindows, Disk: "d", DiskFormat: "qcow2", AgentChannel: AgentVirtioSerial},
	} {
		if err := m.validate(anyFile); err == nil || !strings.Contains(err.Error(), "agent_channel") {
			t.Errorf("%s: err = %v, want an agent_channel error", name, err)
		}
	}
}
