package remote

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/andrew-codes/backroom/internal/rfb/rfbtest"
)

const (
	testSecret = "s3cr3t-0000-token-value"
	testTokID  = "root@pam!bk"
)

type fakeSnap struct {
	name string
	at   int64
}

type fakeVM struct {
	id       int
	name     string
	node     string
	tags     string
	status   string
	template bool
	broken   bool
	// lag is a VM the node's statistics daemon has not published yet: the
	// resource list shows it with a status of unknown and no name, as PVE does
	// for about ten seconds after a VM appears. fakePVE.statd ends it.
	lag bool
	// hidden is a guest the cluster resource list does not show at all (it
	// lags more than a round); the node's own VM list does.
	hidden bool
	// unlisted is a guest no listing shows, as for a token without VM.Audit.
	unlisted bool
	snaps    []fakeSnap
	cfg      map[string]string
}

// fakePVE is a stateful in-memory stand-in for the parts of the PVE API the
// driver uses.
type fakePVE struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	vms      map[int]*fakeVM
	imported map[string]map[string]bool // .ova file -> member names
	taskFail map[string]string          // upid -> exit status, set at upload
	// local overrides: storage -> status "type"
	storType map[string]string
	uploads  int
	nextID   int
	taskN    int
	tasks    map[string]int // upid -> polls seen
	failOps  map[string]string
	diskSize string
	calls    []string
	forms    map[string]string // last form of the POST /qemu call
	pings    int
	gotProto string
	refuseWS bool
	badCtnt  map[string]string // storage -> content override

	// vnc is the display the fake serves on vncproxy's websocket; nil means
	// the guest has none and vncproxy fails.
	vnc       *rfbtest.Server
	noGenPass bool // an older host: vncproxy rejects generate-password
	vncForms  []url.Values
	// vncTicketless makes vncproxy answer without a ticket.
	vncTicketless bool
	machines      []map[string]string

	// The serial relay. qmDelay is how long `qm terminal` takes to print its
	// banner after termproxy said OK, cookedFor how long after that the pty
	// stays a cooked, echoing terminal before socat makes it raw.
	qmDelay, cookedFor time.Duration
	bannerParts        []string // the banner, in the messages it arrives in; nil is the real one in one
	silent             bool     // `qm terminal` never prints anything
	garbageLogin       bool     // answer the login with something other than OK
	termLog            []string
	cloneKeepsName     bool
	hideNew, unlistNew bool   // new guests are hidden from the resource list, or from every list
	resizeTask         bool   // resize answers with a task id, as PVE 8 does
	diskKeyOverride    string // the disk key a new guest gets instead of the one asked for
	noVncTicket        bool   // an older node: termproxy cannot authenticate an API token
	cloneUnreadable    bool   // the first config read of a claimed clone fails, once
}

func newFakePVE(t *testing.T) *fakePVE {
	t.Helper()
	f := &fakePVE{
		machines: []map[string]string{{"id": "i440fx", "type": "i440fx"}, {"id": "q35", "type": "q35"}},
		t:        t, vms: map[int]*fakeVM{}, imported: map[string]map[string]bool{}, taskFail: map[string]string{}, storType: map[string]string{}, nextID: 100,
		tasks: map[string]int{}, failOps: map[string]string{}, diskSize: "2G", badCtnt: map[string]string{},
		qmDelay: 5 * time.Millisecond, cookedFor: 40 * time.Millisecond,
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePVE) add(vm *fakeVM) *fakeVM {
	if vm.id == 0 {
		vm.id = f.nextID
		f.nextID++
	}
	if vm.node == "" {
		vm.node = "pve1"
	}
	if vm.status == "" {
		vm.status = "stopped"
	}
	if vm.cfg == nil {
		vm.cfg = map[string]string{}
	}
	f.vms[vm.id] = vm
	return vm
}

func (f *fakePVE) byName(name string) *fakeVM {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.vms {
		if v.name == name {
			return v
		}
	}
	return nil
}

func reply(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": msg})
}

func (f *fakePVE) upid(op string, id int) string {
	f.taskN++
	u := fmt.Sprintf("UPID:pve1:%08X:%08X:%08X:%s:%d:root@pam!bk:", f.taskN, f.taskN, f.taskN, op, id)
	f.tasks[u] = 0
	return u
}

var (
	vmRe   = regexp.MustCompile(`^/api2/json/nodes/pve1/qemu/(\d+)(/.*)?$`)
	taskRe = regexp.MustCompile(`^/api2/json/nodes/pve1/tasks/(.+)/status$`)
	logRe  = regexp.MustCompile(`^/api2/json/nodes/pve1/tasks/(.+)/log$`)
	storRe = regexp.MustCompile(`^/api2/json/nodes/pve1/storage/([^/]+)/(status|content|upload)$`)
)

func (f *fakePVE) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "PVEAPIToken="+testTokID+"="+testSecret {
		fail(w, http.StatusUnauthorized, "no ticket")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	p := r.URL.Path
	if strings.HasSuffix(p, "/vncwebsocket") {
		f.mu.Unlock()
		f.serveWS(w, r)
		f.mu.Lock()
		return
	}
	switch {
	case p == "/api2/json/version":
		reply(w, map[string]string{"version": "8.2"})
	case p == "/api2/json/nodes/pve1/status":
		reply(w, map[string]any{"uptime": 1})
	case p == "/api2/json/nodes/pve1/capabilities/qemu/machines":
		reply(w, f.machines)
	case p == "/api2/json/access/vncticket":
		if f.noVncTicket {
			fail(w, http.StatusNotImplemented, "Method 'POST /access/vncticket' not implemented")
			return
		}
		fail(w, http.StatusBadRequest, "Parameter verification failed.")
	case p == "/api2/json/cluster/nextid":
		reply(w, strconv.Itoa(f.nextID))
	case p == "/api2/json/cluster/resources":
		f.resources(w)
	case p == "/api2/json/nodes/pve1/qemu" && r.Method == http.MethodPost:
		f.createVM(w, r)
	case p == "/api2/json/nodes/pve1/qemu":
		var out []map[string]any
		for _, v := range f.vms {
			if !v.unlisted {
				out = append(out, map[string]any{"vmid": v.id, "name": v.name, "status": v.status, "tags": v.tags, "template": b2i(v.template)})
			}
		}
		reply(w, out)
	case storRe.MatchString(p):
		f.storage(w, r, storRe.FindStringSubmatch(p))
	case taskRe.MatchString(p):
		f.taskStatus(w, taskRe.FindStringSubmatch(p)[1])
	case logRe.MatchString(p):
		var lines []map[string]any
		for i, l := range f.termLog {
			lines = append(lines, map[string]any{"n": i + 1, "t": l})
		}
		reply(w, lines)
	case vmRe.MatchString(p):
		m := vmRe.FindStringSubmatch(p)
		id, _ := strconv.Atoi(m[1])
		f.vmCall(w, r, id, m[2])
	default:
		fail(w, http.StatusNotFound, "no route "+p)
	}
}

func (f *fakePVE) resources(w http.ResponseWriter) {
	out := []map[string]any{{"id": "node/pve1", "type": "node", "node": "pve1"}}
	for _, v := range f.vms {
		if v.hidden || v.unlisted {
			continue
		}
		e := map[string]any{
			"id": fmt.Sprintf("qemu/%d", v.id), "type": "qemu", "vmid": v.id, "name": v.name,
			"node": v.node, "status": v.status, "tags": v.tags, "template": b2i(v.template),
		}
		if v.lag {
			// Tags are read from the config; the rest waits for pvestatd.
			delete(e, "name")
			delete(e, "template")
			e["status"] = "unknown"
		}
		out = append(out, e)
	}
	reply(w, out)
}

// statd is the node's statistics daemon finishing a round: every VM it had not
// published is now complete in the resource list.
func (f *fakePVE) statd() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.vms {
		v.lag = false
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (f *fakePVE) storage(w http.ResponseWriter, r *http.Request, m []string) {
	name, what := m[1], m[2]
	switch what {
	case "status":
		content := map[string]string{"local-lvm": "images,rootdir", "local": "iso,import,images"}[name]
		if c, ok := f.badCtnt[name]; ok {
			content = c
		}
		if content == "" {
			fail(w, http.StatusNotFound, "storage '"+name+"' does not exist")
			return
		}
		typ := map[string]string{"local-lvm": "lvmthin", "local": "dir"}[name]
		if t, ok := f.storType[name]; ok {
			typ = t
		}
		reply(w, map[string]any{"content": content, "active": 1, "type": typ})
	case "content":
		var items []map[string]string
		for v := range f.imported {
			items = append(items, map[string]string{"volid": "local:import/" + v})
		}
		reply(w, items)
	case "upload":
		f.upload(w, r)
	}
}

// The rules below are the ones of pve-storage 8.3 (Storage.pm and
// API2/Storage/Status.pm), not of this driver: an import upload takes only a
// .ova named with the safe characters, the archive must hold an .ovf member,
// and a guest imports a disk out of it by <storage>:import/<x>.ova/<disk>.
var (
	pveUploadImportRe = regexp.MustCompile(`^[a-zA-Z0-9\-.+=_]+\.ova$`)
	pveOVADiskRe      = regexp.MustCompile(`^[ a-zA-Z0-9.+=_-]+\.(qcow2|raw|vmdk)$`)
)

// upload mirrors the upload API. A bad file name is refused from the form
// header, before the body is read, and the connection is closed: a client
// that streams the body without Expect: 100-continue sees a broken pipe, as
// against a real node.
func (f *fakePVE) upload(w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	var content string
	for {
		part, err := mr.NextPart()
		if err != nil {
			fail(w, 400, "bad upload: no file part")
			return
		}
		if part.FormName() == "content" {
			b, _ := io.ReadAll(part)
			content = string(b)
			continue
		}
		if part.FormName() != "filename" {
			continue
		}
		name := part.FileName()
		if content != "import" {
			w.Header().Set("Connection", "close")
			fail(w, 400, "Parameter verification failed.")
			return
		}
		if !pveUploadImportRe.MatchString(name) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Connection", "close")
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "Parameter verification failed.\n", "errors": map[string]string{"filename": "invalid filename or wrong extension"}})
			return
		}
		members := map[string]bool{}
		hasOVF := false
		tr := tar.NewReader(part)
		var terr error
		for {
			h, e := tr.Next()
			if e != nil {
				terr = e
				break
			}
			members[h.Name] = true
			hasOVF = hasOVF || strings.HasSuffix(h.Name, ".ovf")
		}
		_, _ = io.Copy(io.Discard, part)
		f.uploads++
		upid := f.upid("imgcopy", 0)
		switch {
		case terr != io.EOF:
			f.taskFail[upid] = "ERROR: command 'tar -t -f' failed: " + terr.Error()
		case !hasOVF:
			f.taskFail[upid] = "ERROR: ova archive has no .ovf file inside"
		default:
			f.imported[name] = members
		}
		reply(w, upid)
		return
	}
}

// importFrom resolves a disk's import-from the way qemu-server does and
// returns the failure PVE would raise, or "".
func (f *fakePVE) importFrom(form url.Values, spec string) string {
	i := strings.Index(spec, ",import-from=")
	if i < 0 {
		return ""
	}
	src := spec[i+len(",import-from="):]
	store, vol, ok := strings.Cut(src, ":import/")
	if !ok || store != "local" {
		return "import-from " + src + " is not an import volume"
	}
	ovaName, disk, packed := strings.Cut(vol, ".ova/")
	if !packed {
		if _, ok := f.imported[vol]; !ok {
			return "volume " + src + " does not exist"
		}
		return ""
	}
	ovaName += ".ova"
	members, ok := f.imported[ovaName]
	if !ok {
		return "volume " + src + " does not exist"
	}
	if !pveOVADiskRe.MatchString(disk) || !members[disk] {
		return "unable to parse directory volume name 'import/" + vol + "'"
	}
	work := form.Get("import-working-storage")
	if work == "" {
		work = store
	}
	content := map[string]string{"local-lvm": "images,rootdir", "local": "iso,import,images"}[work]
	if c, ok := f.badCtnt[work]; ok {
		content = c
	}
	typ := map[string]string{"local-lvm": "lvmthin", "local": "dir"}[work]
	if t, ok := f.storType[work]; ok {
		typ = t
	}
	if !hasItem(content, "images") || !fileStorageTypes[typ] {
		return "import working storage '" + work + "' does not support 'images' content type or is not file based."
	}
	return ""
}

func (f *fakePVE) taskStatus(w http.ResponseWriter, upid string) {
	n, ok := f.tasks[upid]
	if !ok {
		fail(w, http.StatusNotFound, "no such task")
		return
	}
	f.tasks[upid] = n + 1
	if n == 0 {
		reply(w, map[string]string{"status": "running"})
		return
	}
	exit := "OK"
	if msg, ok := f.taskFail[upid]; ok {
		exit = msg
	}
	for op, msg := range f.failOps {
		if strings.Contains(upid, ":"+op+":") {
			exit = msg
		}
	}
	reply(w, map[string]string{"status": "stopped", "exitstatus": exit})
}

func (f *fakePVE) createVM(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.forms = map[string]string{}
	for k := range r.PostForm {
		f.forms[k] = r.PostForm.Get(k)
	}
	for _, k := range []string{"scsi0", "sata0", "virtio0"} {
		if msg := f.importFrom(r.PostForm, r.PostForm.Get(k)); msg != "" {
			fail(w, 400, msg)
			return
		}
	}
	id, _ := strconv.Atoi(r.PostForm.Get("vmid"))
	vm := f.add(&fakeVM{id: id, name: r.PostForm.Get("name"), tags: r.PostForm.Get("tags"), lag: true, hidden: f.hideNew, unlisted: f.unlistNew})
	vm.cfg["description"] = r.PostForm.Get("description")
	key := "scsi0"
	for _, k := range []string{"sata0", "virtio0"} {
		if r.PostForm.Get(k) != "" {
			key = k
		}
	}
	if f.diskKeyOverride != "" {
		key = f.diskKeyOverride
	}
	vm.cfg[key] = "local-lvm:vm-" + strconv.Itoa(id) + "-disk-0,size=" + f.diskSize
	f.nextID = id + 1
	reply(w, f.upid("qmcreate", id))
}

func (f *fakePVE) vmCall(w http.ResponseWriter, r *http.Request, id int, rest string) {
	vm, ok := f.vms[id]
	if !ok || vm.broken {
		fail(w, http.StatusInternalServerError, fmt.Sprintf("Configuration file 'nodes/pve1/qemu-server/%d.conf' does not exist", id))
		return
	}
	_ = r.ParseForm()
	switch {
	case rest == "" && r.Method == http.MethodDelete:
		if msg, bad := f.failOps["qmdestroy"]; !bad || msg == "OK" || strings.HasPrefix(msg, "WARNINGS") {
			delete(f.vms, id) // a destroy task that fails leaves the guest
		}
		reply(w, f.upid("qmdestroy", id))
	case rest == "/config" && r.Method == http.MethodGet:
		if f.cloneUnreadable && vm.cfg["relabeled"] == "1" {
			delete(vm.cfg, "relabeled")
			f.cloneUnreadable = false
			fail(w, http.StatusInternalServerError, "transient")
			return
		}
		cfg := map[string]string{"name": vm.name}
		if vm.template {
			cfg["template"] = "1"
		}
		for k, v := range vm.cfg {
			cfg[k] = v
		}
		reply(w, cfg)
	case rest == "/config" && r.Method == http.MethodPut:
		vm.tags = r.PostForm.Get("tags")
		if f.cloneUnreadable && strings.HasPrefix(vm.cfg["description"], "backroom-claim") {
			vm.cfg["relabeled"] = "1"
		}
		reply(w, nil)
	case rest == "/resize":
		k := r.PostForm.Get("disk")
		vm.cfg[k] = strings.Split(vm.cfg[k], ",")[0] + ",size=" + r.PostForm.Get("size")
		if f.resizeTask {
			reply(w, f.upid("qmresize", id))
			return
		}
		reply(w, nil)
	case rest == "/status/current":
		reply(w, map[string]string{"status": vm.status})
	case rest == "/status/start":
		vm.status = "running"
		reply(w, f.upid("qmstart", id))
	case rest == "/status/stop":
		vm.status = "stopped"
		reply(w, f.upid("qmstop", id))
	case rest == "/status/shutdown":
		f.forms["shutdown"] = r.PostForm.Get("timeout") + "," + r.PostForm.Get("forceStop")
		vm.status = "stopped"
		reply(w, f.upid("qmshutdown", id))
	case rest == "/clone":
		nid, _ := strconv.Atoi(r.PostForm.Get("newid"))
		cl := f.add(&fakeVM{id: nid, name: r.PostForm.Get("name"), tags: vm.tags, lag: true})
		if f.cloneKeepsName {
			cl.name = vm.name
		}
		cl.cfg["description"] = r.PostForm.Get("description")
		f.nextID = nid + 1
		reply(w, f.upid("qmclone", nid))
	case rest == "/snapshot" && r.Method == http.MethodGet:
		out := []map[string]any{{"name": "current"}}
		for _, s := range vm.snaps {
			out = append(out, map[string]any{"name": s.name, "snaptime": s.at})
		}
		reply(w, out)
	case rest == "/snapshot" && r.Method == http.MethodPost:
		vm.snaps = append(vm.snaps, fakeSnap{r.PostForm.Get("snapname"), int64(1000 + len(vm.snaps))})
		reply(w, f.upid("qmsnapshot", id))
	case strings.HasSuffix(rest, "/rollback"):
		reply(w, f.upid("qmrollback", id))
	case strings.HasPrefix(rest, "/snapshot/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(rest, "/snapshot/")
		for i, s := range vm.snaps {
			if s.name == name {
				vm.snaps = append(vm.snaps[:i], vm.snaps[i+1:]...)
			}
		}
		reply(w, f.upid("qmdelsnapshot", id))
	case rest == "/vncproxy":
		f.vncProxy(w, r, vm)
	case rest == "/termproxy":
		if r.PostForm.Get("serial") != "serial0" {
			fail(w, http.StatusBadRequest, "Parameter verification failed.\nserial: value expected")
			return
		}
		reply(w, map[string]any{"port": 5900, "ticket": "PVEVNC:ticket+/=", "user": testTokID, "upid": f.upid("vncproxy", id)})
	default:
		fail(w, http.StatusNotFound, "no route "+rest)
	}
}

const (
	vncTicket   = "PVEVNC:vncticket+/="
	vncPassword = "oneTimePw"
)

func (f *fakePVE) vncProxy(w http.ResponseWriter, r *http.Request, vm *fakeVM) {
	f.vncForms = append(f.vncForms, r.PostForm)
	if vm.status != "running" || f.vnc == nil {
		fail(w, http.StatusInternalServerError, "VM "+strconv.Itoa(vm.id)+" not running")
		return
	}
	if f.noGenPass && r.PostForm.Get("generate-password") != "" {
		fail(w, http.StatusBadRequest, "Parameter verification failed.\ngenerate-password: property is not defined in schema")
		return
	}
	if op, ok := f.failOps["vncproxy"]; ok {
		fail(w, http.StatusForbidden, "Permission check failed ("+op+")")
		return
	}
	out := map[string]any{"port": "5901", "ticket": vncTicket, "user": testTokID, "upid": "x", "cert": "x"}
	if f.vncTicketless {
		delete(out, "ticket")
	}
	if r.PostForm.Get("generate-password") != "" {
		out["password"] = vncPassword
	}
	reply(w, out)
}

// serveVNC relays the websocket to the fake RFB server, as pveproxy relays it
// to QEMU's VNC server.
func (f *fakePVE) serveVNC(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("vncticket") != vncTicket {
		http.Error(w, "bad ticket", http.StatusForbidden)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		return
	}
	conn := websocket.NetConn(r.Context(), c, websocket.MessageBinary)
	defer func() { _ = conn.Close() }()
	_ = f.vnc.Serve(conn)
}

func (f *fakePVE) serveWS(w http.ResponseWriter, r *http.Request) {
	if f.refuseWS {
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	if r.URL.Query().Get("port") == "5901" {
		f.serveVNC(w, r)
		return
	}
	if r.URL.Query().Get("port") != "5900" || r.URL.Query().Get("vncticket") != "PVEVNC:ticket+/=" {
		http.Error(w, "bad ticket", http.StatusForbidden)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		return
	}
	f.mu.Lock()
	f.gotProto = c.Subprotocol()
	f.mu.Unlock()
	defer func() { _ = c.CloseNow() }()
	f.termproxy(r.Context(), c)
}

// termproxy plays pve-xtermjs's termproxy and the `qm terminal` it runs, as
// read from their source: the first bytes are "<user>:<ticket>\n" with the user
// the termproxy call returned, anything else ends the connection without an
// answer; "OK" follows; `qm terminal` prints its banner on the pty, and until
// socat has made the pty raw a byte written is echoed by the line discipline
// and never reaches the guest; after that input is parsed as termproxy parses
// it and the guest (an echo) answers with raw output.
func (f *fakePVE) termproxy(ctx context.Context, c *websocket.Conn) {
	var in []byte
	for !bytes.Contains(in, []byte("\n")) {
		_, m, err := c.Read(ctx)
		if err != nil {
			return
		}
		in = append(in, m...)
	}
	i := bytes.IndexByte(in, '\n')
	line, rest := string(in[:i]), in[i+1:]
	f.mu.Lock()
	garbage := f.garbageLogin
	f.mu.Unlock()
	if user, ticket, ok := strings.Cut(line, ":"); !ok || user != testTokID || ticket != "PVEVNC:ticket+/=" {
		f.mu.Lock()
		f.termLog = append(f.termLog, "failed reading ticket: authentication request failed")
		f.mu.Unlock()
		return
	}
	if garbage {
		_ = c.Write(ctx, websocket.MessageBinary, []byte("NO"))
		return
	}
	_ = c.Write(ctx, websocket.MessageBinary, []byte("OK"))
	f.mu.Lock()
	parts, silent, delay, cooked := f.bannerParts, f.silent, f.qmDelay, f.cookedFor
	f.mu.Unlock()
	if parts == nil {
		parts = []string{"starting serial terminal on interface serial0\r\n"}
	}
	rawAt := time.Now().Add(delay + cooked)
	go func() {
		time.Sleep(delay)
		for _, part := range parts {
			if silent {
				return
			}
			_ = c.Write(ctx, websocket.MessageBinary, []byte(part))
			time.Sleep(time.Millisecond)
		}
	}()
	var p tpParser
	feed := func(msg []byte) {
		if string(msg) == "2" {
			f.mu.Lock()
			f.pings++
			f.mu.Unlock()
		}
		if time.Now().Before(rawAt) {
			// A cooked pty with echo on: the line discipline answers, the
			// guest hears nothing.
			_ = c.Write(ctx, websocket.MessageBinary, bytes.ReplaceAll(msg, []byte("\n"), []byte("\r\n")))
			return
		}
		if out := p.feed(msg); len(out) > 0 {
			_ = c.Write(ctx, websocket.MessageBinary, out)
		}
	}
	if len(rest) > 0 {
		feed(rest)
	}
	for {
		_, msg, err := c.Read(ctx)
		if err != nil {
			return
		}
		feed(msg)
	}
}

// tpParser is termproxy's input parser (process_queue in main.rs): "0:<len>:"
// starts len bytes of data, "1:<cols>:<rows>:" is a resize, any other byte is
// skipped, which is how the "2" ping is ignored.
type tpParser struct {
	buf       []byte
	remaining int
}

func (p *tpParser) feed(in []byte) []byte {
	p.buf = append(p.buf, in...)
	var out []byte
	number := func() (int, bool) {
		i := bytes.IndexByte(p.buf, ':')
		if i < 0 {
			return 0, false
		}
		n, err := strconv.Atoi(string(p.buf[:i]))
		p.buf = p.buf[i+1:]
		return n, err == nil
	}
	for {
		if p.remaining > 0 {
			n := min(p.remaining, len(p.buf))
			out = append(out, p.buf[:n]...)
			p.buf = p.buf[n:]
			p.remaining -= n
			if p.remaining > 0 {
				return out
			}
			continue
		}
		if len(p.buf) < 2 {
			return out
		}
		switch p.buf[0] {
		case '0':
			if bytes.IndexByte(p.buf, ':') < 0 {
				return out
			}
			p.buf = p.buf[2:]
			n, ok := number()
			if !ok {
				return out
			}
			p.remaining = n
		case '1':
			p.buf = p.buf[2:]
			number()
			number()
		default:
			p.buf = p.buf[1:]
		}
	}
}

func (f *fakePVE) callCount(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// srcFor trusts the fake server's certificate through a CA file.
func srcFor(f *fakePVE) Source {
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
	return Source{ReadFile: func(string) ([]byte, error) { return pemBytes, nil }}
}

func pveProfile(f *fakePVE, extra map[string]string) Profile {
	vals := map[string]string{
		SetURL: f.srv.URL, SetTokenID: testTokID, SetTokenSecret: testSecret,
		SetNode: "pve1", SetStorage: "local-lvm", SetCAFile: "ca.pem",
	}
	for k, v := range extra {
		vals[k] = v
	}
	return Profile{Kind: KindProxmox, Values: vals}
}

func newTestHost(t *testing.T, f *fakePVE, extra map[string]string) *Proxmox {
	t.Helper()
	c, err := newProxmox(pveProfile(f, extra), srcFor(f), withFastPoll(), withKeepalive(5*time.Millisecond), withSettle(80*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testDisk(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(p, []byte("QFI\xfb disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func testSpec(t *testing.T, name string) CreateSpec {
	return CreateSpec{
		Name: name, CPUs: 2, MemoryMiB: 1024, DiskBytes: 8 << 30,
		Disk: testDisk(t), DiskFormat: "qcow2", DiskSHA256: strings.Repeat("ab", 32), Network: true,
		Labels: NewLabels("ci", time.Unix(1_700_000_000, 0), time.Hour),
	}
}

func mustCreate(t *testing.T, c *Proxmox, name string) {
	t.Helper()
	if err := c.Create(context.Background(), testSpec(t, name)); err != nil {
		t.Fatalf("Create %s: %v", name, err)
	}
}

func TestProxmoxCreateAndLifecycle(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	if c.Kind() != KindProxmox {
		t.Fatal(c.Kind())
	}
	mustCreate(t, c, "web")
	if f.uploads != 1 {
		t.Fatalf("uploads = %d", f.uploads)
	}
	for k, want := range map[string]string{
		"name": "web", "memory": "1024", "cores": "2", "serial0": "socket", "net0": "virtio,bridge=vmbr0",
		"scsi0": "local-lvm:0,import-from=local:import/backroom-abababababababab.ova/backroom-abababababababab.qcow2", "boot": "order=scsi0",
	} {
		if f.forms[k] != want {
			t.Errorf("form %s = %q, want %q", k, f.forms[k], want)
		}
	}
	if !strings.Contains(f.forms["tags"], "backroom;") || !strings.Contains(f.forms["tags"], "bk-owner-ci") {
		t.Errorf("tags = %q", f.forms["tags"])
	}
	// The disk was 2G and 8 GiB was asked: grown.
	if got := f.byName("web").cfg["scsi0"]; !strings.HasSuffix(got, "size=8589934592") {
		t.Errorf("scsi0 = %q", got)
	}

	g, err := c.Get(ctx, "web")
	if err != nil || g.State != StateStopped || g.Labels.Owner != "ci" || g.Labels.Expires.IsZero() {
		t.Fatalf("Get = %+v, %v", g, err)
	}
	if err := c.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if g, _ := c.Get(ctx, "web"); g.State != StateRunning {
		t.Fatalf("state %v", g.State)
	}
	if err := c.Shutdown(ctx, "web", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if f.forms["shutdown"] != "90,1" {
		t.Errorf("shutdown form %q", f.forms["shutdown"])
	}
	// Stopping a stopped guest is a no-op.
	before := f.callCount("POST /api2/json/nodes/pve1/qemu/100/status/")
	if err := c.Stop(ctx, "web"); err != nil || f.callCount("POST /api2/json/nodes/pve1/qemu/100/status/") != before {
		t.Fatalf("Stop on stopped: %v", err)
	}
	if err := c.Shutdown(ctx, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	// Delete stops a running guest first.
	if err := c.Delete(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if f.byName("web") != nil {
		t.Fatal("guest still exists")
	}
	if _, err := c.Get(ctx, "web"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete: %v", err)
	}
}

func TestProxmoxImageUploadedOnce(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "one")
	mustCreate(t, c, "two")
	if f.uploads != 1 {
		t.Fatalf("uploads = %d, want 1: the second guest reuses the cached disk", f.uploads)
	}
}

func TestProxmoxCreateVariants(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, map[string]string{SetBIOS: "ovmf", SetBridge: "vmbr7", SetImportStorage: "local"})
	spec := testSpec(t, "nonet")
	spec.Network = false
	spec.DiskBytes = 0
	spec.DiskFormat = "raw"
	spec.DiskSHA256 = strings.Repeat("12", 32)
	if err := c.Create(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.forms["net0"]; ok {
		t.Error("net0 set for a guest without network")
	}
	if f.forms["bios"] != "ovmf" || !strings.HasPrefix(f.forms["efidisk0"], "local-lvm:1,efitype=4m") {
		t.Errorf("ovmf forms: %v", f.forms)
	}
	if !strings.HasSuffix(f.forms["scsi0"], "/backroom-1212121212121212.raw") {
		t.Errorf("scsi0 %q", f.forms["scsi0"])
	}
	// A disk already as large as asked is not resized.
	f.diskSize = "8G"
	spec2 := testSpec(t, "same")
	if err := c.Create(context.Background(), spec2); err != nil {
		t.Fatal(err)
	}
	if n := f.callCount("PUT /api2/json/nodes/pve1/qemu/101/resize"); n != 0 {
		t.Errorf("resize called %d times", n)
	}
	// Units are read: 1024M is a gigabyte, so asking 1 GiB changes nothing.
	f.diskSize = "1024M"
	spec3 := testSpec(t, "units")
	spec3.DiskBytes = 1 << 30
	if err := c.Create(context.Background(), spec3); err != nil {
		t.Fatal(err)
	}
	for _, sz := range []string{"3K", "2T"} {
		f.diskSize = sz
		s := testSpec(t, "u"+strings.ToLower(sz))
		s.DiskBytes = 0
		if err := c.Create(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if got, _ := c.diskSize(context.Background(), f.byName(s.Name).id, "scsi0"); got == 0 {
			t.Errorf("size %s unread", sz)
		}
	}
}

func TestProxmoxRefusesKernelBoot(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	var kb KernelBooter = c
	err := kb.KernelBoot()
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("KernelBoot = %v, want ErrUnsupported", err)
	}
	for _, want := range []string{"args", "root@pam", "API token", "linux-amd64-disk-image"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the reason must mention %q: %v", want, err)
		}
	}
	spec := testSpec(t, "kern")
	spec.Kernel = spec.Disk
	spec.Disk, spec.DiskFormat, spec.DiskSHA256 = "", "", ""
	before := len(f.calls)
	if err := c.Create(context.Background(), spec); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Create = %v, want ErrUnsupported", err)
	}
	if len(f.calls) != before {
		t.Errorf("a refused kernel boot made API calls: %v", f.calls[before:])
	}
}

func TestProxmoxCreateErrors(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	mustCreate(t, c, "dup")
	if err := c.Create(ctx, testSpec(t, "dup")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate: %v", err)
	}
	bad := testSpec(t, "badfmt")
	bad.DiskFormat = "vhdx"
	if err := c.Create(ctx, bad); err == nil || !strings.Contains(err.Error(), "qcow2 or raw") {
		t.Errorf("format: %v", err)
	}
	nosha := testSpec(t, "nosha")
	nosha.DiskSHA256 = "ab"
	if err := c.Create(ctx, nosha); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("sha: %v", err)
	}
	missing := testSpec(t, "nodisk")
	missing.Disk = filepath.Join(t.TempDir(), "absent")
	missing.DiskSHA256 = strings.Repeat("cd", 32)
	if err := c.Create(ctx, missing); err == nil {
		t.Error("missing disk accepted")
	}

	// A failing create task removes the half-made guest.
	f.failOps["qmcreate"] = "ERROR: no space"
	if err := c.Create(ctx, testSpec(t, "boom")); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Fatalf("task failure: %v", err)
	}
	if f.byName("boom") != nil {
		t.Error("failed guest was not cleaned up")
	}
	delete(f.failOps, "qmcreate")

	// A failing upload task is reported.
	f.failOps["imgcopy"] = "ERROR: upload broke"
	up := testSpec(t, "upfail")
	up.DiskSHA256 = strings.Repeat("ef", 32)
	if err := c.Create(ctx, up); err == nil || !strings.Contains(err.Error(), "upload broke") {
		t.Fatalf("upload failure: %v", err)
	}
	delete(f.failOps, "imgcopy")

	// A failing resize cleans up too.
	f.diskSize = "1G"
	f.failOps["qmdestroy"] = "OK"
	g := testSpec(t, "grow")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/resize") {
			fail(w, 500, "resize refused")
			return
		}
		f.serve(w, r)
	})
	if err := c.Create(ctx, g); err == nil || !strings.Contains(err.Error(), "resize refused") {
		t.Fatalf("resize failure: %v", err)
	}
	if f.byName("grow") != nil {
		t.Error("guest left after a failed resize")
	}
}

func TestProxmoxListAndGet(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	f.add(&fakeVM{name: "b-mine", tags: "backroom;bk-owner-ana;bk-expires-100"})
	f.add(&fakeVM{name: "a-mine", tags: "backroom", status: "running"})
	f.add(&fakeVM{name: "foreign", tags: "prod"})
	f.add(&fakeVM{name: "elsewhere", tags: "backroom", node: "pve2"})
	f.add(&fakeVM{name: "tmpl", tags: "backroom", template: true})
	f.add(&fakeVM{name: "weird", tags: "backroom", status: "paused"})
	gs, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range gs {
		names = append(names, g.Name)
	}
	if strings.Join(names, ",") != "a-mine,b-mine,weird" {
		t.Fatalf("List = %v", names)
	}
	if gs[0].State != StateRunning || gs[2].State != StateUnknown || gs[1].Labels.Owner != "ana" || !gs[1].Labels.Expired(time.Now()) {
		t.Errorf("List details: %+v", gs)
	}
	if _, err := c.Get(ctx, "foreign"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a guest backroom did not create must be invisible: %v", err)
	}
	// A guest that vanishes between listing and the call is ErrNotFound.
	f.byName("a-mine").broken = true
	for name, call := range map[string]func() error{
		"get":   func() error { _, err := c.Get(ctx, "a-mine"); return err },
		"start": func() error { return c.Start(ctx, "a-mine") },
		"stop":  func() error { return c.Stop(ctx, "a-mine") },
		"snaps": func() error { _, err := c.Snapshots(ctx, "a-mine"); return err },
		"dial":  func() error { _, err := c.DialAgent(ctx, "a-mine"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a vanished guest: %v", name, err)
		}
	}
}

func TestProxmoxNotFoundEverywhere(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	calls := map[string]func() error{
		"start":    func() error { return c.Start(ctx, "no") },
		"stop":     func() error { return c.Stop(ctx, "no") },
		"shutdown": func() error { return c.Shutdown(ctx, "no", time.Second) },
		"delete":   func() error { return c.Delete(ctx, "no") },
		"snapshot": func() error { return c.Snapshot(ctx, "no", "s1") },
		"snaps":    func() error { _, err := c.Snapshots(ctx, "no"); return err },
		"restore":  func() error { return c.Restore(ctx, "no", "s1") },
		"delsnap":  func() error { return c.DeleteSnapshot(ctx, "no", "s1") },
		"clone":    func() error { return c.Clone(ctx, "no", "n2", Labels{}) },
		"dial":     func() error { _, err := c.DialAgent(ctx, "no"); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProxmoxSnapshots(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	mustCreate(t, c, "vm")
	for _, n := range []string{"first", "second"} {
		if err := c.Snapshot(ctx, "vm", n); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Snapshot(ctx, "vm", "first"); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("duplicate: %v", err)
	}
	for _, bad := range []string{"1abc", "has space", "current", "", "a.b"} {
		if err := c.Snapshot(ctx, "vm", bad); err == nil || !strings.Contains(err.Error(), "must start with a letter") {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	got, err := c.Snapshots(ctx, "vm")
	if err != nil || len(got) != 2 || got[0].Name != "first" || got[1].Name != "second" || got[0].Created.IsZero() {
		t.Fatalf("Snapshots = %+v, %v", got, err)
	}
	if err := c.Restore(ctx, "vm", "first"); err != nil {
		t.Fatal(err)
	}
	if err := c.Restore(ctx, "vm", "ghost"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("restore ghost: %v", err)
	}
	if err := c.DeleteSnapshot(ctx, "vm", "first"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteSnapshot(ctx, "vm", "first"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("delete twice: %v", err)
	}
	if got, _ := c.Snapshots(ctx, "vm"); len(got) != 1 || got[0].Name != "second" {
		t.Errorf("after delete: %+v", got)
	}
}

func TestProxmoxClone(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	mustCreate(t, c, "src")
	labels := NewLabels("bob", time.Unix(1_800_000_000, 0), time.Hour)
	if err := c.Clone(ctx, "src", "copy", labels); err != nil {
		t.Fatal(err)
	}
	g, err := c.Get(ctx, "copy")
	if err != nil || g.Labels.Owner != "bob" {
		t.Fatalf("clone labels: %+v, %v", g, err)
	}
	if err := c.Clone(ctx, "src", "copy", labels); !errors.Is(err, ErrExists) {
		t.Errorf("clone onto existing: %v", err)
	}
	f.failOps["qmclone"] = "ERROR: clone broke"
	if err := c.Clone(ctx, "src", "other", labels); err == nil || !strings.Contains(err.Error(), "clone broke") {
		t.Errorf("clone failure: %v", err)
	}
	if f.byName("other") != nil {
		t.Error("failed clone left a guest")
	}
}

func TestProxmoxDuplicateNamesAreNeverGuessed(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	tags := strings.Join(NewLabels("ann", time.Unix(1_800_000_000, 0), time.Hour).Tags(), ";")
	f.add(&fakeVM{name: "twin", tags: tags})
	f.add(&fakeVM{name: "twin", tags: tags})
	if err := c.Delete(t.Context(), "twin"); err == nil || !strings.Contains(err.Error(), "twin") {
		t.Fatalf("delete picked a guest among duplicates: %v", err)
	}
	if _, err := c.Get(t.Context(), "twin"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("get on duplicates = %v", err)
	}
	n := 0
	for _, v := range f.vms {
		if v.name == "twin" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d guests left, want both untouched", n)
	}
}

func TestProxmoxRejectedCreateSparesConcurrentGuest(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	spec := testSpec(t, "shared")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/qemu") {
			f.mu.Lock()
			f.add(&fakeVM{id: f.nextID, name: "shared", tags: strings.Join(spec.Labels.Tags(), ";"), cfg: map[string]string{"description": "backroom-claim:winner"}})
			f.mu.Unlock()
			fail(w, 500, "unable to create VM: VM already exists")
			return
		}
		f.serve(w, r)
	})
	if err := c.Create(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("create: %v", err)
	}
	if f.byName("shared") == nil {
		t.Fatal("a rejected create destroyed the guest another run made under the same name")
	}
}

func TestProxmoxCheck(t *testing.T) {
	f := newFakePVE(t)
	ctx := context.Background()
	if err := newTestHost(t, f, nil).Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := newTestHost(t, f, map[string]string{SetNode: "ghost"}).Check(ctx); err == nil || !strings.Contains(err.Error(), `node "ghost"`) {
		t.Errorf("bad node: %v", err)
	}
	if err := newTestHost(t, f, map[string]string{SetStorage: "nope"}).Check(ctx); err == nil || !strings.Contains(err.Error(), `disk storage "nope"`) {
		t.Errorf("bad storage: %v", err)
	}
	f.badCtnt["local"] = "iso"
	err := newTestHost(t, f, nil).Check(ctx)
	if err == nil || !strings.Contains(err.Error(), `content type "import"`) || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_IMPORT_STORAGE") {
		t.Errorf("import storage without import content: %v", err)
	}
	delete(f.badCtnt, "local")
	f.badCtnt["local-lvm"] = "iso"
	if err := newTestHost(t, f, nil).Check(ctx); err == nil || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_STORAGE") {
		t.Errorf("disk storage without images: %v", err)
	}
}

func TestProxmoxAuthAndSecretHygiene(t *testing.T) {
	f := newFakePVE(t)
	ctx := context.Background()
	p := pveProfile(f, map[string]string{SetTokenSecret: "wrong-secret-value"})
	c, err := newProxmox(p, srcFor(f), withFastPoll())
	if err != nil {
		t.Fatal(err)
	}
	err = c.Check(ctx)
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnauthorized {
		t.Fatalf("want a 401, got %v", err)
	}
	for _, e := range []error{err, ae} {
		if strings.Contains(e.Error(), "wrong-secret-value") || strings.Contains(e.Error(), testSecret) {
			t.Errorf("secret leaked: %v", e)
		}
	}
	// A server that is down: the error names the call and carries no secret.
	f.srv.Close()
	c2 := newTestHost(t, f, nil)
	err = c2.Check(ctx)
	if err == nil || strings.Contains(err.Error(), testSecret) {
		t.Errorf("down server: %v", err)
	}
}

func TestProxmoxApiMessages(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{401, "", "unauthorized"},
		{500, `{"message":"boom"}`, "boom"},
		{502, "bad gateway text", "bad gateway text"},
		{503, "", "503"},
	}
	for _, tc := range cases {
		resp := &http.Response{StatusCode: tc.status, Status: strconv.Itoa(tc.status) + " X"}
		if got := apiMessage(resp, []byte(tc.body)); !strings.Contains(got, tc.want) {
			t.Errorf("apiMessage(%d,%q) = %q", tc.status, tc.body, got)
		}
	}
	if !(&apiError{Status: 500, Msg: "x does not exist"}).notFound() || (&apiError{Status: 500, Msg: "x"}).notFound() {
		t.Error("notFound")
	}
}

func TestProxmoxNotAPVEAnswer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") }))
	defer srv.Close()
	f := &fakePVE{srv: srv}
	c := newTestHost(t, f, nil)
	if err := c.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "not a PVE answer") {
		t.Errorf("got %v", err)
	}
}

func TestProxmoxTLS(t *testing.T) {
	f := newFakePVE(t)
	ctx := context.Background()
	hint := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "BACKROOM_PROXMOX_CA_FILE") && strings.Contains(err.Error(), "BACKROOM_PROXMOX_FINGERPRINT")
	}
	// No CA and no pin: the self-signed certificate must not verify.
	plain := Profile{Kind: KindProxmox, Values: pveProfile(f, nil).Values}
	delete(plain.Values, SetCAFile)
	c, err := newProxmox(plain, Source{}, withFastPoll())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(ctx); !hint(err) {
		t.Fatalf("untrusted certificate: %v", err)
	}
	// An exact fingerprint pin passes, even with colons and upper case.
	sum := sha256.Sum256(f.srv.Certificate().Raw)
	fp := hex.EncodeToString(sum[:])
	pinned := Profile{Kind: KindProxmox, Values: pveProfile(f, map[string]string{SetFingerprint: strings.ToUpper(fp[:2]) + ":" + fp[2:]}).Values}
	delete(pinned.Values, SetCAFile)
	c, err = newProxmox(pinned, Source{}, withFastPoll())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(ctx); err != nil {
		t.Fatalf("pinned: %v", err)
	}
	// A wrong pin fails with the hint.
	wrong := Profile{Kind: KindProxmox, Values: pveProfile(f, map[string]string{SetFingerprint: strings.Repeat("00", 32)}).Values}
	delete(wrong.Values, SetCAFile)
	c, _ = newProxmox(wrong, Source{}, withFastPoll())
	if err := c.Check(ctx); !hint(err) || !strings.Contains(err.Error(), "does not match the pinned") {
		t.Fatalf("wrong pin: %v", err)
	}
	// The explicit opt-out connects.
	insecure := Profile{Kind: KindProxmox, Values: pveProfile(f, map[string]string{SetInsecure: "1"}).Values}
	delete(insecure.Values, SetCAFile)
	c, _ = newProxmox(insecure, Source{}, withFastPoll())
	if err := c.Check(ctx); err != nil {
		t.Fatalf("insecure: %v", err)
	}
	// A CA file that is not PEM, or missing, is a configuration error.
	badSrc := Source{ReadFile: func(string) ([]byte, error) { return []byte("junk"), nil }}
	if _, err := newProxmox(pveProfile(f, nil), badSrc); err == nil {
		t.Error("junk CA accepted")
	}
	// A server certificate for another name is refused too.
	var he x509.HostnameError
	if !errors.As(&tls.CertificateVerificationError{Err: he}, &he) {
		t.Error("sanity")
	}
}

func TestNewProxmoxRejects(t *testing.T) {
	if _, err := NewProxmox(Profile{Kind: KindLibvirt}, Source{}); err == nil {
		t.Error("libvirt profile accepted")
	}
	if _, err := NewProxmox(Profile{Kind: KindProxmox, Values: map[string]string{SetURL: "https://a b/"}}, Source{}); err == nil {
		t.Error("bad url accepted")
	}
	c, err := NewProxmox(Profile{Kind: KindProxmox, Values: map[string]string{
		SetURL: "http://pve.lab:8006/", SetTokenID: testTokID, SetTokenSecret: "x", SetNode: "n", SetStorage: "s", SetInsecure: "1",
	}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if c.wsBase != "ws://pve.lab:8006/api2/json" || c.base != "http://pve.lab:8006/api2/json" {
		t.Errorf("bases: %s %s", c.base, c.wsBase)
	}
}

func TestProxmoxDialAgent(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	mustCreate(t, c, "con")
	conn, err := c.DialAgent(ctx, "con")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// The banner `qm terminal` prints is not guest output: the first byte
	// read is the first byte the guest sends.
	if _, err := conn.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "first" {
		t.Fatalf("first output %q, %v", buf, err)
	}
	f.mu.Lock()
	proto := f.gotProto
	f.mu.Unlock()
	if proto != "binary" {
		t.Errorf("subprotocol %q", proto)
	}
	// A write larger than one frame comes back whole through the echo.
	payload := []byte(strings.Repeat("0123456789abcdef", 700)) // 11200 bytes, 3 frames
	done := make(chan error, 1)
	go func() {
		n, err := conn.Write(payload)
		if err == nil && n != len(payload) {
			err = fmt.Errorf("short write %d", n)
		}
		done <- err
	}()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Error("echo mismatch")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The keepalive pings the relay.
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		n := f.pings
		f.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no keepalive seen")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Small reads drain a message across calls.
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	one := make([]byte, 2)
	for sb.Len() < 5 {
		n, err := conn.Read(one)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(one[:n])
	}
	if sb.String() != "hello" {
		t.Errorf("got %q", sb.String())
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := conn.Read(one); !errors.Is(err, io.EOF) {
		t.Errorf("read after close: %v", err)
	}
}

func TestProxmoxDialAgentFailures(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	mustCreate(t, c, "con")
	f.mu.Lock()
	f.refuseWS = true
	f.mu.Unlock()
	if _, err := c.DialAgent(ctx, "con"); err == nil || !strings.Contains(err.Error(), "serial console") {
		t.Errorf("refused upgrade: %v", err)
	}
	f.mu.Lock()
	f.refuseWS = false
	f.mu.Unlock()

	// A relay that rejects the ticket answers something other than OK.
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/termproxy") {
			reply(w, map[string]any{"port": 5900, "ticket": "PVEVNC:ticket+/=", "user": "someone-else", "upid": "UPID:pve1:00000001:00000001:00000001:vncproxy:100:root@pam!bk:"})
			return
		}
		f.serve(w, r)
	})
	_, err := c.DialAgent(ctx, "con")
	if err == nil || !strings.Contains(err.Error(), "closed the connection after the login line") {
		t.Errorf("bad ticket: %v", err)
	}
	// The reason termproxy logged on the node is in the error.
	if err == nil || !strings.Contains(err.Error(), "authentication request failed") {
		t.Errorf("task log missing: %v", err)
	}
	// A relay that answers the login with something else refuses it.
	f.srv.Config.Handler = http.HandlerFunc(f.serve)
	f.mu.Lock()
	f.garbageLogin = true
	f.mu.Unlock()
	if _, err := c.DialAgent(ctx, "con"); err == nil || !strings.Contains(err.Error(), "refused the ticket") {
		t.Errorf("garbage login: %v", err)
	}
	f.mu.Lock()
	f.garbageLogin = false
	f.mu.Unlock()
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/termproxy") {
			reply(w, map[string]any{"port": 5900, "ticket": "PVEVNC:ticket+/=", "user": "someone-else", "upid": "UPID:x"})
			return
		}
		f.serve(w, r)
	})
	if _, err := c.DialAgent(ctx, "con"); err == nil {
		t.Error("a login as another user opened")
	}
	// A termproxy answer without a ticket is rejected.
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/termproxy") {
			reply(w, map[string]any{"port": 5900})
			return
		}
		f.serve(w, r)
	})
	if _, err := c.DialAgent(ctx, "con"); err == nil || !strings.Contains(err.Error(), "unexpected answer") {
		t.Errorf("no ticket: %v", err)
	}
	// A termproxy 403 is reported with the guest name.
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/termproxy") {
			fail(w, 403, "Permission check failed (VM.Console)")
			return
		}
		f.serve(w, r)
	})
	if _, err := c.DialAgent(ctx, "con"); err == nil || !strings.Contains(err.Error(), "VM.Console") {
		t.Errorf("403: %v", err)
	}
}

func TestFrameInput(t *testing.T) {
	cases := map[string]string{"": "0:0:", "abc": "0:3:abc", "a:b\n": "0:4:a:b\n"}
	for in, want := range cases {
		if got := string(frameInput([]byte(in))); got != want {
			t.Errorf("frameInput(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitTagsAndStates(t *testing.T) {
	if got := splitTags("a;b,c d"); len(got) != 4 {
		t.Errorf("splitTags = %v", got)
	}
	if pveState("running") != StateRunning || pveState("stopped") != StateStopped || pveState("x") != StateUnknown {
		t.Error("pveState")
	}
	if !hasItem("iso, import", "import") || hasItem("iso", "import") {
		t.Error("hasItem")
	}
}

func TestProxmoxNextIDBad(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/nextid") {
			reply(w, "abc")
			return
		}
		f.serve(w, r)
	})
	if err := c.Create(context.Background(), testSpec(t, "x")); err == nil || !strings.Contains(err.Error(), "not a number") {
		t.Errorf("nextid: %v", err)
	}
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/nextid") {
			reply(w, 150)
			return
		}
		f.serve(w, r)
	})
	if err := c.Create(context.Background(), testSpec(t, "x")); err != nil {
		t.Errorf("numeric nextid: %v", err)
	}
}

func TestProxmoxContextCancel(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "vm")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Start(ctx, "vm"); err == nil {
		t.Error("cancelled context accepted")
	}
	// A task that never stops ends with the context.
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/tasks/") {
			reply(w, map[string]string{"status": "running"})
			return
		}
		f.serve(w, r)
	})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if err := c.Start(ctx2, "vm"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("hung task: %v", err)
	}
}

func TestProxmoxTaskStatusError(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "vm")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/tasks/") {
			fail(w, 500, "task db down")
			return
		}
		f.serve(w, r)
	})
	if err := c.Start(context.Background(), "vm"); err == nil || !strings.Contains(err.Error(), "task db down") {
		t.Errorf("got %v", err)
	}
}

func TestProxmoxNonTaskAnswers(t *testing.T) {
	c := &Proxmox{}
	if err := c.task(context.Background(), json.RawMessage(`null`)); err != nil {
		t.Error(err)
	}
	if err := c.task(context.Background(), json.RawMessage(`"not-a-upid"`)); err != nil {
		t.Error(err)
	}
}

// Delete refuses a name two guests share, but DeleteGuest addresses one by its
// vmid, so reap can remove them; it checks the vmid still means that guest.
func TestProxmoxDeleteGuestByVMID(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	ctx := t.Context()
	tags := strings.Join(NewLabels("ann", time.Unix(1_800_000_000, 0), time.Hour).Tags(), ";")
	first := f.add(&fakeVM{name: "twin", tags: tags})
	second := f.add(&fakeVM{name: "twin", tags: tags, status: "running"})
	other := f.add(&fakeVM{name: "keep", tags: tags})
	foreign := f.add(&fakeVM{name: "twin"}) // no backroom tag

	gs, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, g := range gs {
		if g.Name == "twin" {
			ids[g.ID] = true
		}
	}
	if len(ids) != 2 || !ids[strconv.Itoa(first.id)] || !ids[strconv.Itoa(second.id)] {
		t.Fatalf("List must carry each guest's vmid, got %v", gs)
	}

	for _, vm := range []*fakeVM{second, first} {
		if err := c.DeleteGuest(ctx, Guest{Name: "twin", ID: strconv.Itoa(vm.id)}); err != nil {
			t.Fatalf("DeleteGuest %d: %v", vm.id, err)
		}
	}
	for _, id := range []int{first.id, second.id} {
		if _, ok := f.vms[id]; ok {
			t.Errorf("vmid %d survived", id)
		}
	}
	if _, ok := f.vms[other.id]; !ok {
		t.Error("an unrelated guest was removed")
	}
	if _, ok := f.vms[foreign.id]; !ok {
		t.Error("a VM without the backroom tag was removed")
	}
	// Gone, wrong name, unlabelled and malformed ids are all refused.
	if err := c.DeleteGuest(ctx, Guest{Name: "twin", ID: strconv.Itoa(first.id)}); !errors.Is(err, ErrNotFound) {
		t.Errorf("already gone = %v", err)
	}
	if err := c.DeleteGuest(ctx, Guest{Name: "other-name", ID: strconv.Itoa(other.id)}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a reused vmid with another name = %v", err)
	}
	if err := c.DeleteGuest(ctx, Guest{Name: "twin", ID: strconv.Itoa(foreign.id)}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unlabelled VM = %v", err)
	}
	for _, id := range []string{"", "abc", "0"} {
		if err := c.DeleteGuest(ctx, Guest{Name: "twin", ID: id}); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("id %q = %v, want a plain error", id, err)
		}
	}
}

// A busy node answers each control-plane call slowly. The calls of one Check
// add up to more than the limit of one call, which must not matter: each call
// has its own limit.
func TestProxmoxSlowControlPlane(t *testing.T) {
	const delay = 150 * time.Millisecond
	var served int
	var mu sync.Mutex
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		mu.Lock()
		served++
		mu.Unlock()
		switch {
		case strings.Contains(r.URL.Path, "/storage/"):
			_, _ = io.WriteString(w, `{"data":{"content":"images,import","type":"dir"}}`)
		default:
			_, _ = io.WriteString(w, `{"data":{}}`)
		}
	}))
	defer srv.Close()
	f := &fakePVE{srv: srv}
	c, err := newProxmox(pveProfile(f, nil), srcFor(f), withFastPoll(), withRequestTimeout(4*delay))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := c.Check(context.Background()); err != nil {
		t.Fatalf("Check on a slow node: %v", err)
	}
	mu.Lock()
	n := served
	mu.Unlock()
	if took := time.Since(start); took < 4*delay || n < 5 {
		t.Fatalf("Check took %v over %d calls; the test needs more total time than one call's limit (%v)", took, n, 4*delay)
	}

	// One call slower than its own limit still fails, with the deadline named.
	slow, err := newProxmox(pveProfile(f, nil), srcFor(f), withFastPoll(), withRequestTimeout(delay/3))
	if err != nil {
		t.Fatal(err)
	}
	if err := slow.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("a call over its limit: %v", err)
	}
}

// A create task that fails on the node says which step failed, carries the
// task's UPID and the tail of its log, and leaves no half-made guest.
func TestProxmoxCreateTaskFailureNamesStepUPIDAndLog(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	f.failOps["qmcreate"] = "ERROR: import failed: qemu-img: error while writing"
	f.termLog = []string{"importing disk 'scsi0'", "qemu-img: error while writing at byte 1048576: No space left on device", "TASK ERROR: import failed"}
	err := c.Create(context.Background(), testSpec(t, "failing"))
	if err == nil {
		t.Fatal("a failed create task was accepted")
	}
	for _, want := range []string{`create guest "failing"`, "vmid 100", "UPID:pve1:", ":qmcreate:", "import failed", "No space left on device"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if len(f.vms) != 0 {
		t.Errorf("a failed create left %d guest(s): %+v", len(f.vms), f.vms)
	}
}

// The cluster resource list may not show a new guest for a while; the guest is
// still found, through the node's own list, and Create succeeds.
func TestProxmoxCreateSurvivesLaggingResourceList(t *testing.T) {
	f := newFakePVE(t)
	f.hideNew = true
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "lagging")
	g, err := c.Get(context.Background(), "lagging")
	if err != nil || g.Labels.Owner != "ci" {
		t.Fatalf("Get after create = %+v, %v", g, err)
	}
}

// A guest that no listing ever shows is not left behind: Create removes it by
// the vmid it allocated and says why.
func TestProxmoxCreateGuestNeverListed(t *testing.T) {
	f := newFakePVE(t)
	f.unlistNew = true
	c, err := newProxmox(pveProfile(f, nil), srcFor(f), withFastPoll(), withVisibleWait(30*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	err = c.Create(context.Background(), testSpec(t, "ghost"))
	if err == nil {
		t.Fatal("an unlisted guest was accepted")
	}
	for _, want := range []string{`"ghost"`, "vmid 100", "VM.Audit", "/vms/100"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if len(f.vms) != 0 {
		t.Errorf("the unlisted guest was not removed by vmid: %+v", f.vms)
	}
}

// A resize that Proxmox accepts and then fails as a task reports the step, the
// UPID and the task log, and the half-made guest is removed by its vmid.
func TestProxmoxResizeTaskFailure(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	f.diskSize = "1G"
	f.failOps["qmresize"] = "ERROR: resize failed"
	f.termLog = []string{"TASK ERROR: lvresize: thin pool is full"}
	f.resizeTask = true
	err := c.Create(context.Background(), testSpec(t, "growfail"))
	if err == nil {
		t.Fatal("a failed resize task was accepted")
	}
	for _, want := range []string{"resize disk scsi0", `"growfail"`, "vmid 100", "UPID:pve1:", ":qmresize:", "thin pool is full"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if len(f.vms) != 0 {
		t.Errorf("guest left after a failed resize task: %+v", f.vms)
	}
}

// A VM whose imported disk is not under the key the driver resizes is an
// error naming the disks it has, not a silent skip, and nothing is left behind.
func TestProxmoxResizeWrongDiskKey(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	f.diskKeyOverride = "virtio0"
	err := c.Create(context.Background(), testSpec(t, "wrongkey"))
	if err == nil {
		t.Fatal("a missing disk key was accepted")
	}
	for _, want := range []string{`no disk "scsi0"`, "virtio0", "vmid 100"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if len(f.vms) != 0 {
		t.Errorf("guest left: %+v", f.vms)
	}
}

// An unreachable host fails within the dial timeout, not the much longer
// per-request limit that a slow but reachable node is allowed.
func TestProxmoxUnreachableHostFailsAtDialTimeout(t *testing.T) {
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(k, "")
	}
	f := newFakePVE(t)
	p := pveProfile(f, map[string]string{SetURL: "https://10.255.255.1:8006"})
	c, err := newProxmox(p, srcFor(f), withDialTimeout(200*time.Millisecond), withRequestTimeout(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := c.Check(context.Background()); err == nil {
		t.Fatal("Check on an unreachable host succeeded")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("unreachable host took %v; want about the 200ms dial timeout, not the 1m request timeout", took)
	}
}

// Diagnose prints the VM's config as Proxmox holds it, sorted and without
// anything that may be a secret, and the tail of the latest termproxy task log.
func TestProxmoxDiagnose(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	vm := f.add(&fakeVM{name: "diag", tags: "backroom", status: "running"})
	vm.cfg["serial0"] = "socket"
	vm.cfg["vga"] = "std"
	vm.cfg["cipassword"] = "hunter2-do-not-print"
	for i := range 30 {
		f.termLog = append(f.termLog, fmt.Sprintf("log line %02d", i))
	}
	got := c.Diagnose(context.Background(), "diag")
	if !strings.Contains(got, "no console relay") {
		t.Errorf("before any relay: %s", got)
	}
	c.lastTerm = "UPID:pve1:00000001:00000001:00000001:vncproxy:100:root@pam!bk:"
	got = c.Diagnose(context.Background(), "diag")
	for _, want := range []string{`vmid 100`, "state running", "serial0: socket", "vga: std", "log line 29", "log line 10", c.lastTerm} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnosis lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hunter2") || strings.Contains(got, testSecret) {
		t.Errorf("the diagnosis leaks a secret:\n%s", got)
	}
	if strings.Contains(got, "log line 09") {
		t.Errorf("more than the last 20 log lines:\n%s", got)
	}
}

// A node whose termproxy cannot authenticate an API token (no
// /access/vncticket endpoint) is refused before the disk is uploaded, by
// doctor's guest check and by Create, with the reason and what to do.
func TestProxmoxNodeWithoutTokenConsole(t *testing.T) {
	f := newFakePVE(t)
	f.noVncTicket = true
	c := newTestHost(t, f, nil)
	ctx := context.Background()
	err := c.CheckGuest(ctx, "linux", "amd64")
	if err == nil {
		t.Fatal("CheckGuest accepted a node that cannot give a token the console")
	}
	for _, want := range []string{"termproxy rejected the API token", "/access/vncticket", "never takes a password"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("CheckGuest error lacks %q: %v", want, err)
		}
	}
	uploads := f.uploads
	if err := c.Create(ctx, testSpec(t, "nope")); err == nil || !strings.Contains(err.Error(), "/access/vncticket") {
		t.Fatalf("Create = %v", err)
	}
	if f.uploads != uploads || len(f.vms) != 0 {
		t.Errorf("Create went on (uploads %d -> %d, guests %d)", uploads, f.uploads, len(f.vms))
	}
	// A node that has the endpoint is fine.
	f.noVncTicket = false
	if err := c.CheckGuest(ctx, "linux", "amd64"); err != nil {
		t.Errorf("CheckGuest on a node with the endpoint: %v", err)
	}
}

// When termproxy logs that it rejected the login, the error says why a token
// cannot open the console, even if the relay only went quiet.
func TestProxmoxTermproxyRejectsToken(t *testing.T) {
	f := newFakePVE(t)
	c := newTestHost(t, f, nil)
	mustCreate(t, c, "tok")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/termproxy") {
			reply(w, map[string]any{"port": 5900, "ticket": "PVEVNC:ticket+/=", "user": "someone-else", "upid": "UPID:pve1:00000001:00000001:00000001:vncproxy:100:root@pam!bk:"})
			return
		}
		f.serve(w, r)
	})
	_, err := c.DialAgent(context.Background(), "tok")
	if err == nil || !strings.Contains(err.Error(), "authentication request failed") || !strings.Contains(err.Error(), "termproxy rejected the API token") {
		t.Fatalf("DialAgent = %v", err)
	}
}
