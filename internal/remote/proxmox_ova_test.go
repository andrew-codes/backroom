package remote

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func sparseDisk(t *testing.T, size int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.qcow2")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if size >= 4 {
		if _, err := f.WriteAt([]byte("QFI\xfb"), 0); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()
	return p
}

// The body announces its exact length and carries a tar with the descriptor
// and the disk, in a multipart form PVE's upload API reads.
func TestOVAUploadBody(t *testing.T) {
	for _, size := range []int64{0, 1, 511, 512, 513, 5000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			disk := sparseDisk(t, size)
			o, err := newOVA(disk, "backroom-0123456789abcdef", "qcow2")
			if err != nil {
				t.Fatal(err)
			}
			if o.file != "backroom-0123456789abcdef.ova" || o.disk != "backroom-0123456789abcdef.qcow2" {
				t.Fatalf("names %q %q", o.file, o.disk)
			}
			if got, want := o.diskVolume("local"), "local:import/backroom-0123456789abcdef.ova/backroom-0123456789abcdef.qcow2"; got != want {
				t.Errorf("disk volume %q, want %q", got, want)
			}
			body, ct, n, err := o.uploadBody()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(body)
			_ = body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if int64(len(raw)) != n {
				t.Fatalf("announced %d bytes, sent %d", n, len(raw))
			}
			_, params, err := mime.ParseMediaType(ct)
			if err != nil {
				t.Fatal(err)
			}
			mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
			var sawContent, sawFile bool
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				switch part.FormName() {
				case "content":
					b, _ := io.ReadAll(part)
					sawContent = string(b) == "import"
				case "filename":
					if part.FileName() != o.file {
						t.Errorf("upload file name %q", part.FileName())
					}
					tr := tar.NewReader(part)
					var names []string
					for {
						h, err := tr.Next()
						if err == io.EOF {
							break
						}
						if err != nil {
							t.Fatal(err)
						}
						names = append(names, h.Name)
						b, _ := io.ReadAll(tr)
						if h.Name == o.disk && int64(len(b)) != size {
							t.Errorf("disk member has %d bytes, want %d", len(b), size)
						}
						if strings.HasSuffix(h.Name, ".ovf") && !strings.Contains(string(b), o.disk) {
							t.Errorf("descriptor does not name the disk: %s", b)
						}
					}
					if len(names) != 2 || !strings.HasSuffix(names[0], ".ovf") || names[1] != o.disk {
						t.Errorf("members %v", names)
					}
					sawFile = true
				}
			}
			if !sawContent || !sawFile {
				t.Errorf("form lacks content=import (%v) or the file (%v)", sawContent, sawFile)
			}
		})
	}
}

func TestNewOVARejects(t *testing.T) {
	if _, err := newOVA(filepath.Join(t.TempDir(), "absent"), "backroom-x", "qcow2"); err == nil {
		t.Error("missing disk accepted")
	}
	if _, err := newOVA(sparseDisk(t, 1), "bad/name", "qcow2"); err == nil || !strings.Contains(err.Error(), "accepts inside an OVA") {
		t.Errorf("unsafe name: %v", err)
	}
	if _, err := importOVA(CreateSpec{DiskFormat: "vmdk", DiskSHA256: strings.Repeat("a", 64)}); err == nil {
		t.Error("vmdk accepted")
	}
	if _, err := importOVA(CreateSpec{DiskFormat: "qcow2", DiskSHA256: "ab"}); err == nil {
		t.Error("short sha accepted")
	}
}

// The fake enforces PVE 8.3's rule: an import upload that is not a .ova is
// refused, and the client shows the server's own reason.
func TestProxmoxFakeRefusesQcow2ImportUpload(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	o, err := newOVA(sparseDisk(t, 4096), "backroom-0123456789abcdef", "qcow2")
	if err != nil {
		t.Fatal(err)
	}
	o.file = "backroom-0123456789abcdef.qcow2"
	err = c.upload(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "invalid filename or wrong extension") || !strings.Contains(err.Error(), "filename") {
		t.Fatalf("qcow2 import upload: %v", err)
	}
	if f.uploads != 0 {
		t.Errorf("uploads = %d", f.uploads)
	}
}

// An archive with no .ovf is accepted by the HTTP call and fails in the task,
// as on a real node.
func TestProxmoxUploadWithoutOVFFails(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "d.qcow2", Size: 1, Mode: 0o644})
	_, _ = tw.Write([]byte{1})
	_ = tw.Close()
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("content", "import")
	part, _ := mw.CreateFormFile("filename", "x.ova")
	_, _ = part.Write(buf.Bytes())
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, c.base+c.nodePath("/storage/local/upload"), &form)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	data, err := c.send(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.task(context.Background(), data); err == nil || !strings.Contains(err.Error(), "no .ovf") {
		t.Fatalf("archive without ovf: %v", err)
	}
}

// A guest cannot import from a disk that is not in the archive.
func TestProxmoxFakeImportFromRules(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "ok")
	for _, src := range []string{
		"local:import/backroom-abababababababab.qcow2",
		"local:import/backroom-abababababababab.ova/other.qcow2",
		"local:import/missing.ova/backroom-abababababababab.qcow2",
	} {
		if msg := f.importFrom(nil, "local-lvm:0,import-from="+src); msg == "" {
			t.Errorf("import-from %s accepted", src)
		}
	}
}

// An early rejection reaches the caller as the server's message, not a broken
// pipe, because the request waits for 100-continue.
func TestProxmoxEarlyRejectionShowsServerMessage(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Expect") != "100-continue" {
			t.Error("upload without Expect: 100-continue")
		}
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"data":null,"message":"Parameter verification failed.\n","errors":{"filename":"invalid filename or wrong extension"}}`)
	}))
	t.Cleanup(srv.Close)
	f := &fakePVE{t: t, srv: srv}
	c := newTestHost(t, f, nil)
	o, err := newOVA(sparseDisk(t, 64<<20), "backroom-0123456789abcdef", "qcow2")
	if err != nil {
		t.Fatal(err)
	}
	err = c.upload(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "filename: invalid filename or wrong extension") || strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("early rejection: %v", err)
	}
}

func TestCutOff(t *testing.T) {
	for _, err := range []error{syscall.EPIPE, syscall.ECONNRESET, io.ErrUnexpectedEOF, errors.New("write: broken pipe"), fmt.Errorf("x: %w", syscall.EPIPE)} {
		if !cutOff(err) {
			t.Errorf("%v not a cut-off", err)
		}
	}
	if cutOff(errors.New("HTTP 400")) {
		t.Error("an API error is not a cut-off")
	}
}

func TestProxmoxCheckWorkingStorage(t *testing.T) {
	f := newFakePVE(t)
	ctx := context.Background()

	// The import storage doubles as the working storage: without disk images
	// PVE cannot extract the disk from the OVA.
	f.badCtnt["local"] = "iso,import"
	err := newTestHost(t, f, nil).Check(ctx)
	if err == nil || !strings.Contains(err.Error(), "import working storage") || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_IMPORT_STORAGE") ||
		!strings.Contains(err.Error(), "BACKROOM_PROXMOX_IMPORT_WORKING_STORAGE") {
		t.Fatalf("import storage without images: %v", err)
	}
	// A named working storage fixes it, and is passed to create.
	f.badCtnt["scratch"] = "images"
	f.storType["scratch"] = "nfs"
	c := newTestHost(t, f, map[string]string{SetImportWorkingStorage: "scratch"})
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	// A block storage cannot take an extracted file.
	f.storType["scratch"] = "lvmthin"
	err = newTestHost(t, f, map[string]string{SetImportWorkingStorage: "scratch"}).Check(ctx)
	if err == nil || !strings.Contains(err.Error(), "not a file based one") {
		t.Errorf("lvm working storage: %v", err)
	}
	f.storType["scratch"] = "dir"
	f.badCtnt["scratch"] = "iso"
	err = newTestHost(t, f, map[string]string{SetImportWorkingStorage: "scratch"}).Check(ctx)
	if err == nil || !strings.Contains(err.Error(), `"scratch" does not allow content type "images"`) {
		t.Errorf("working storage without images: %v", err)
	}

	// Create passes it, and PVE accepts the import.
	f.badCtnt["scratch"] = "images"
	mustCreate(t, c, "scratchy")
	if f.forms["import-working-storage"] != "scratch" {
		t.Errorf("import-working-storage = %q", f.forms["import-working-storage"])
	}
	// Without it, a create against an import storage that has no images is
	// refused by PVE with its own message.
	delete(f.badCtnt, "scratch")
	f.badCtnt["local"] = "iso,import"
	err = newTestHost(t, f, nil).Create(ctx, testSpec(t, "refused"))
	if err == nil || !strings.Contains(err.Error(), "does not support 'images' content type") {
		t.Errorf("create without a working storage: %v", err)
	}
}
