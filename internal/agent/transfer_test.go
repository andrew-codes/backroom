package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFile(t *testing.T, p string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatal(err)
	}
}

// agentTemp points the temp folder, where the agent stages each transfer, at an
// empty folder and returns a check that fails the test when a staging file is
// left there. On Windows a get once left its packed copy of the tree behind
// after every copy out of the guest, because it removed the staging file while
// the file was still open. Call it after serveOn, whose socket path must stay
// short.
func agentTemp(t *testing.T) (noStaging func(after string)) {
	t.Helper()
	dir := t.TempDir()
	for _, v := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(v, dir)
	}
	if got := os.TempDir(); got != dir {
		t.Fatalf("temp folder is %s, want %s", got, dir)
	}
	return func(after string) {
		t.Helper()
		left, err := filepath.Glob(filepath.Join(dir, "backroom-xfer-*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(left) > 0 {
			t.Errorf("%s left %d staging files: %v", after, len(left), left)
		}
	}
}

func TestPutAndGetFileAcrossChunks(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	ctx := context.Background()
	work := t.TempDir()
	// More than two chunks, so the stream is split and reassembled.
	payload := make([]byte, 2*ChunkSize+12345)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(work, "blob.bin")
	writeFile(t, src, payload, 0o640)

	guest := filepath.Join(work, "guest")
	if err := os.Mkdir(guest, 0o755); err != nil {
		t.Fatal(err)
	}
	// Into an existing directory: keeps the base name.
	if err := c.Put(ctx, src, guest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(guest, "blob.bin"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("put into dir: len=%d err=%v", len(got), err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(guest, "blob.bin")); fi.Mode().Perm() != 0o640 {
			t.Errorf("mode = %v", fi.Mode().Perm())
		}
	}
	// To a new name.
	if err := c.Put(ctx, src, filepath.Join(guest, "renamed.bin")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(guest, "renamed.bin")); !bytes.Equal(got, payload) {
		t.Error("put to new name differs")
	}

	// Get: into a directory and to a new name.
	out := filepath.Join(work, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, filepath.Join(guest, "blob.bin"), out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "blob.bin")); !bytes.Equal(got, payload) {
		t.Error("get into dir differs")
	}
	noStaging("get into a directory")
	if err := c.Get(ctx, filepath.Join(guest, "blob.bin"), filepath.Join(work, "copy.bin")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(work, "copy.bin")); !bytes.Equal(got, payload) {
		t.Error("get to new name differs")
	}
	noStaging("get to a new name")
}

func TestPutAndGetDirectory(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	ctx := context.Background()
	work := t.TempDir()
	tree := filepath.Join(work, "tree")
	writeFile(t, filepath.Join(tree, "a.txt"), []byte("a"), 0o644)
	writeFile(t, filepath.Join(tree, "sub", "b.txt"), []byte("b"), 0o644)
	if err := os.MkdirAll(filepath.Join(tree, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(work, "dst")
	if err := c.Put(ctx, tree, dst); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"a.txt": "a", "sub/b.txt": "b"} {
		if got, err := os.ReadFile(filepath.Join(dst, p)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", p, got, err)
		}
	}
	if fi, err := os.Stat(filepath.Join(dst, "empty")); err != nil || !fi.IsDir() {
		t.Errorf("empty dir: %v", err)
	}

	back := filepath.Join(work, "back")
	if err := os.Mkdir(back, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, dst, back); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(back, "dst", "sub", "b.txt")); err != nil || string(got) != "b" {
		t.Errorf("round trip = %q, %v", got, err)
	}
	noStaging("get of a directory")
}

func TestPutGetErrors(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	ctx := context.Background()
	work := t.TempDir()
	if err := c.Put(ctx, filepath.Join(work, "missing"), work); err == nil {
		t.Error("put of a missing file must fail")
	}
	if err := c.Get(ctx, filepath.Join(work, "missing"), work); err == nil || !strings.Contains(err.Error(), "guest get") {
		t.Errorf("get of a missing file: %v", err)
	}
	noStaging("a failed get")
	if r := handle(ctx, Request{ID: 1, Op: OpPut, Xfer: "zz", Path: "/x"}); !strings.Contains(r.Error, "invalid transfer id") {
		t.Errorf("bad xfer: %+v", r)
	}
	if r := handle(ctx, Request{ID: 1, Op: OpPut, Xfer: "00112233"}); !strings.Contains(r.Error, "no path") {
		t.Errorf("no path: %+v", r)
	}
	if r := handle(ctx, Request{ID: 1, Op: OpGet, Xfer: "00112233"}); !strings.Contains(r.Error, "no path") {
		t.Errorf("get no path: %+v", r)
	}
	if r := handle(ctx, Request{ID: 1, Op: OpGet, Xfer: "bad!", Path: "/x"}); !strings.Contains(r.Error, "invalid transfer id") {
		t.Errorf("get bad xfer: %+v", r)
	}
	// Unpacking a stream that is not a tar fails and leaves nothing staged.
	if r := handle(ctx, Request{ID: 1, Op: OpPut, Xfer: "0011223344", Path: filepath.Join(work, "x"), Data: []byte("not a tar"), Last: true}); r.Error == "" {
		t.Errorf("garbage stream accepted: %+v", r)
	}
	noStaging("a put of a stream that is not a tar")
}

// A get that fails part way, after its first chunk staged the packed tree, must
// still remove the staging file, and a later chunk of the same transfer must
// fail instead of returning data.
func TestGetReadFailureRemovesStaging(t *testing.T) {
	noStaging := agentTemp(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "notes.txt")
	writeFile(t, src, []byte("staged for a copy out of the guest\n"), 0o644)
	const xfer = "0123456789abcdef"
	first := handle(ctx, Request{ID: 1, Op: OpGet, Xfer: xfer, Path: src, Length: 16})
	if first.Error != "" || first.Done || len(first.Data) != 16 {
		t.Fatalf("first chunk: error %q, done %v, %d bytes", first.Error, first.Done, len(first.Data))
	}
	if r := handle(ctx, Request{ID: 2, Op: OpGet, Xfer: xfer, Path: src, Offset: -1, Length: 16}); !strings.Contains(r.Error, "negative offset") || r.Data != nil {
		t.Errorf("chunk at a negative offset: error %q, %d bytes", r.Error, len(r.Data))
	}
	noStaging("a get whose chunk could not be read")
	if r := handle(ctx, Request{ID: 3, Op: OpGet, Xfer: xfer, Path: src, Offset: 16, Length: 16}); r.Error == "" || r.Data != nil {
		t.Errorf("chunk after the staging file is gone: error %q, %d bytes", r.Error, len(r.Data))
	}
	noStaging("a get whose staging file was gone")
}

// stopAtDial makes c cancel the copy's context when it dials its nth
// connection to the agent, the way an interrupt stops backroom between two
// chunks. Every connection carries one request.
func stopAtDial(c *Client, n int, cancel context.CancelFunc) {
	sock := c.Socket
	dials := 0
	c.Dial = func(ctx context.Context) (io.ReadWriteCloser, error) {
		if dials++; dials == n {
			cancel()
		}
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
}

func randomFile(t *testing.T, p string, size int) {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, data, 0o644)
}

// A cp into the guest that stops before its last chunk, as when
// backroom is interrupted, must not leave its staging file in the guest.
func TestPutStoppedPartWayLeavesNoStaging(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	work := t.TempDir()
	src := filepath.Join(work, "big.bin")
	randomFile(t, src, 3*ChunkSize)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopAtDial(&c, 2, cancel)
	if err := c.Put(ctx, src, filepath.Join(work, "guest.bin")); err == nil {
		t.Fatal("a put stopped after its first chunk succeeded")
	}
	noStaging("a put stopped after its first chunk")
}

// A cp out of the guest that stops before its last chunk must not
// leave the packed copy of the tree in the guest.
func TestGetStoppedPartWayLeavesNoStaging(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	work := t.TempDir()
	src := filepath.Join(work, "big.bin")
	randomFile(t, src, 3*ChunkSize)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopAtDial(&c, 2, cancel)
	if err := c.Get(ctx, src, filepath.Join(work, "host.bin")); err == nil {
		t.Fatal("a get stopped after its first chunk succeeded")
	}
	noStaging("a get stopped after its first chunk")
}

// When the host cannot write what a cp out of the guest sends, it
// stops asking for chunks, and the guest must not keep the packed copy.
func TestGetWhoseHostWriteFailsLeavesNoStaging(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	work := t.TempDir()
	src := filepath.Join(work, "big.bin")
	randomFile(t, src, 3*ChunkSize)
	notADir := filepath.Join(work, "not-a-dir")
	writeFile(t, notADir, []byte("a file where the destination's folder should be"), 0o644)
	if err := c.Get(context.Background(), src, filepath.Join(notADir, "host.bin")); err == nil {
		t.Fatal("a get into a path under a file succeeded")
	}
	noStaging("a get whose host side failed")
}

// A cp out whose tar stream ends exactly at a chunk boundary needs one more,
// empty chunk to tell the guest it is done. Get must not return before that
// chunk is answered, or a cp that exits right away leaves the staging file. A
// file of 765 blocks makes a stream of two chunks: a 512 byte header, the
// file, and the 1024 byte end of the archive.
func TestGetEndingAtAChunkBoundaryLeavesNoStaging(t *testing.T) {
	c := serveOn(t)
	noStaging := agentTemp(t)
	work := t.TempDir()
	src := filepath.Join(work, "boundary.bin")
	randomFile(t, src, 2*ChunkSize-512-1024)
	if err := c.Get(context.Background(), src, filepath.Join(work, "host.bin")); err != nil {
		t.Fatal(err)
	}
	noStaging("a get whose stream ends at a chunk boundary")
}

// cutConn is a connection to the agent that ends part way through the
// agent's answer when left is set: its reads return io.EOF once left bytes have
// come through, the way a Hyper-V COM pipe ended a get answer the guest was
// still writing. A left of -1 passes everything. read counts the bytes it
// passed.
type cutConn struct {
	net.Conn
	left int
	read int
}

func (d *cutConn) Read(p []byte) (int, error) {
	if d.left == 0 {
		return 0, io.EOF
	}
	if d.left > 0 && len(p) > d.left {
		p = p[:d.left]
	}
	n, err := d.Conn.Read(p)
	d.read += n
	if d.left > 0 {
		d.left -= n
	}
	return n, err
}

// dialCutting makes c's connections to the agent for which cut is true end
// after keep bytes of the answer, and returns every connection c opens, in
// order. cut gets the number of the connection, from 1. Every connection
// carries one request.
func dialCutting(c *Client, cut func(n int) bool, keep int) *[]*cutConn {
	sock := c.Socket
	var conns []*cutConn
	c.Dial = func(ctx context.Context) (io.ReadWriteCloser, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, err
		}
		cc := &cutConn{Conn: conn, left: -1}
		conns = append(conns, cc)
		if cut(len(conns)) {
			cc.left = keep
		}
		return cc, nil
	}
	return &conns
}

// treeDiff says how dst differs from src, a file or a folder, or returns ""
// when dst holds exactly the files and folders of src with the same bytes.
func treeDiff(src, dst string) string {
	read := func(root string) (map[string]string, error) {
		got := map[string]string{}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			if d.IsDir() {
				got[rel] = "folder"
				return nil
			}
			data, err := os.ReadFile(p)
			got[rel] = string(data)
			return err
		})
		return got, err
	}
	want, err := read(src)
	if err != nil {
		return err.Error()
	}
	got, err := read(dst)
	if err != nil {
		return err.Error()
	}
	for rel, data := range want {
		if g, ok := got[rel]; !ok {
			return rel + " is missing"
		} else if g != data {
			return rel + " differs"
		}
	}
	for rel := range got {
		if _, ok := want[rel]; !ok {
			return rel + " was not in the source"
		}
	}
	return ""
}

// Wherever a dropped connection cuts a cp out of the guest, the copy either
// has every file of the source whole or fails with an error that names the
// lost connection. On a Windows Hyper-V guest a drop during the first chunk was
// reported as "empty archive", and a drop between two files of a folder ended
// as a success with only the files before it. A get asks for a chunk again
// after a drop (decision 0070), so one drop leaves the copy whole, and only a
// drop on every ask fails it.
//
// The check is bounded: for each source below it cuts every answer of the
// copy, the closing empty one and the abort that ends the transfer included,
// after 0 bytes, 1 byte, half of it and all but its last 32 bytes, once, and
// on that connection and every one after it. The client is a Hyper-V
// guest's, whose chunks are small.
func TestGetEitherCopiesWholeOrNamesTheLostConnection(t *testing.T) {
	// The agent's socket goes in the temp folder before agentTemp moves it:
	// a Unix socket's path is short.
	c := serveOn(t)
	c.Chunk = COMChunk
	chunk := c.getSize()
	agentTemp(t)
	work := t.TempDir()
	big := filepath.Join(work, "big.bin")
	randomFile(t, big, 2*chunk+12345)
	// A 512 byte header, the file and the 1024 byte end of the archive make
	// exactly two chunks, so the copy asks for a third, empty one.
	edge := filepath.Join(work, "edge.bin")
	randomFile(t, edge, 2*chunk-512-1024)
	empty := filepath.Join(work, "empty.bin")
	writeFile(t, empty, nil, 0o644)
	small := filepath.Join(work, "small")
	writeFile(t, filepath.Join(small, "x.txt"), []byte("x"), 0o644)
	writeFile(t, filepath.Join(small, "sub", "y.txt"), []byte("y"), 0o644)
	if err := os.MkdirAll(filepath.Join(small, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The tar of tree is a header for tree/, then a header and 30 blocks for
	// a.bin: exactly one chunk, so b.bin's header opens the second chunk.
	tree := filepath.Join(work, "tree")
	randomFile(t, filepath.Join(tree, "a.bin"), chunk-2*512)
	randomFile(t, filepath.Join(tree, "b.bin"), 10000)
	var packed bytes.Buffer
	if err := packTar(&packed, tree, ""); err != nil {
		t.Fatal(err)
	}
	second, err := tar.NewReader(bytes.NewReader(packed.Bytes()[chunk:])).Next()
	if err != nil || second.Name != "tree/b.bin" {
		t.Fatalf("the second chunk of tree does not open with b.bin's header: %v, %v", second, err)
	}

	ctx := context.Background()
	for _, src := range []string{big, edge, empty, small, tree} {
		t.Run(filepath.Base(src), func(t *testing.T) {
			t.Parallel()
			whole := c
			answers := dialCutting(&whole, func(int) bool { return false }, 0)
			if err := whole.Get(ctx, src, filepath.Join(t.TempDir(), "copy")); err != nil {
				t.Fatalf("Get with no drop: %v", err)
			}
			// The first answers carry the stream. What follows them, the
			// closing empty chunk and the abort that ends the transfer, the
			// copy does not need: the stream ends with its own end blocks,
			// and Get does not report a failed abort.
			var stream bytes.Buffer
			if err := packTar(&stream, src, ""); err != nil {
				t.Fatal(err)
			}
			carrying := (stream.Len() + chunk - 1) / chunk
			for i, answer := range *answers {
				needed := i < carrying
				for _, keep := range []int{0, 1, answer.read / 2, answer.read - 32} {
					dropped := keep >= 0 && keep < answer.read
					for _, every := range []bool{false, true} {
						cut := c
						dialCutting(&cut, func(n int) bool { return n == i+1 || (every && n > i+1) }, keep)
						dst := filepath.Join(t.TempDir(), "copy")
						err := cut.Get(ctx, src, dst)
						what := fmt.Sprintf("answer %d of %d cut after %d bytes", i+1, len(*answers), keep)
						if every {
							what += ", and every answer after it"
						}
						switch {
						case err == nil && every && needed && dropped:
							t.Errorf("%s: Get succeeded, though the stream never came whole after the cut", what)
						case err == nil:
							if diff := treeDiff(src, dst); diff != "" {
								t.Errorf("%s: Get succeeded, but %s", what, diff)
							}
						case !every:
							t.Errorf("%s: Get failed with %q, though a chunk is asked for again after one drop", what, err)
						case !needed:
							t.Errorf("%s: Get failed with %q, though the copy had the whole stream before the cut", what, err)
						case !strings.Contains(err.Error(), "lost the connection to the guest agent"):
							t.Errorf("%s: Get failed with %q, which does not name the lost connection", what, err)
						}
					}
				}
			}
		})
	}
}

func TestPackTarRejectsSpecialFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a unix socket file")
	}
	dir, err := os.MkdirTemp("", "brtar")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := packTar(&bytes.Buffer{}, "/dev/null", ""); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("device: %v", err)
	}
}

// tarOf builds an archive from (name, typeflag, linkname, body) entries.
func tarOf(t *testing.T, entries ...tar.Header) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i := range entries {
		h := entries[i]
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte("x"))
		}
	}
	_ = tw.Close()
	return bytes.NewReader(buf.Bytes())
}

func TestExtractTarRefusesUnsafeArchives(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	cases := map[string][]tar.Header{
		"parent traversal":   {{Name: "top/../../evil", Typeflag: tar.TypeReg, Mode: 0o644}},
		"absolute name":      {{Name: "/etc/evil", Typeflag: tar.TypeReg, Mode: 0o644}},
		"second top level":   {{Name: "top/", Typeflag: tar.TypeDir, Mode: 0o755}, {Name: "other", Typeflag: tar.TypeReg, Mode: 0o644}},
		"device node":        {{Name: "top", Typeflag: tar.TypeChar, Mode: 0o644}},
		"hard link":          {{Name: "top", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}},
		"write through link": {{Name: "top/", Typeflag: tar.TypeDir, Mode: 0o755}, {Name: "top/l", Typeflag: tar.TypeSymlink, Linkname: "/tmp"}, {Name: "top/l/evil", Typeflag: tar.TypeReg, Mode: 0o644}},
	}
	victim := t.TempDir()
	if err := os.Chmod(victim, 0o500); err != nil {
		t.Fatal(err)
	}
	cases["chmod through link"] = []tar.Header{{Name: "top/", Typeflag: tar.TypeDir, Mode: 0o755}, {Name: "top/l", Typeflag: tar.TypeSymlink, Linkname: victim}, {Name: "top/l/", Typeflag: tar.TypeDir, Mode: 0o777}}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst")
			if err := extractTar(tarOf(t, entries...), dst); err == nil {
				t.Fatal("unsafe archive accepted")
			}
			if _, err := os.Lstat("/tmp/evil"); err == nil {
				t.Fatal("wrote outside the destination")
			}
		})
	}
	if fi, err := os.Stat(victim); err != nil || fi.Mode().Perm() != 0o500 {
		t.Errorf("link target was chmodded: %v %v", fi, err)
	}
	if err := extractTar(bytes.NewReader(nil), t.TempDir()); err == nil {
		t.Error("empty archive accepted")
	}
}

func TestExtractTarAcceptsDotDotInsideNames(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "dst")
	err := extractTar(tarOf(t,
		tar.Header{Name: "top/", Typeflag: tar.TypeDir, Mode: 0o755},
		tar.Header{Name: "top/release..notes", Typeflag: tar.TypeReg, Mode: 0o644},
		tar.Header{Name: "top/a..b/", Typeflag: tar.TypeDir, Mode: 0o755},
		tar.Header{Name: "top/a..b/v1..2.txt", Typeflag: tar.TypeReg, Mode: 0o644},
	), dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"release..notes", "a..b/v1..2.txt"} {
		if _, err := os.Stat(filepath.Join(dst, p)); err != nil {
			t.Errorf("%s not extracted: %v", p, err)
		}
	}
}

func TestMountValidation(t *testing.T) {
	if r := handle(context.Background(), Request{ID: 1, Op: OpMount}); r.Error == "" {
		t.Error("an empty mount request must fail")
	}
	c := serveOn(t)
	err := c.Mount(context.Background(), "tag", filepath.Join(t.TempDir(), "m"), "9p", "trans=virtio", true)
	if err == nil || !strings.Contains(err.Error(), "guest mount") {
		t.Errorf("mount without privileges or a 9p device: %v", err)
	}
}

func TestPutAsFillsNamedDirectory(t *testing.T) {
	c := serveOn(t)
	work := t.TempDir()
	tree := filepath.Join(work, "tree")
	writeFile(t, filepath.Join(tree, "a.txt"), []byte("a"), 0o644)
	writeFile(t, filepath.Join(tree, "sub", "b.txt"), []byte("b"), 0o644)
	parent := filepath.Join(work, "guest")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	// The target exists and has content: the tree merges into it, not under it.
	writeFile(t, filepath.Join(parent, "target", "old.txt"), []byte("old"), 0o644)
	if err := c.PutAs(context.Background(), tree, parent, "target"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"target/a.txt": "a", "target/sub/b.txt": "b", "target/old.txt": "old"} {
		if got, err := os.ReadFile(filepath.Join(parent, p)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", p, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(parent, "target", "tree")); err == nil {
		t.Error("tree landed under its own name")
	}
}
