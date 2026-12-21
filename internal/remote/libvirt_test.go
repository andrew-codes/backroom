package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// fakeVirsh models a libvirt daemon in memory behind the VirshRunner seam.
type fakeVirsh struct {
	pools, nets map[string]bool
	domains     map[string]*fakeDom
	vols        map[string]string // volume name -> backing volume, "" when none
	uploads     int
	calls       [][]string
	failOn      map[string]error // subcommand -> error
	shot        []byte
	qmp         []string
	qmpErr      string
	stubborn    bool             // shutdown never completes
	onLockWait  func()           // runs once when a lock create is refused
	failVol     map[string]error // volume name -> error when vol-create-as makes it
	hostArch    string           // libvirt arch of the host, default x86_64
	domcaps     string           // domcapabilities output, default UEFI and swtpm present
	noTPMFlag   bool             // undefine rejects --tpm, as virsh before 8.9 does
	uefiVars    map[string]bool  // UEFI variable files that exist on the host
}

type fakeDom struct {
	xml   string
	state string
	snaps []string
}

func newFakeVirsh() *fakeVirsh {
	return &fakeVirsh{
		pools: map[string]bool{"default": true}, nets: map[string]bool{"default": true},
		domains: map[string]*fakeDom{}, vols: map[string]string{}, failOn: map[string]error{},
		uefiVars: map[string]bool{},
	}
}

// What libvirt 12.8 did with the UEFI variable store, the <nvram> element, of
// the domains backroom defines for Windows (agent-docs decision 0068). At
// define time it picks the firmware for <os firmware='efi'> and writes the
// loader and the store into the definition; a store without a path gets one
// named after the domain. The first start copies the template to that path.
// undefine refuses the domain while that file exists, unless told to delete it
// (--nvram) or keep it (--keep-nvram). The firmware paths are those of
// Ubuntu's ovmf package.
const (
	fakeUEFIVarsDir  = "/var/lib/libvirt/qemu/nvram"
	fakeUEFIFirmware = "<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE_4M.fd</loader>\n" +
		"    <nvram template='/usr/share/OVMF/OVMF_VARS_4M.fd' templateFormat='raw' format='raw'/>\n"
)

var (
	fakeUEFIVarsRe  = regexp.MustCompile(`<nvram\b[^>]*>([^<]*)</nvram>`)
	fakeNoUEFIVarRe = regexp.MustCompile(`<nvram\b([^>]*?)\s*/>`)
)

// fakeDefineUEFI fills in the firmware of the definition of dom as libvirt does.
func fakeDefineUEFI(dom, def string) string {
	if !strings.Contains(def, "<os firmware='efi'>") {
		return def
	}
	if !strings.Contains(def, "<loader") {
		def = strings.Replace(def, "<boot dev='hd'/></os>", fakeUEFIFirmware+"    <boot dev='hd'/></os>", 1)
	}
	return fakeNoUEFIVarRe.ReplaceAllString(def, "<nvram$1>"+fakeUEFIVarsDir+"/"+dom+"_VARS.fd</nvram>")
}

// uefiVars is the UEFI variable file a domain's definition names, "" for none.
func (d *fakeDom) uefiVars() string {
	if m := fakeUEFIVarsRe.FindStringSubmatch(d.xml); m != nil {
		return m[1]
	}
	return ""
}

// fakeDomCaps is a domcapabilities report of a host with UEFI firmware and swtpm.
const fakeDomCaps = `<domainCapabilities><os supported='yes'><loader supported='yes'/></os>` +
	`<devices><tpm supported='yes'><enum name='model'><value>tpm-crb</value></enum>` +
	`<enum name='backendModel'><value>emulator</value></enum></tpm></devices></domainCapabilities>`

// What a real libvirt 12.8 and swtpm 0.10 host does at the first start of a
// domain with a TPM: libvirt passes swtpm_setup the id "<domain>:<uuid>", which
// becomes a certificate's common name, and OpenSSL refuses one over 64
// characters.
const (
	fakeUUID     = "66b54952-4d54-4ae7-b4af-9f49f66885d7"
	swtpmNameMax = 64
)

var (
	fakeNameRe = regexp.MustCompile(`<name>([^<]*)</name>`)
	fakeDescRe = regexp.MustCompile(`(?s)<description>(.*?)</description>`)
)

func (f *fakeVirsh) Run(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
	f.calls = append(f.calls, args)
	if len(args) < 3 || args[0] != "-c" {
		return nil, errors.New("fake: missing -c")
	}
	sub, a := args[2], args[3:]
	if err := f.failOn[sub]; err != nil {
		return nil, err
	}
	noDom := func(n string) error {
		return fmt.Errorf("error: failed to get domain '%s'\nerror: Domain not found: no domain with matching name '%s'", n, n)
	}
	dom := func() (*fakeDom, error) {
		if len(a) == 0 {
			return nil, errors.New("fake: no domain")
		}
		d, ok := f.domains[a[0]]
		if !ok {
			return nil, noDom(a[0])
		}
		return d, nil
	}
	switch sub {
	case "version":
		return []byte("Compiled against library: libvirt 10\n"), nil
	case "capabilities":
		arch := f.hostArch
		if arch == "" {
			arch = "x86_64"
		}
		return []byte("<capabilities><host><cpu><arch>" + arch + "</arch></cpu></host></capabilities>"), nil
	case "domcapabilities":
		if f.domcaps != "" {
			return []byte(f.domcaps), nil
		}
		return []byte(fakeDomCaps), nil
	case "pool-info":
		if !f.pools[a[0]] {
			return nil, fmt.Errorf("error: failed to get pool '%s'", a[0])
		}
		return []byte("Name: " + a[0]), nil
	case "net-info":
		if !f.nets[a[0]] {
			return nil, fmt.Errorf("error: failed to get network '%s'", a[0])
		}
		return []byte("Name: " + a[0]), nil
	case "list":
		var names []string
		for n := range f.domains {
			names = append(names, n)
		}
		sort.Strings(names)
		return []byte(strings.Join(names, "\n") + "\n\n"), nil
	case "desc":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		m := fakeDescRe.FindStringSubmatch(d.xml)
		if m == nil {
			return []byte("\n"), nil
		}
		return []byte(html.UnescapeString(m[1]) + "\n"), nil
	case "domstate":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		return []byte(d.state + "\n"), nil
	case "domifaddr":
		return []byte(" Name  MAC  Protocol  Address\n----\n vnet0 52:54:00:00:00:01 ipv4 192.168.122.7/24\n"), nil
	case "start":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		if strings.Contains(d.xml, "<tpm ") && len(a[0]+":"+fakeUUID) > swtpmNameMax {
			return nil, fmt.Errorf("error: Failed to start domain '%s'\nerror: internal error: Could not run '/usr/bin/swtpm_setup'. exitstatus: 1; Check error log '/var/log/swtpm/libvirt/qemu/%s-swtpm.log' for details.", a[0], a[0])
		}
		d.state = "running"
		if file := d.uefiVars(); file != "" {
			f.uefiVars[file] = true
		}
		return nil, nil
	case "destroy":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		if d.state != "running" {
			return nil, errors.New("error: Failed to destroy domain\nerror: Requested operation is not valid: domain is not running")
		}
		d.state = "shut off"
		return nil, nil
	case "shutdown":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		if d.state != "running" {
			return nil, errors.New("error: domain is not running")
		}
		if !f.stubborn {
			d.state = "shut off"
		}
		return nil, nil
	case "undefine":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		if f.noTPMFlag && slices.Contains(a, "--tpm") {
			return nil, errors.New("error: command 'undefine' doesn't support option --tpm")
		}
		if file := d.uefiVars(); f.uefiVars[file] {
			switch {
			case slices.Contains(a, "--nvram"):
				delete(f.uefiVars, file)
			case !slices.Contains(a, "--keep-nvram"):
				return nil, fmt.Errorf("error: Failed to undefine domain '%s'\nerror: Requested operation is not valid: Cannot undefine domain with NVRAM/varstore", a[0])
			}
		}
		delete(f.domains, a[0])
		return nil, nil
	case "define":
		data, err := os.ReadFile(a[0])
		if err != nil {
			return nil, err
		}
		m := fakeNameRe.FindStringSubmatch(string(data))
		if m == nil {
			return nil, errors.New("fake: no name in xml")
		}
		f.domains[m[1]] = &fakeDom{xml: fakeDefineUEFI(m[1], string(data)), state: "shut off"}
		return nil, nil
	case "dumpxml":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		return []byte(d.xml), nil
	case "vol-info":
		if _, ok := f.vols[a[len(a)-1]]; !ok {
			return nil, errors.New("error: failed to get vol '" + a[len(a)-1] + "'\nerror: Storage volume not found")
		}
		return nil, nil
	case "vol-create-as":
		name := a[1]
		if err := f.failVol[name]; err != nil {
			return nil, err
		}
		if _, ok := f.vols[name]; ok {
			if f.onLockWait != nil && strings.HasSuffix(name, ".lock") {
				f.onLockWait()
				f.onLockWait = nil
			}
			return nil, errors.New("error: Failed to create vol " + name + "\nerror: storage volume '" + name + "' exists already")
		}
		backing := ""
		for i, x := range a {
			if x == "--backing-vol" {
				backing = a[i+1]
			}
		}
		if backing != "" {
			if _, ok := f.vols[backing]; !ok {
				return nil, errors.New("error: Storage volume not found: " + backing)
			}
		}
		f.vols[name] = backing
		return nil, nil
	case "vol-upload":
		f.uploads++
		return nil, nil
	case "vol-delete":
		v := a[len(a)-1]
		if _, ok := f.vols[v]; !ok {
			return nil, errors.New("error: Storage volume not found: " + v)
		}
		delete(f.vols, v)
		return nil, nil
	case "vol-path":
		v := a[len(a)-1]
		if _, ok := f.vols[v]; !ok {
			return nil, errors.New("error: Storage volume not found: " + v)
		}
		return []byte("/pool/" + v + "\n"), nil
	case "vol-clone":
		src, dst := a[len(a)-2], a[len(a)-1]
		if _, ok := f.vols[src]; !ok {
			return nil, errors.New("error: Storage volume not found: " + src)
		}
		f.vols[dst] = ""
		return nil, nil
	case "snapshot-list":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		return []byte(strings.Join(d.snaps, "\n") + "\n\n"), nil
	case "snapshot-create-as":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		d.snaps = append(d.snaps, a[2])
		return nil, nil
	case "snapshot-dumpxml":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		for i, s := range d.snaps {
			if s == a[1] {
				return []byte(fmt.Sprintf("<domainsnapshot>\n  <name>%s</name>\n  <creationTime>%d</creationTime>\n</domainsnapshot>\n", s, 1_700_000_000+i)), nil
			}
		}
		return nil, errors.New("error: Domain snapshot not found")
	case "snapshot-revert":
		return nil, nil
	case "snapshot-delete":
		d, err := dom()
		if err != nil {
			return nil, err
		}
		for i, s := range d.snaps {
			if s == a[1] {
				d.snaps = append(d.snaps[:i], d.snaps[i+1:]...)
			}
		}
		return nil, nil
	case "screenshot":
		if _, err := dom(); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(a[1], f.shot, 0o600)
	case "qemu-monitor-command":
		f.qmp = append(f.qmp, a[1])
		if f.qmpErr != "" {
			return []byte(`{"error":{"class":"GenericError","desc":"` + f.qmpErr + `"}}`), nil
		}
		return []byte(`{"return":{},"id":"libvirt-1"}`), nil
	}
	return nil, fmt.Errorf("fake: unhandled virsh %s", sub)
}

func (f *fakeVirsh) did(sub string) int {
	n := 0
	for _, c := range f.calls {
		if len(c) > 2 && c[2] == sub {
			n++
		}
	}
	return n
}

func libvirtProfile() Profile {
	return Profile{Kind: KindLibvirt, Values: map[string]string{SetURI: "qemu+ssh://root@kvm.lab/system"}}
}

func newTestLibvirt(t *testing.T) (*Libvirt, *fakeVirsh) {
	t.Helper()
	f := newFakeVirsh()
	l := NewLibvirt(libvirtProfile(), f)
	l.pollEvery = time.Millisecond
	l.typePause = 0
	return l, f
}

func libvirtSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(disk, bytes.Repeat([]byte{1}, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	return CreateSpec{
		Name: name, CPUs: 2, MemoryMiB: 1024, DiskBytes: 8 << 30,
		Disk: disk, DiskFormat: "qcow2", DiskSHA256: strings.Repeat("ab", 32), Network: true,
		Labels: NewLabels("Alice B", time.Unix(1700000000, 0), time.Hour),
	}
}

func TestLibvirtCheck(t *testing.T) {
	l, f := newTestLibvirt(t)
	if err := l.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l.Kind() != KindLibvirt {
		t.Fatal(l.Kind())
	}
	f.pools = map[string]bool{}
	if err := l.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "BACKROOM_LIBVIRT_POOL") {
		t.Fatalf("pool: %v", err)
	}
	f.pools["default"] = true
	f.nets = map[string]bool{}
	if err := l.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "BACKROOM_LIBVIRT_NETWORK") {
		t.Fatalf("network: %v", err)
	}
	f.failOn["version"] = errors.New("virsh version: connection refused")
	err := l.Check(t.Context())
	if err == nil || !strings.Contains(err.Error(), "known_hosts") {
		t.Fatalf("ssh hint: %v", err)
	}
	l.uri = "qemu+tls://kvm.lab/system"
	if err := l.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "pkipath") {
		t.Fatalf("tls hint: %v", err)
	}
	l.uri = "qemu:///system"
	if err := l.Check(t.Context()); err == nil || strings.Contains(err.Error(), "pkipath") || strings.Contains(err.Error(), "known_hosts") {
		t.Fatalf("plain: %v", err)
	}
}

func TestLibvirtRejectsPasswordInURI(t *testing.T) {
	f := newFakeVirsh()
	p := libvirtProfile()
	p.Values[SetURI] = "qemu+ssh://root:hunter2@kvm.lab/system"
	l := NewLibvirt(p, f)
	err := l.Check(t.Context())
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "ssh keys") {
		t.Fatalf("got %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("virsh ran with a password URI: %v", f.calls)
	}
	if _, err := l.DialAgent(t.Context(), "x"); err == nil {
		t.Fatal("dial accepted a password URI")
	}
}

func TestLibvirtLifecycle(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	spec := libvirtSpec(t, "web")
	if err := l.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := l.Create(ctx, spec); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v", err)
	}
	// A second guest from the same image reuses the cached volume.
	if err := l.Create(ctx, libvirtSpec(t, "api")); err != nil {
		t.Fatal(err)
	}
	if f.uploads != 1 {
		t.Fatalf("uploads = %d, want 1", f.uploads)
	}
	if f.vols["backroom-web.qcow2"] != "backroom-abababababababab.qcow2" {
		t.Fatalf("backing = %q", f.vols["backroom-web.qcow2"])
	}

	g, err := l.Get(ctx, "web")
	if err != nil {
		t.Fatal(err)
	}
	if g.State != StateStopped || g.Addr != "" || g.Labels.Owner != "alice-b" || g.Labels.Expires != spec.Labels.Expires {
		t.Fatalf("guest = %+v", g)
	}
	if err := l.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	g, _ = l.Get(ctx, "web")
	if g.State != StateRunning || g.Addr != "192.168.122.7" {
		t.Fatalf("running guest = %+v", g)
	}
	gs, err := l.List(ctx)
	if err != nil || len(gs) != 2 || gs[0].Name != "api" || gs[1].Name != "web" {
		t.Fatalf("list = %+v, %v", gs, err)
	}
	if err := l.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := l.Stop(ctx, "web"); err != nil {
		t.Fatalf("stopping a stopped guest: %v", err)
	}
	if err := l.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.vols["backroom-web.qcow2"]; ok {
		t.Fatal("guest volume leaked")
	}
	if _, err := l.Get(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	for _, op := range []func() error{
		func() error { return l.Start(ctx, "web") },
		func() error { return l.Delete(ctx, "web") },
		func() error { return l.Snapshot(ctx, "web", "s") },
		func() error { _, err := l.Screenshot(ctx, "web"); return err },
		func() error { return l.Input(ctx, "web", InputEvent{Kind: "key", Keys: "a"}) },
	} {
		if err := op(); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing guest: %v", err)
		}
	}
}

func TestLibvirtIgnoresUnlabelledDomains(t *testing.T) {
	l, f := newTestLibvirt(t)
	f.domains["backroom-stray"] = &fakeDom{xml: "<domain><name>backroom-stray</name></domain>", state: "running"}
	f.domains["other"] = &fakeDom{xml: "<domain><name>other</name><description>backroom-tags: backroom</description></domain>", state: "running"}
	if _, err := l.Get(t.Context(), "stray"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlabelled: %v", err)
	}
	if err := l.Delete(t.Context(), "stray"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete unlabelled: %v", err)
	}
	gs, err := l.List(t.Context())
	if err != nil || len(gs) != 0 {
		t.Fatalf("list = %+v, %v", gs, err)
	}
	if f.did("undefine") != 0 || f.did("destroy") != 0 {
		t.Fatal("touched a guest that is not ours")
	}
}

func TestLibvirtCreateFailures(t *testing.T) {
	ctx := t.Context()
	t.Run("bad names", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := libvirtSpec(t, "-rf")
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("accepted a leading dash")
		}
		for _, bad := range []string{"", "a b", "../x"} {
			if _, err := l.Get(ctx, bad); err == nil || errors.Is(err, ErrNotFound) {
				t.Fatalf("Get(%q) = %v", bad, err)
			}
		}
	})
	t.Run("format and digest", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := libvirtSpec(t, "a")
		spec.DiskFormat = "vhdx"
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("accepted vhdx")
		}
		spec = libvirtSpec(t, "a")
		spec.DiskSHA256 = "../../etc"
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("accepted a hostile digest")
		}
	})
	t.Run("upload failure removes the volume", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		f.failOn["vol-upload"] = errors.New("upload broke")
		if err := l.Create(ctx, libvirtSpec(t, "a")); err == nil {
			t.Fatal("no error")
		}
		if len(f.vols) != 0 {
			t.Fatalf("leaked volumes: %v", f.vols)
		}
	})
	t.Run("create waits for a concurrent upload", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		old := libvirtLockPoll
		libvirtLockPoll = time.Millisecond
		t.Cleanup(func() { libvirtLockPoll = old })
		const img = "backroom-abababababababab.qcow2"
		f.vols[img] = ""
		f.vols[img+".lock"] = ""
		f.onLockWait = func() {
			delete(f.vols, img+".lock")
		}
		if err := l.Create(ctx, libvirtSpec(t, "a")); err != nil {
			t.Fatal(err)
		}
		if f.uploads != 0 {
			t.Fatalf("re-uploaded an image another run published: %d", f.uploads)
		}
		if _, ok := f.vols[img+".lock"]; ok {
			t.Fatal("lock leaked")
		}
	})
	t.Run("missing disk file", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := libvirtSpec(t, "a")
		spec.Disk = filepath.Join(t.TempDir(), "nope")
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("define failure removes the disk", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		f.failOn["define"] = errors.New("bad xml")
		if err := l.Create(ctx, libvirtSpec(t, "a")); err == nil {
			t.Fatal("no error")
		}
		if _, ok := f.vols["backroom-a.qcow2"]; ok {
			t.Fatal("guest volume leaked")
		}
	})
	t.Run("step errors", func(t *testing.T) {
		for _, sub := range []string{"list", "vol-info", "vol-create-as", "vol-path"} {
			l, f := newTestLibvirt(t)
			f.failOn[sub] = errors.New("boom")
			if err := l.Create(ctx, libvirtSpec(t, "a")); err == nil {
				t.Fatalf("%s: no error", sub)
			}
		}
	})
	t.Run("zero disk size uses the image size", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		spec := libvirtSpec(t, "a")
		spec.DiskBytes = 0
		if err := l.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, c := range f.calls {
			if c[2] == "vol-create-as" && c[4] == "backroom-a.qcow2" {
				found = c[5] == "4096B"
			}
		}
		if !found {
			t.Fatal("size not taken from the image")
		}
	})
}

func TestLibvirtShutdown(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	if err := l.Create(ctx, libvirtSpec(t, "a")); err != nil {
		t.Fatal(err)
	}
	if err := l.Shutdown(ctx, "a", time.Second); err != nil {
		t.Fatalf("stopped guest: %v", err)
	}
	_ = l.Start(ctx, "a")
	if err := l.Shutdown(ctx, "a", time.Second); err != nil {
		t.Fatal(err)
	}
	if f.domains["backroom-a"].state != "shut off" || f.did("destroy") != 0 {
		t.Fatal("graceful shutdown was not graceful")
	}
	_ = l.Start(ctx, "a")
	f.stubborn = true
	if err := l.Shutdown(ctx, "a", 5*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if f.domains["backroom-a"].state != "shut off" || f.did("destroy") != 1 {
		t.Fatal("did not force off after the grace period")
	}
	_ = l.Start(ctx, "a")
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.Shutdown(cctx, "a", time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	f.failOn["shutdown"] = errors.New("boom")
	if err := l.Shutdown(ctx, "a", time.Second); err == nil {
		t.Fatal("no error")
	}
	delete(f.failOn, "shutdown")
	f.failOn["domstate"] = errors.New("boom")
	if err := l.Shutdown(ctx, "a", time.Second); err == nil {
		t.Fatal("no error from domstate")
	}
}

func TestLibvirtSnapshots(t *testing.T) {
	l, _ := newTestLibvirt(t)
	ctx := t.Context()
	if err := l.Create(ctx, libvirtSpec(t, "a")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"one", "two"} {
		if err := l.Snapshot(ctx, "a", s); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Snapshot(ctx, "a", "one"); !errors.Is(err, ErrSnapshotExists) {
		t.Fatalf("dup: %v", err)
	}
	snaps, err := l.Snapshots(ctx, "a")
	if err != nil || len(snaps) != 2 || snaps[0].Name != "one" || !snaps[0].Created.Before(snaps[1].Created) {
		t.Fatalf("snaps = %+v, %v", snaps, err)
	}
	if err := l.Restore(ctx, "a", "two"); err != nil {
		t.Fatal(err)
	}
	if err := l.Restore(ctx, "a", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("restore missing: %v", err)
	}
	if err := l.DeleteSnapshot(ctx, "a", "nope"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	if err := l.DeleteSnapshot(ctx, "a", "one"); err != nil {
		t.Fatal(err)
	}
	snaps, _ = l.Snapshots(ctx, "a")
	if len(snaps) != 1 || snaps[0].Name != "two" {
		t.Fatalf("after delete: %+v", snaps)
	}
	if err := l.Snapshot(ctx, "a", "--bad"); err == nil {
		t.Fatal("accepted an option as a snapshot name")
	}
}

func TestLibvirtClone(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	if err := l.Create(ctx, libvirtSpec(t, "src")); err != nil {
		t.Fatal(err)
	}
	// What real dumpxml adds: a uuid and a MAC address.
	d := f.domains["backroom-src"]
	d.xml = strings.Replace(d.xml, "<name>backroom-src</name>", "<name>backroom-src</name>\n  <uuid>1234</uuid>", 1)
	d.xml = strings.Replace(d.xml, "<model type='virtio'/>", "<mac address='52:54:00:aa:bb:cc'/><model type='virtio'/>", 1)
	labels := NewLabels("bob", time.Unix(1800000000, 0), 2*time.Hour)
	if err := l.Clone(ctx, "src", "copy", labels); err != nil {
		t.Fatal(err)
	}
	if err := l.Clone(ctx, "src", "copy", labels); !errors.Is(err, ErrExists) {
		t.Fatalf("dup: %v", err)
	}
	c := f.domains["backroom-copy"]
	for _, bad := range []string{"uuid", "52:54:00", "backroom-src", "/pool/backroom-src.qcow2", "alice-b"} {
		if strings.Contains(c.xml, bad) {
			t.Fatalf("clone still has %q:\n%s", bad, c.xml)
		}
	}
	for _, want := range []string{"<name>backroom-copy</name>", "/pool/backroom-copy.qcow2", "bk-owner-bob"} {
		if !strings.Contains(c.xml, want) {
			t.Fatalf("clone lacks %q:\n%s", want, c.xml)
		}
	}
	g, err := l.Get(ctx, "copy")
	if err != nil || g.Labels.Owner != "bob" {
		t.Fatalf("clone guest = %+v, %v", g, err)
	}
	if err := l.Clone(ctx, "nope", "x", labels); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing source: %v", err)
	}
	if err := l.Clone(ctx, "src", "-x", labels); err == nil {
		t.Fatal("accepted a bad clone name")
	}
	for _, sub := range []string{"dumpxml", "vol-clone", "define"} {
		f.failOn[sub] = errors.New("boom")
		if err := l.Clone(ctx, "src", "other", labels); err == nil {
			t.Fatalf("%s: no error", sub)
		}
		delete(f.failOn, sub)
	}
	if _, ok := f.vols["backroom-other.qcow2"]; ok {
		t.Fatal("failed clone leaked its volume")
	}
}

func TestLibvirtDomainXMLEscapes(t *testing.T) {
	spec := CreateSpec{Name: "a", CPUs: 3, MemoryMiB: 512, Network: true}
	x := libvirtDomainXML(libvirtDomainCfg{DomainType: "kvm", Name: "a", Spec: spec, DiskPath: "/p/a'><evil/>&.qcow2", Network: "net'<x>", Tags: "backroom bk-owner-x"})
	for _, bad := range []string{"<evil/>", "<x>"} {
		if strings.Contains(x, bad) {
			t.Fatalf("unescaped %q in\n%s", bad, x)
		}
	}
	for _, want := range []string{"<vcpu>3</vcpu>", ">512</memory>", "serial type='pty'", "machine='q35'", "type='tablet'", "vnc", "<interface type='network'>", "host-passthrough"} {
		if !strings.Contains(x, want) {
			t.Fatalf("missing %q in\n%s", want, x)
		}
	}
	spec.Network = false
	if strings.Contains(libvirtDomainXML(libvirtDomainCfg{DomainType: "kvm", Name: "a", Spec: spec, DiskPath: "/p", Network: "n", Tags: "t"}), "<interface") {
		t.Fatal("network none still has an interface")
	}
	var v struct{}
	if err := xmlUnmarshal(x, &v); err != nil {
		t.Fatalf("not well formed: %v", err)
	}
}

func TestLibvirtScreenshotAndInput(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	if err := l.Create(ctx, libvirtSpec(t, "a")); err != nil {
		t.Fatal(err)
	}
	ppm := append([]byte("P6\n2 1\n255\n"), 1, 2, 3, 4, 5, 6)
	f.shot = ppm
	out, err := l.Screenshot(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds().Dx() != 2 {
		t.Fatalf("png: %v", err)
	}
	f.shot = out
	again, err := l.Screenshot(ctx, "a")
	if err != nil || !bytes.Equal(again, out) {
		t.Fatalf("png passthrough: %v", err)
	}
	f.shot = []byte("garbage")
	if _, err := l.Screenshot(ctx, "a"); err == nil {
		t.Fatal("accepted garbage")
	}

	f.shot = []byte("P6\n100 50\n255\n")
	for _, ev := range []InputEvent{
		{Kind: "key", Keys: "ctrl+c"},
		{Kind: "type", Keys: "hi"},
		{Kind: "move", X: 10, Y: 10},
		{Kind: "click", X: 20, Y: 20},
		{Kind: "click", X: 20, Y: 20, Button: "right"},
	} {
		f.qmp = nil
		if err := l.Input(ctx, "a", ev); err != nil {
			t.Fatalf("%+v: %v", ev, err)
		}
		if len(f.qmp) == 0 {
			t.Fatalf("%+v sent nothing", ev)
		}
		for _, q := range f.qmp {
			var m map[string]any
			if err := json.Unmarshal([]byte(q), &m); err != nil || m["execute"] == nil {
				t.Fatalf("bad QMP %q: %v", q, err)
			}
		}
	}
	if err := l.Input(ctx, "a", InputEvent{Kind: "wiggle"}); err == nil {
		t.Fatal("accepted an unknown kind")
	}
	if err := l.Input(ctx, "a", InputEvent{Kind: "click", X: 500, Y: 1}); err == nil {
		t.Fatal("accepted a point off the display")
	}
	f.qmpErr = "no such device"
	if err := l.Input(ctx, "a", InputEvent{Kind: "key", Keys: "a"}); err == nil || !strings.Contains(err.Error(), "no such device") {
		t.Fatalf("qmp error: %v", err)
	}
	f.qmpErr = ""
	f.failOn["qemu-monitor-command"] = errors.New("boom")
	if err := l.Input(ctx, "a", InputEvent{Kind: "key", Keys: "a"}); err == nil {
		t.Fatal("no error")
	}
	delete(f.failOn, "qemu-monitor-command")
	f.failOn["screenshot"] = errors.New("boom")
	if err := l.Input(ctx, "a", InputEvent{Kind: "move", X: 1, Y: 1}); err == nil {
		t.Fatal("no error without a screenshot")
	}
	f.failOn = map[string]error{}
	f.shot = []byte("P6")
	if err := l.Input(ctx, "a", InputEvent{Kind: "move", X: 1, Y: 1}); err == nil {
		t.Fatal("no error for a bad header")
	}
}

func TestLibvirtDisplaySizePNG(t *testing.T) {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 7, 5)))
	w, h, err := libvirtDisplaySize(b.Bytes())
	if err != nil || w != 7 || h != 5 {
		t.Fatalf("%d %d %v", w, h, err)
	}
	if _, _, err := libvirtDisplaySize([]byte("\x89PNGjunk")); err == nil {
		t.Fatal("accepted a broken png")
	}
}

func TestLibvirtListErrors(t *testing.T) {
	l, f := newTestLibvirt(t)
	f.failOn["list"] = errors.New("boom")
	if _, err := l.List(t.Context()); err == nil {
		t.Fatal("no error")
	}
	delete(f.failOn, "list")
	f.domains["backroom-x"] = &fakeDom{xml: "<name>backroom-x</name>", state: "running"}
	f.failOn["desc"] = errors.New("boom")
	if _, err := l.List(t.Context()); err == nil {
		t.Fatal("no error from desc")
	}
}

func TestLibvirtOpErrors(t *testing.T) {
	ctx := t.Context()
	for _, sub := range []string{"start", "destroy", "undefine", "vol-delete", "snapshot-list", "snapshot-revert", "snapshot-delete", "snapshot-create-as"} {
		l, f := newTestLibvirt(t)
		if err := l.Create(ctx, libvirtSpec(t, "a")); err != nil {
			t.Fatal(err)
		}
		f.failOn[sub] = errors.New("boom")
		var err error
		switch sub {
		case "start":
			err = l.Start(ctx, "a")
		case "destroy":
			_ = l.Start(ctx, "a")
			err = l.Stop(ctx, "a")
		case "undefine", "vol-delete":
			err = l.Delete(ctx, "a")
		case "snapshot-list":
			_, err = l.Snapshots(ctx, "a")
		case "snapshot-revert":
			f.domains["backroom-a"].snaps = []string{"s"}
			delete(f.failOn, "snapshot-list")
			err = l.Restore(ctx, "a", "s")
		case "snapshot-delete":
			err = l.DeleteSnapshot(ctx, "a", "s")
		case "snapshot-create-as":
			err = l.Snapshot(ctx, "a", "t")
		}
		if err == nil {
			t.Fatalf("%s: no error", sub)
		}
	}
	l, f := newTestLibvirt(t)
	if err := l.Create(ctx, libvirtSpec(t, "a")); err != nil {
		t.Fatal(err)
	}
	f.failOn["snapshot-list"] = errors.New("boom")
	for _, err := range []error{l.Snapshot(ctx, "a", "q"), l.Restore(ctx, "a", "q"), l.DeleteSnapshot(ctx, "a", "q")} {
		if err == nil {
			t.Fatal("no error when snapshots cannot be listed")
		}
	}
	// A volume that is already gone does not fail delete.
	delete(f.failOn, "snapshot-list")
	delete(f.vols, "backroom-a.qcow2")
	if err := l.Delete(ctx, "a"); err != nil {
		t.Fatalf("delete without a volume: %v", err)
	}
}

func TestLibvirtHelpers(t *testing.T) {
	if virshSubcommand([]string{"-c", "u", "list"}) != "list" || virshSubcommand([]string{"x"}) != "x" || virshSubcommand(nil) != "" {
		t.Fatal("virshSubcommand")
	}
	if libvirtAddr([]byte("nothing")) != "" {
		t.Fatal("addr")
	}
	if !libvirtCreated([]byte("<creationTime>nonsense</creationTime>")).IsZero() || !libvirtCreated([]byte("<creationTime>0</creationTime>")).IsZero() {
		t.Fatal("created")
	}
	if got := libvirtCreated([]byte("<creationTime>1795956486</creationTime>")); got.Unix() != 1795956486 {
		t.Fatalf("created = %v", got)
	}
	l := NewLibvirt(Profile{Values: map[string]string{SetURI: "qemu:///session", SetPool: "p", SetNetwork: "n"}}, nil)
	if l.pool != "p" || l.network != "n" {
		t.Fatal("profile settings")
	}
	if c := l.consoleCmd([]string{"x"}); c.Path == "" {
		t.Fatal("console cmd")
	}
}

func xmlUnmarshal(s string, v any) error { return xml.Unmarshal([]byte(s), v) }

func TestLibvirtDomainTypes(t *testing.T) {
	spec := CreateSpec{Name: "a", CPUs: 1, MemoryMiB: 256, Network: true}
	if x := libvirtDomainXML(libvirtDomainCfg{DomainType: "qemu", Name: "a", Spec: spec, DiskPath: "/p", Network: "n", Tags: "t"}); !strings.Contains(x, "<domain type='qemu'>") || strings.Contains(x, "host-passthrough") {
		t.Errorf("software emulation must not ask for host cpu passthrough:\n%s", x)
	}
	if x := libvirtDomainXML(libvirtDomainCfg{DomainType: "hvf", Name: "a", Spec: spec, DiskPath: "/p", Network: "n", Tags: "t"}); !strings.Contains(x, "<domain type='hvf'>") || !strings.Contains(x, "host-passthrough") {
		t.Errorf("hvf:\n%s", x)
	}
	p, err := LoadProfile(envSource(map[string]string{"BACKROOM_LIBVIRT_URI": "qemu:///session", "BACKROOM_LIBVIRT_DOMAIN_TYPE": "qemu"}, nil), KindLibvirt)
	if err != nil || NewLibvirt(p, nil).domainType != "qemu" {
		t.Errorf("domain type from the profile: %v", err)
	}
	if _, err := LoadProfile(envSource(map[string]string{"BACKROOM_LIBVIRT_URI": "qemu:///session", "BACKROOM_LIBVIRT_DOMAIN_TYPE": "xen"}, nil), KindLibvirt); err == nil {
		t.Error("an unknown domain type should fail")
	}
}

func kernelSpec(t *testing.T, name string) CreateSpec {
	t.Helper()
	dir := t.TempDir()
	for f, body := range map[string]string{"vmlinuz": "kernel bytes", "initrd.img": "initrd bytes"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return CreateSpec{
		Name: name, CPUs: 2, MemoryMiB: 512, DiskBytes: 1 << 30, Network: true,
		Kernel: filepath.Join(dir, "vmlinuz"), Initrd: filepath.Join(dir, "initrd.img"), Cmdline: "console=tty0 rdinit=/init",
		KernelSHA256: strings.Repeat("ab", 32), InitrdSHA256: strings.Repeat("cd", 32),
		Labels: NewLabels("Alice B", time.Unix(1700000000, 0), time.Hour),
	}
}

func TestLibvirtKernelBoot(t *testing.T) {
	ctx := t.Context()
	l, f := newTestLibvirt(t)
	if err := l.KernelBoot(); err != nil {
		t.Fatal(err)
	}
	var kb KernelBooter = l
	_ = kb
	if err := l.Create(ctx, kernelSpec(t, "k1")); err != nil {
		t.Fatal(err)
	}
	if f.uploads != 2 {
		t.Fatalf("uploads = %d, want the kernel and the initramfs", f.uploads)
	}
	for _, v := range []string{"backroom-abababababababab.kernel", "backroom-cdcdcdcdcdcdcdcd.initrd"} {
		if _, ok := f.vols[v]; !ok {
			t.Errorf("volume %s missing from %v", v, f.vols)
		}
	}
	if back, ok := f.vols["backroom-k1.qcow2"]; !ok || back != "" {
		t.Errorf("guest disk = %q, %v; want a blank qcow2 with no backing volume", back, ok)
	}
	x := f.domains["backroom-k1"].xml
	for _, want := range []string{
		"<kernel>/pool/backroom-abababababababab.kernel</kernel>",
		"<initrd>/pool/backroom-cdcdcdcdcdcdcdcd.initrd</initrd>",
		"<cmdline>console=tty0 rdinit=/init</cmdline>",
		"/pool/backroom-k1.qcow2",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("domain XML lacks %q:\n%s", want, x)
		}
	}
	if strings.Contains(x, "<boot dev") {
		t.Errorf("a kernel boot must not name a boot device:\n%s", x)
	}
	// A second guest from the same image reuses both uploads.
	if err := l.Create(ctx, kernelSpec(t, "k2")); err != nil {
		t.Fatal(err)
	}
	if f.uploads != 2 {
		t.Errorf("uploads = %d after a second guest, want 2", f.uploads)
	}
	// Snapshot, restore and branch work on the blank disk like any other.
	if err := l.Snapshot(ctx, "k1", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := l.Clone(ctx, "k1", "k3", NewLabels("Alice B", time.Unix(1700000000, 0), time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.domains["backroom-k3"].xml, "<kernel>/pool/backroom-abababababababab.kernel</kernel>") {
		t.Error("a clone must keep the kernel boot")
	}
	// Deleting a guest leaves the shared kernel volumes for the next one.
	if err := l.Delete(ctx, "k1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.vols["backroom-abababababababab.kernel"]; !ok {
		t.Error("delete removed the shared kernel volume")
	}
}

func TestLibvirtKernelBootWithoutInitrd(t *testing.T) {
	l, f := newTestLibvirt(t)
	spec := kernelSpec(t, "k")
	spec.Initrd, spec.InitrdSHA256, spec.Cmdline = "", "", ""
	if err := l.Create(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	x := f.domains["backroom-k"].xml
	if strings.Contains(x, "<initrd>") || strings.Contains(x, "<cmdline>") || f.uploads != 1 {
		t.Errorf("uploads %d, XML:\n%s", f.uploads, x)
	}
}

func TestLibvirtKernelBootFailures(t *testing.T) {
	ctx := t.Context()
	t.Run("upload failure leaks nothing", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		f.failOn["vol-upload"] = errors.New("upload broke")
		if err := l.Create(ctx, kernelSpec(t, "k")); err == nil {
			t.Fatal("no error")
		}
		if len(f.vols) != 0 {
			t.Fatalf("leaked volumes: %v", f.vols)
		}
	})
	t.Run("vol-path failure", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		f.failOn["vol-path"] = errors.New("no path")
		if err := l.Create(ctx, kernelSpec(t, "k")); err == nil || !strings.Contains(err.Error(), "locate kernel volume") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("hostile digest", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := kernelSpec(t, "k")
		spec.InitrdSHA256 = "../../etc"
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("accepted a hostile digest")
		}
	})
	t.Run("missing kernel file", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := kernelSpec(t, "k")
		spec.Kernel = filepath.Join(t.TempDir(), "gone")
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("zero disk size", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := kernelSpec(t, "k")
		spec.DiskBytes = 0
		if err := l.Create(ctx, spec); err == nil || !strings.Contains(err.Error(), "size is zero") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestLibvirtDomainXMLKernelEscapes(t *testing.T) {
	spec := CreateSpec{Name: "a", CPUs: 1, MemoryMiB: 256}
	x := libvirtDomainXML(libvirtDomainCfg{DomainType: "kvm", Name: "a", Spec: spec, DiskPath: "/p", Network: "n", Tags: "t", Boot: libvirtBoot{kernel: "/k'><evil/>", initrd: "/i", cmdline: "a<b>&c"}})
	if strings.Contains(x, "<evil/>") || strings.Contains(x, "<b>") {
		t.Fatalf("unescaped boot setting:\n%s", x)
	}
	if err := xmlUnmarshal(x, &struct{}{}); err != nil {
		t.Fatalf("not well formed: %v", err)
	}
}

func TestLibvirtVolumeCreateFailures(t *testing.T) {
	ctx := t.Context()
	t.Run("kernel volume", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		f.failVol = map[string]error{"backroom-abababababababab.kernel": errors.New("no space")}
		if err := l.Create(ctx, kernelSpec(t, "k")); err == nil || !strings.Contains(err.Error(), "create kernel volume") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("guest disk", func(t *testing.T) {
		l, f := newTestLibvirt(t)
		f.failVol = map[string]error{"backroom-k.qcow2": errors.New("no space")}
		if err := l.Create(ctx, kernelSpec(t, "k")); err == nil || !strings.Contains(err.Error(), "create disk") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a missing disk file", func(t *testing.T) {
		l, _ := newTestLibvirt(t)
		spec := libvirtSpec(t, "a")
		spec.Disk = filepath.Join(t.TempDir(), "absent")
		if err := l.Create(ctx, spec); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestLibvirtDeleteGuest(t *testing.T) {
	l, f := newTestLibvirt(t)
	ctx := t.Context()
	if err := l.Create(ctx, libvirtSpec(t, "web")); err != nil {
		t.Fatal(err)
	}
	g, err := l.Get(ctx, "web")
	if err != nil || g.ID != "backroom-web" {
		t.Fatalf("Get = %+v, %v; want the domain name as ID", g, err)
	}
	if err := l.DeleteGuest(ctx, Guest{Name: "web", ID: "backroom-other"}); err == nil {
		t.Error("an ID of another domain must be refused")
	}
	if f.did("undefine") != 0 {
		t.Fatal("a refused delete touched the domain")
	}
	if err := l.DeleteGuest(ctx, g); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Get(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("guest survived: %v", err)
	}
	if err := l.DeleteGuest(ctx, g); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v", err)
	}
}
