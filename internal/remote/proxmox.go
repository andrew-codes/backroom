package remote

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Proxmox is a Host over the Proxmox VE API with token authentication.
//
// A guest is a QEMU VM tagged ManagedTag on one node. The guest agent is the
// guest's first UART, which the VM exposes as serial0 (a unix socket on the
// node); termproxy relays that socket over a websocket, so every image that
// runs the agent on ttyS0 works unchanged.
//
// Every endpoint, parameter and wire detail follows the PVE sources (decisions
// 0039 and 0040) and is exercised against a fake server (proxmox_test.go) that
// holds it to the same rules; the live test is the check on a real node.
type Proxmox struct {
	base          string
	wsBase        string
	auth          string
	node          string
	storage       string
	importStorage string
	// importWork is the file-based storage with images content PVE extracts
	// the disk from the OVA into (import-working-storage); empty means the
	// import storage itself, which is PVE's default.
	importWork  string
	bridge      string
	bios        string
	windowsDisk string
	windowsNIC  string
	hc          *http.Client

	// reqTimeout bounds one control-plane call (a GET, or a POST that returns a
	// task id). A node under load can take 15s or more to answer a storage
	// status, so it is generous. It does not apply to the disk upload, which
	// streams for as long as the disk takes, nor to waiting for a task, which
	// polls with a fresh call each round.
	reqTimeout time.Duration
	// dialTimeout bounds connecting to the host, so an unreachable host fails
	// fast even though a busy one may take reqTimeout to answer.
	dialTimeout time.Duration
	// visibleWait is how long Create waits for the new guest to be listed.
	visibleWait time.Duration
	// poll is the interval of task and state polling; keepalive the interval
	// of the termproxy ping.
	poll      time.Duration
	keepalive time.Duration
	// settle is how long the serial relay waits after the console banner
	// before it sends anything, and consoleWait how long the whole login may
	// take; dbg prints the relay's diagnostics when BACKROOM_REMOTE_DEBUG asks.
	settle      time.Duration
	consoleWait time.Duration
	dbg         *debugLog
	// termMu guards lastTerm, the UPID of the latest termproxy task, which
	// Diagnose reads the log of.
	termMu   sync.Mutex
	lastTerm string
	// vncHold and vncTypePause override the key hold and typing pace of the
	// display session when positive; tests shorten them.
	vncHold, vncTypePause time.Duration
}

var (
	_ Host         = (*Proxmox)(nil)
	_ GuestChecker = (*Proxmox)(nil)
	_ Diagnoser    = (*Proxmox)(nil)
)

type proxmoxOption func(*Proxmox)

func withFastPoll() proxmoxOption                      { return func(c *Proxmox) { c.poll = time.Millisecond } }
func withRequestTimeout(d time.Duration) proxmoxOption { return func(c *Proxmox) { c.reqTimeout = d } }
func withDialTimeout(d time.Duration) proxmoxOption    { return func(c *Proxmox) { c.dialTimeout = d } }
func withVisibleWait(d time.Duration) proxmoxOption    { return func(c *Proxmox) { c.visibleWait = d } }
func withKeepalive(d time.Duration) proxmoxOption      { return func(c *Proxmox) { c.keepalive = d } }
func withSettle(d time.Duration) proxmoxOption         { return func(c *Proxmox) { c.settle = d } }
func withDebug(w io.Writer) proxmoxOption {
	return func(c *Proxmox) { c.dbg = &debugLog{w: w} }
}

// DefaultRequestTimeout is how long one Proxmox control-plane call may take.
const DefaultRequestTimeout = 2 * time.Minute

// DefaultDialTimeout is how long connecting to the Proxmox host may take.
const DefaultDialTimeout = 10 * time.Second

// NewProxmox builds the host from a resolved profile. TLS is verified as the
// profile says (system roots, CA_FILE, FINGERPRINT, or the explicit INSECURE).
func NewProxmox(p Profile, src Source) (*Proxmox, error) { return newProxmox(p, src) }

func newProxmox(p Profile, src Source, opts ...proxmoxOption) (*Proxmox, error) {
	if p.Kind != KindProxmox {
		return nil, fmt.Errorf("proxmox host needs a %s profile, got %q", KindProxmox, p.Kind)
	}
	cfg, err := p.TLSConfig(src)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimRight(p.Get(SetURL), "/"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvName(KindProxmox, SetURL), err)
	}
	ws := *u
	ws.Scheme = "wss"
	if u.Scheme == "http" {
		ws.Scheme = "ws"
	}
	c := &Proxmox{
		base:          u.String() + "/api2/json",
		wsBase:        ws.String() + "/api2/json",
		auth:          "PVEAPIToken=" + p.Get(SetTokenID) + "=" + p.Get(SetTokenSecret),
		node:          p.Get(SetNode),
		storage:       p.Get(SetStorage),
		importStorage: p.Or(SetImportStorage, "local"),
		importWork:    p.Get(SetImportWorkingStorage),
		bridge:        p.Or(SetBridge, "vmbr0"),
		bios:          p.Or(SetBIOS, "seabios"),
		windowsDisk:   p.Or(SetWindowsDisk, DiskSATA),
		windowsNIC:    p.Or(SetWindowsNIC, NICE1000E),
		reqTimeout:    DefaultRequestTimeout,
		dialTimeout:   DefaultDialTimeout,
		visibleWait:   defaultVisibleWait,
		poll:          time.Second,
		keepalive:     30 * time.Second,
		settle:        400 * time.Millisecond,
		consoleWait:   30 * time.Second,
		dbg:           debugFromEnv(),
	}
	for _, o := range opts {
		o(c)
	}
	c.hc = &http.Client{Transport: &http.Transport{
		TLSClientConfig:       cfg,
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: c.dialTimeout}).DialContext,
		ExpectContinueTimeout: 3 * time.Second,
	}}
	return c, nil
}

// Kind implements Host.
func (*Proxmox) Kind() string { return KindProxmox }

// apiError is a non-2xx answer from the API.
type apiError struct {
	Status int
	Msg    string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("proxmox: HTTP %d: %s", e.Status, e.Msg)
}

func (e *apiError) notFound() bool {
	return e.Status == http.StatusNotFound || strings.Contains(e.Msg, "does not exist")
}

// raw runs one API call and returns the "data" member of the answer.
func (c *Proxmox) raw(ctx context.Context, method, path string, params url.Values) (json.RawMessage, error) {
	target := c.base + path
	var body io.Reader
	if len(params) > 0 {
		if method == http.MethodGet || method == http.MethodDelete {
			target += "?" + params.Encode()
		} else {
			body = strings.NewReader(params.Encode())
		}
	}
	ctx, cancel := context.WithTimeout(ctx, c.reqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return c.send(req)
}

func (c *Proxmox) send(req *http.Request) (json.RawMessage, error) {
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("proxmox %s %s: %w", req.Method, req.URL.Path, c.tlsHint(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &apiError{Status: resp.StatusCode, Msg: apiMessage(resp, data)}
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("proxmox %s %s: not a PVE answer: %w", req.Method, req.URL.Path, err)
	}
	return env.Data, nil
}

// apiMessage is the best short description of an error answer: PVE puts it in
// the JSON "message" member or in the status line.
func apiMessage(resp *http.Response, body []byte) string {
	var e struct {
		Message string            `json:"message"`
		Errors  map[string]string `json:"errors"`
	}
	if json.Unmarshal(body, &e) == nil && (e.Message != "" || len(e.Errors) > 0) {
		// A rejected parameter answers "Parameter verification failed." and
		// puts the reason in errors, keyed by the parameter.
		msg := strings.TrimSpace(e.Message)
		keys := make([]string, 0, len(e.Errors))
		for k := range e.Errors {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			msg += fmt.Sprintf(" %s: %s;", k, strings.TrimSpace(e.Errors[k]))
		}
		return strings.TrimSpace(strings.TrimSuffix(msg, ";"))
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return "unauthorized: check the token id and secret, and that the token has the privileges backroom needs"
	}
	if s := strings.TrimSpace(string(body)); s != "" && len(s) < 300 {
		return s
	}
	return resp.Status
}

// tlsHint explains a certificate failure with the settings that fix it.
func (c *Proxmox) tlsHint(err error) error {
	var cv *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	if errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &hn) || strings.Contains(err.Error(), "does not match the pinned") {
		return fmt.Errorf("%w (the server certificate did not verify: set %s to the CA that signed it or %s to its SHA-256 fingerprint)",
			err, EnvName(KindProxmox, SetCAFile), EnvName(KindProxmox, SetFingerprint))
	}
	return err
}

func (c *Proxmox) get(ctx context.Context, path string, params url.Values, out any) error {
	data, err := c.raw(ctx, http.MethodGet, path, params)
	if err != nil {
		return err
	}
	if out == nil || len(data) == 0 || string(data) == "null" {
		return nil
	}
	return json.Unmarshal(data, out)
}

func esc(s string) string { return url.PathEscape(s) }

func (c *Proxmox) nodePath(rest string) string { return "/nodes/" + esc(c.node) + rest }

// Check implements Host.
func (c *Proxmox) Check(ctx context.Context) error {
	if err := c.get(ctx, "/version", nil, nil); err != nil {
		return err
	}
	if err := c.get(ctx, c.nodePath("/status"), nil, nil); err != nil {
		return fmt.Errorf("node %q: %w", c.node, err)
	}
	work := c.importStorage
	workSetting := SetImportStorage
	if c.importWork != "" {
		work, workSetting = c.importWork, SetImportWorkingStorage
	}
	for _, s := range []struct {
		name, content, role, setting string
		fileBased                    bool
	}{
		{c.storage, "images", "disk storage", SetStorage, false},
		{c.importStorage, "import", "import storage", SetImportStorage, false},
		// PVE extracts the disk out of the OVA into this storage before it
		// imports it, so it must be file based and hold disk images.
		{work, "images", "import working storage", workSetting, true},
	} {
		var st struct {
			Content string `json:"content"`
			Type    string `json:"type"`
		}
		if err := c.get(ctx, c.nodePath("/storage/"+esc(s.name)+"/status"), nil, &st); err != nil {
			return fmt.Errorf("%s %q: %w", s.role, s.name, err)
		}
		if !hasItem(st.Content, s.content) {
			hint := ""
			if s.fileBased {
				hint = fmt.Sprintf(" (PVE extracts the OVA's disk into it: enable Disk image on storage %q, or set %s to another file based storage that allows it)", s.name, EnvName(KindProxmox, SetImportWorkingStorage))
			}
			return fmt.Errorf("%s %q does not allow content type %q: enable it under Datacenter > Storage, or point %s at a storage that does%s",
				s.role, s.name, s.content, EnvName(KindProxmox, s.setting), hint)
		}
		if s.fileBased && st.Type != "" && !fileStorageTypes[st.Type] {
			return fmt.Errorf("%s %q is a %s storage, not a file based one: PVE extracts the OVA's disk into a directory, so set %s to a dir, nfs, cifs, glusterfs or cephfs storage that allows disk images",
				s.role, s.name, st.Type, EnvName(KindProxmox, SetImportWorkingStorage))
		}
	}
	return nil
}

// fileStorageTypes are the PVE storage types with a path, which an OVA import
// can extract into.
var fileStorageTypes = map[string]bool{"dir": true, "nfs": true, "cifs": true, "glusterfs": true, "cephfs": true}

// CheckGuest implements GuestChecker. Proxmox VE runs amd64 guests only; a
// Windows guest needs the q35 machine type, and the storage for its EFI and TPM
// state disks, which Check already proved allows disk images.
func (c *Proxmox) CheckGuest(ctx context.Context, guestOS, arch string) error {
	if arch == ArchARM64 {
		return fmt.Errorf("%w: Proxmox VE runs amd64 guests; run arm64 guests on a libvirt host", ErrUnsupported)
	}
	if err := c.checkTokenConsole(ctx); err != nil {
		return err
	}
	if guestOS != OSWindows {
		return nil
	}
	var machines []struct {
		ID string `json:"id"`
	}
	if err := c.get(ctx, c.nodePath("/capabilities/qemu/machines"), nil, &machines); err != nil {
		return fmt.Errorf("list machine types of node %q: %w", c.node, err)
	}
	for _, m := range machines {
		if strings.HasPrefix(m.ID, "q35") || strings.Contains(m.ID, "-q35-") {
			return nil
		}
	}
	return fmt.Errorf("node %q offers no q35 machine type, which a Windows 11 guest (UEFI, TPM 2.0) needs", c.node)
}

func hasItem(csv, want string) bool {
	for _, it := range strings.Split(csv, ",") {
		if strings.TrimSpace(it) == want {
			return true
		}
	}
	return false
}

// resource is one VM of GET /cluster/resources.
type resource struct {
	VMID     int    `json:"vmid"`
	Name     string `json:"name"`
	Node     string `json:"node"`
	Status   string `json:"status"`
	Tags     string `json:"tags"`
	Template int    `json:"template"`
}

func splitTags(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == ' ' })
}

func (r resource) guest() (Guest, bool) {
	labels, managed := ParseTags(splitTags(r.Tags))
	if !managed || r.Template != 0 {
		return Guest{}, false
	}
	return Guest{Name: r.Name, ID: strconv.Itoa(r.VMID), State: pveState(r.Status), Labels: labels}, true
}

func pveState(s string) State {
	switch s {
	case "running":
		return StateRunning
	case "stopped":
		return StateStopped
	}
	return StateUnknown
}

// managed lists the backroom VMs of the configured node.
func (c *Proxmox) managed(ctx context.Context) ([]resource, error) {
	var all []resource
	if err := c.get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &all); err != nil {
		return nil, err
	}
	var out []resource
	for _, r := range all {
		if r.Node != c.node {
			continue
		}
		if r.Name == "" || r.Status == "" || r.Status == "unknown" {
			// Tags come from the VM config at once, but the name, status and
			// template flag come from the node's statistics daemon, which
			// publishes a new or changed VM only on its next round (about every
			// ten seconds). Until then a guest this call just made has no name
			// there, so it would look absent and a duplicate could be made.
			if _, managed := ParseTags(splitTags(r.Tags)); !managed {
				continue
			}
			filled, err := c.fillResource(ctx, r)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					continue // destroyed since the listing
				}
				return nil, err
			}
			r = filled
		}
		if _, ok := r.guest(); ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// fillResource completes a resource the statistics daemon has not published yet
// from the VM's own config and status, which are always current.
func (c *Proxmox) fillResource(ctx context.Context, r resource) (resource, error) {
	var cfg struct {
		Name     string          `json:"name"`
		Template json.RawMessage `json:"template"`
	}
	if err := c.get(ctx, c.vmPath(r.VMID, "/config"), nil, &cfg); err != nil {
		return r, vmErr(err, strconv.Itoa(r.VMID))
	}
	r.Name = cfg.Name
	r.Template = 0
	if t := strings.Trim(string(cfg.Template), `"`); t != "" && t != "0" && t != "null" {
		r.Template = 1
	}
	st, err := c.state(ctx, r.VMID, r.Name)
	if err != nil {
		return r, err
	}
	switch st {
	case StateRunning:
		r.Status = "running"
	case StateStopped:
		r.Status = "stopped"
	}
	return r, nil
}

func (c *Proxmox) find(ctx context.Context, name string) (resource, error) {
	rs, err := c.managed(ctx)
	if err != nil {
		return resource{}, err
	}
	var found []resource
	for _, r := range rs {
		if r.Name == name {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		found = c.findOnNode(ctx, name)
	}
	switch len(found) {
	case 0:
		return resource{}, fmt.Errorf("%w: %q", ErrNotFound, name)
	case 1:
		return found[0], nil
	}
	return resource{}, fmt.Errorf("%d guests are named %q on this host (a concurrent create raced); refusing to pick one, remove the extra by hand", len(found), name)
}

// findOnNode looks a guest up in the node's own VM list, which is read from the
// VM configs and live state rather than from the cluster resource list, so it
// shows a guest the resource list has not caught up with. It is best effort: a
// failed call finds nothing.
func (c *Proxmox) findOnNode(ctx context.Context, name string) []resource {
	var vms []struct {
		VMID     int    `json:"vmid"`
		Name     string `json:"name"`
		Status   string `json:"status"`
		Tags     string `json:"tags"`
		Template int    `json:"template"`
	}
	if err := c.get(ctx, c.nodePath("/qemu"), nil, &vms); err != nil {
		return nil
	}
	var out []resource
	for _, v := range vms {
		r := resource{VMID: v.VMID, Name: v.Name, Node: c.node, Status: v.Status, Tags: v.Tags, Template: v.Template}
		if _, ok := r.guest(); ok && r.Name == name {
			out = append(out, r)
		}
	}
	return out
}

func (c *Proxmox) vmPath(vmid int, rest string) string {
	return c.nodePath("/qemu/" + strconv.Itoa(vmid) + rest)
}

// vmErr turns an API "does not exist" on a guest call into ErrNotFound.
func vmErr(err error, name string) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.notFound() {
		return fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	return err
}

// task waits for the UPID in data, or returns at once when data is not one.
func (c *Proxmox) task(ctx context.Context, data json.RawMessage) error {
	var upid string
	if json.Unmarshal(data, &upid) != nil || !strings.HasPrefix(upid, "UPID:") {
		return nil
	}
	return c.waitTask(ctx, upid)
}

func (c *Proxmox) waitTask(ctx context.Context, upid string) error {
	for {
		var st struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := c.get(ctx, c.nodePath("/tasks/"+esc(upid)+"/status"), nil, &st); err != nil {
			return fmt.Errorf("task %s: %w", upid, err)
		}
		if st.Status == "stopped" {
			// "WARNINGS: n" is a task that did its work and logged n warnings.
			if st.ExitStatus != "OK" && !strings.HasPrefix(st.ExitStatus, "WARNINGS") {
				err := fmt.Errorf("proxmox task %s failed: %s", upid, st.ExitStatus)
				if tail := c.taskLog(ctx, upid); tail != "" {
					err = fmt.Errorf("%w (task log: %s)", err, tail)
				}
				return err
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.poll):
		}
	}
}

// do runs a call that returns a task and waits for it.
func (c *Proxmox) do(ctx context.Context, method, path string, params url.Values) error {
	data, err := c.raw(ctx, method, path, params)
	if err != nil {
		return err
	}
	return c.task(ctx, data)
}

func (c *Proxmox) nextID(ctx context.Context) (int, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/cluster/nextid", nil, &raw); err != nil {
		return 0, err
	}
	id, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil {
		return 0, fmt.Errorf("proxmox: next vmid %s is not a number", raw)
	}
	return id, nil
}

// importOVA describes the OVA that carries the image's disk to the import
// storage. PVE 8.3 takes only `.ova` files for an import upload (see
// proxmox_ova.go), so the disk goes up wrapped in one, keyed by content so a
// second guest from the same image reuses the upload.
func importOVA(spec CreateSpec) (*ova, error) {
	ext := spec.DiskFormat
	if ext != "qcow2" && ext != "raw" {
		return nil, fmt.Errorf("proxmox imports qcow2 or raw disks, not %q", spec.DiskFormat)
	}
	if len(spec.DiskSHA256) < 16 {
		return nil, errors.New("proxmox: the image disk needs a sha256 to key its upload")
	}
	return newOVA(spec.Disk, "backroom-"+spec.DiskSHA256[:16], ext)
}

func (c *Proxmox) ensureImported(ctx context.Context, o *ova) error {
	var items []struct {
		VolID string `json:"volid"`
	}
	if err := c.get(ctx, c.nodePath("/storage/"+esc(c.importStorage)+"/content"), url.Values{"content": {"import"}}, &items); err != nil {
		return fmt.Errorf("list import storage %q: %w", c.importStorage, err)
	}
	want := o.volume(c.importStorage)
	for _, it := range items {
		if it.VolID == want {
			return nil
		}
	}
	return c.upload(ctx, o)
}

// upload sends the OVA to the import storage. The request carries
// Expect: 100-continue so a rejection (bad name, no permission, storage
// without import content) comes back as the server's own message before the
// disk is streamed, instead of a broken pipe halfway through it.
func (c *Proxmox) upload(ctx context.Context, o *ova) error {
	body, contentType, length, err := o.uploadBody()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+c.nodePath("/storage/"+esc(c.importStorage)+"/upload"), body)
	if err != nil {
		_ = body.Close()
		return err
	}
	req.ContentLength = length
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Expect", "100-continue")
	data, err := c.send(req)
	_ = body.Close()
	if err != nil {
		if cutOff(err) {
			err = fmt.Errorf("%w (the node closed the connection while the disk was being sent, which is how pveproxy refuses an upload before reading it: "+
				"read the real reason in /var/log/pveproxy/access.log on the node, and check that storage %q lists the import content type, "+
				"that the token may write to it (Datastore.AllocateTemplate) and that %s is allowed)", err, c.importStorage, o.file)
		}
		return fmt.Errorf("upload %s to storage %q: %w", o.file, c.importStorage, err)
	}
	return c.task(ctx, data)
}

// cutOff reports a connection the peer closed or reset while we were writing.
func cutOff(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(err.Error(), "broken pipe") || strings.Contains(err.Error(), "connection reset")
}

// Create implements Host.
func (c *Proxmox) Create(ctx context.Context, spec CreateSpec) error {
	if spec.Kernel != "" {
		return c.KernelBoot()
	}
	if _, err := c.find(ctx, spec.Name); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, spec.Name)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	if spec.ARM64() {
		return fmt.Errorf("%w: Proxmox VE runs amd64 guests; run arm64 guests on a libvirt host (BACKROOM_LIBVIRT_URI)", ErrUnsupported)
	}
	o, err := importOVA(spec)
	if err != nil {
		return err
	}
	// Fail before the disk is uploaded when the node cannot give the token the
	// serial console the agent is reached through.
	if err := c.checkTokenConsole(ctx); err != nil {
		return err
	}
	if err := c.ensureImported(ctx, o); err != nil {
		return err
	}
	vmid, err := c.nextID(ctx)
	if err != nil {
		return err
	}
	claim := newClaim()
	params := c.createParams(spec, vmid, o)
	params.Set("description", claim)
	if err := c.do(ctx, http.MethodPost, c.nodePath("/qemu"), params); err != nil {
		c.cleanup(vmid, claim)
		return fmt.Errorf("create guest %q (vmid %d): %w", spec.Name, vmid, err)
	}
	if err := c.growDisk(ctx, vmid, c.diskKey(spec), spec.DiskBytes); err != nil {
		c.cleanup(vmid, claim)
		return fmt.Errorf("resize disk %s of %q to %d bytes (vmid %d): %w", c.diskKey(spec), spec.Name, spec.DiskBytes, vmid, err)
	}
	if err := c.awaitVisible(ctx, spec.Name, vmid); err != nil {
		c.cleanup(vmid, claim)
		return err
	}
	return nil
}

// defaultVisibleWait is how long Create waits for a new guest to show up in
// the listings the other commands find it by.
const defaultVisibleWait = 30 * time.Second

// awaitVisible waits until the guest vmid is found by name, as every later
// command finds it. Proxmox publishes a new guest to its listings with a delay,
// so it retries with a short backoff; when the guest never shows, the error
// says whether it exists at all.
func (c *Proxmox) awaitVisible(ctx context.Context, name string, vmid int) error {
	deadline := time.Now().Add(c.visibleWait)
	wait := c.poll
	for {
		r, err := c.find(ctx, name)
		if err == nil {
			if r.VMID != vmid {
				return fmt.Errorf("created guest %q as vmid %d, but a guest of that name is vmid %d", name, vmid, r.VMID)
			}
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("look up the new guest %q (vmid %d): %w", name, vmid, err)
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Second)
	}
	var cfg map[string]any
	if err := c.get(ctx, c.vmPath(vmid, "/config"), nil, &cfg); err != nil {
		return fmt.Errorf("create guest %q: the create task finished but vmid %d cannot be read (%w); the guest was not created or the token has no VM.Audit on /vms/%d", name, vmid, err, vmid)
	}
	return fmt.Errorf("create guest %q: vmid %d exists but is not listed with the backroom tags under node %q within %s: the token needs VM.Audit on /vms/%d, and the guest must keep its %q tag (its tags now: %q)", name, vmid, c.node, c.visibleWait, vmid, ManagedTag, cfg["tags"])
}

// diskKey is the config key of the guest's boot disk: scsi0 for a Linux guest,
// and for a Windows guest the bus the settings pick (SATA unless the image has
// a driver for more).
func (c *Proxmox) diskKey(spec CreateSpec) string {
	if !spec.Windows() {
		return "scsi0"
	}
	switch c.windowsDisk {
	case DiskSCSI:
		return "scsi0"
	case DiskVirtio:
		return "virtio0"
	}
	return "sata0"
}

func (c *Proxmox) createParams(spec CreateSpec, vmid int, o *ova) url.Values {
	key := c.diskKey(spec)
	v := url.Values{
		"vmid":    {strconv.Itoa(vmid)},
		"name":    {spec.Name},
		"memory":  {strconv.FormatUint(spec.MemoryMiB, 10)},
		"cores":   {strconv.Itoa(spec.CPUs)},
		"sockets": {"1"},
		"ostype":  {"l26"},
		key:       {c.storage + ":0,import-from=" + o.diskVolume(c.importStorage)},
		"boot":    {"order=" + key},
		"serial0": {"socket"},
		"vga":     {"std"},
		"agent":   {"0"},
		"onboot":  {"0"},
		"tags":    {strings.Join(spec.Labels.Tags(), ";")},
	}
	if c.importWork != "" {
		v.Set("import-working-storage", c.importWork)
	}
	nic := "virtio"
	if spec.Windows() {
		// Windows 11 needs UEFI, a TPM 2.0 and a CPU level it accepts. The
		// agent talks over serial0, which Windows sees as COM1. The virtual
		// disk and NIC models are the ones the image has drivers for.
		v.Set("ostype", "win11")
		// Windows reads the hardware clock as the local time of its own zone,
		// UTC in backroom's images, and Proxmox gives win11 the host's local time.
		v.Set("localtime", "0")
		v.Set("machine", "q35")
		v.Set("cpu", "x86-64-v2-AES")
		v.Set("bios", "ovmf")
		v.Set("efidisk0", c.storage+":1,efitype=4m,pre-enrolled-keys=1")
		v.Set("tpmstate0", c.storage+":1,version=v2.0")
		nic = c.windowsNIC
	} else if c.bios == "ovmf" {
		v.Set("bios", "ovmf")
		v.Set("efidisk0", c.storage+":1,efitype=4m,pre-enrolled-keys=0")
	}
	if key == "scsi0" {
		v.Set("scsihw", "virtio-scsi-single")
	}
	if spec.Network {
		v.Set("net0", nic+",bridge="+c.bridge)
	}
	return v
}

// newClaim is a random marker written into the description of a guest this
// call creates. nextid does not reserve a vmid, so two runs can race for one;
// the marker is how cleanup tells its own half-made guest from the winner's.
func newClaim() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "backroom-claim:" + hex.EncodeToString(b[:])
}

// cleanup removes a half-created guest, but only one that still carries claim.
// It runs on a detached context so a cancelled create still cleans up, and its
// own failure is only best effort.
func (c *Proxmox) cleanup(vmid int, claim string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var cfg map[string]any
	if err := c.get(ctx, c.vmPath(vmid, "/config"), nil, &cfg); err != nil {
		return
	}
	if got, _ := cfg["description"].(string); strings.TrimSpace(got) != claim {
		return
	}
	_ = c.do(ctx, http.MethodDelete, c.vmPath(vmid, ""), url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"1"}})
}

var sizeRe = regexp.MustCompile(`(?:^|,)size=(\d+)([KMGT]?)`)

// diskSize reads the size of the disk key from the VM config; 0 when unknown.
func (c *Proxmox) diskSize(ctx context.Context, vmid int, key string) (uint64, error) {
	var cfg map[string]any
	if err := c.get(ctx, c.vmPath(vmid, "/config"), nil, &cfg); err != nil {
		return 0, err
	}
	s, _ := cfg[key].(string)
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, nil
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	switch m[2] {
	case "K":
		n <<= 10
	case "M":
		n <<= 20
	case "G":
		n <<= 30
	case "T":
		n <<= 40
	}
	return n, nil
}

// requireDisk fails when the VM config has no disk under key, naming the disks
// it does have, so a resize never silently skips (or aims at) the wrong one.
func (c *Proxmox) requireDisk(ctx context.Context, vmid int, key string) error {
	var cfg map[string]any
	if err := c.get(ctx, c.vmPath(vmid, "/config"), nil, &cfg); err != nil {
		return err
	}
	if _, ok := cfg[key].(string); ok {
		return nil
	}
	var have []string
	for k, v := range cfg {
		if str, ok := v.(string); ok && diskKeyRe.MatchString(k) && !strings.Contains(str, "media=cdrom") {
			have = append(have, k)
		}
	}
	sort.Strings(have)
	return fmt.Errorf("vmid %d has no disk %q after the import (its disks: %s)", vmid, key, strings.Join(have, ", "))
}

var diskKeyRe = regexp.MustCompile(`^(scsi|sata|virtio|ide)\d+$`)

// growDisk resizes the disk key to want bytes when that is larger than it is
// now. A disk whose size the config does not state is left as imported.
func (c *Proxmox) growDisk(ctx context.Context, vmid int, key string, want uint64) error {
	if want == 0 {
		return nil
	}
	if err := c.requireDisk(ctx, vmid, key); err != nil {
		return err
	}
	cur, err := c.diskSize(ctx, vmid, key)
	if err != nil || cur == 0 || want <= cur {
		return err
	}
	return c.do(ctx, http.MethodPut, c.vmPath(vmid, "/resize"), url.Values{"disk": {key}, "size": {strconv.FormatUint(want, 10)}})
}

// Start implements Host.
func (c *Proxmox) Start(ctx context.Context, name string) error {
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	return vmErr(c.do(ctx, http.MethodPost, c.vmPath(r.VMID, "/status/start"), nil), name)
}

// Stop implements Host.
func (c *Proxmox) Stop(ctx context.Context, name string) error {
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	return c.stopVM(ctx, r, name)
}

func (c *Proxmox) stopVM(ctx context.Context, r resource, name string) error {
	if st, err := c.state(ctx, r.VMID, name); err != nil || st == StateStopped {
		return err
	}
	return vmErr(c.do(ctx, http.MethodPost, c.vmPath(r.VMID, "/status/stop"), nil), name)
}

// Shutdown implements Host.
func (c *Proxmox) Shutdown(ctx context.Context, name string, grace time.Duration) error {
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	if st, err := c.state(ctx, r.VMID, name); err != nil || st == StateStopped {
		return err
	}
	secs := max(int(grace.Seconds()), 1)
	return vmErr(c.do(ctx, http.MethodPost, c.vmPath(r.VMID, "/status/shutdown"),
		url.Values{"timeout": {strconv.Itoa(secs)}, "forceStop": {"1"}}), name)
}

func (c *Proxmox) state(ctx context.Context, vmid int, name string) (State, error) {
	var st struct {
		Status string `json:"status"`
	}
	if err := c.get(ctx, c.vmPath(vmid, "/status/current"), nil, &st); err != nil {
		return StateUnknown, vmErr(err, name)
	}
	return pveState(st.Status), nil
}

// Delete implements Host.
func (c *Proxmox) Delete(ctx context.Context, name string) error {
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	return c.destroy(ctx, r)
}

// destroy stops the VM and removes it with every disk it owns.
func (c *Proxmox) destroy(ctx context.Context, r resource) error {
	if err := c.stopVM(ctx, r, r.Name); err != nil {
		return fmt.Errorf("stop %q (vmid %d) before deleting it: %w", r.Name, r.VMID, err)
	}
	if err := c.do(ctx, http.MethodDelete, c.vmPath(r.VMID, ""),
		url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"1"}}); err != nil {
		return fmt.Errorf("delete %q (vmid %d): %w", r.Name, r.VMID, vmErr(err, r.Name))
	}
	return nil
}

// DeleteGuest implements Host. It addresses the VM by vmid, so it works when
// several guests share a name, which find refuses. The vmid is looked up among
// the backroom-labelled VMs of the node first, and the name must still match,
// so a vmid that was reused for another guest since the listing is not touched.
func (c *Proxmox) DeleteGuest(ctx context.Context, g Guest) error {
	vmid, err := strconv.Atoi(g.ID)
	if err != nil || vmid <= 0 {
		return fmt.Errorf("proxmox guest %q has no usable vmid %q", g.Name, g.ID)
	}
	rs, err := c.managed(ctx)
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.VMID == vmid && r.Name == g.Name {
			return c.destroy(ctx, r)
		}
	}
	return fmt.Errorf("%w: %q (vmid %d)", ErrNotFound, g.Name, vmid)
}

// Get implements Host.
func (c *Proxmox) Get(ctx context.Context, name string) (Guest, error) {
	r, err := c.find(ctx, name)
	if err != nil {
		return Guest{}, err
	}
	g, _ := r.guest()
	if g.State, err = c.state(ctx, r.VMID, name); err != nil {
		return Guest{}, err
	}
	return g, nil
}

// List implements Host.
func (c *Proxmox) List(ctx context.Context) ([]Guest, error) {
	rs, err := c.managed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Guest, 0, len(rs))
	for _, r := range rs {
		g, _ := r.guest()
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

var snapNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

func checkSnapName(snap string) error {
	if !snapNameRe.MatchString(snap) || snap == "current" {
		return fmt.Errorf("proxmox snapshot name %q must start with a letter and use only letters, digits, _ and -", snap)
	}
	return nil
}

// Snapshot implements Host.
func (c *Proxmox) Snapshot(ctx context.Context, name, snap string) error {
	if err := checkSnapName(snap); err != nil {
		return err
	}
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	existing, err := c.snapshots(ctx, r.VMID, name)
	if err != nil {
		return err
	}
	for _, s := range existing {
		if s.Name == snap {
			return fmt.Errorf("%w: %q", ErrSnapshotExists, snap)
		}
	}
	return vmErr(c.do(ctx, http.MethodPost, c.vmPath(r.VMID, "/snapshot"),
		url.Values{"snapname": {snap}, "vmstate": {"0"}}), name)
}

func (c *Proxmox) snapshots(ctx context.Context, vmid int, name string) ([]Snapshot, error) {
	var raw []struct {
		Name     string `json:"name"`
		SnapTime int64  `json:"snaptime"`
	}
	if err := c.get(ctx, c.vmPath(vmid, "/snapshot"), nil, &raw); err != nil {
		return nil, vmErr(err, name)
	}
	var out []Snapshot
	for _, s := range raw {
		if s.Name == "current" {
			continue
		}
		sn := Snapshot{Name: s.Name}
		if s.SnapTime > 0 {
			sn.Created = time.Unix(s.SnapTime, 0).UTC()
		}
		out = append(out, sn)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

// Snapshots implements Host.
func (c *Proxmox) Snapshots(ctx context.Context, name string) ([]Snapshot, error) {
	r, err := c.find(ctx, name)
	if err != nil {
		return nil, err
	}
	return c.snapshots(ctx, r.VMID, name)
}

func (c *Proxmox) hasSnapshot(ctx context.Context, r resource, name, snap string) error {
	all, err := c.snapshots(ctx, r.VMID, name)
	if err != nil {
		return err
	}
	for _, s := range all {
		if s.Name == snap {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrSnapshotNotFound, snap)
}

// Restore implements Host.
func (c *Proxmox) Restore(ctx context.Context, name, snap string) error {
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	if err := c.hasSnapshot(ctx, r, name, snap); err != nil {
		return err
	}
	return vmErr(c.do(ctx, http.MethodPost, c.vmPath(r.VMID, "/snapshot/"+esc(snap)+"/rollback"), nil), name)
}

// DeleteSnapshot implements Host.
func (c *Proxmox) DeleteSnapshot(ctx context.Context, name, snap string) error {
	r, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	if err := c.hasSnapshot(ctx, r, name, snap); err != nil {
		return err
	}
	return vmErr(c.do(ctx, http.MethodDelete, c.vmPath(r.VMID, "/snapshot/"+esc(snap)), nil), name)
}

// Clone implements Host. It makes a full clone: a copy that is copy-on-write
// only where the storage is.
func (c *Proxmox) Clone(ctx context.Context, name, newName string, labels Labels) error {
	src, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	if _, err := c.find(ctx, newName); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, newName)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	id, err := c.nextID(ctx)
	if err != nil {
		return err
	}
	claim := newClaim()
	if err := c.do(ctx, http.MethodPost, c.vmPath(src.VMID, "/clone"),
		url.Values{"newid": {strconv.Itoa(id)}, "name": {newName}, "full": {"1"}, "description": {claim}}); err != nil {
		c.cleanup(id, claim)
		return fmt.Errorf("clone %q: %w", name, vmErr(err, name))
	}
	// The clone carries the source's tags; replace them with the new labels.
	if err := c.do(ctx, http.MethodPut, c.vmPath(id, "/config"),
		url.Values{"tags": {strings.Join(labels.Tags(), ";")}}); err != nil {
		c.cleanup(id, claim)
		return fmt.Errorf("label clone %q: %w", newName, err)
	}
	// The clone must carry the name asked for; PVE names it from the request,
	// and a clone that kept the source's name would be two guests one name
	// refuses to address.
	var cfg struct {
		Name string `json:"name"`
	}
	if err := c.get(ctx, c.vmPath(id, "/config"), nil, &cfg); err != nil {
		c.cleanup(id, claim)
		return fmt.Errorf("read back clone %q: %w", newName, err)
	}
	if cfg.Name != newName {
		c.cleanup(id, claim)
		return fmt.Errorf("clone %q came out named %q (vmid %d): Proxmox did not apply the requested name", newName, cfg.Name, id)
	}
	return nil
}

// ProxmoxKernelBootReason is why a bare kernel cannot boot on Proxmox, and what
// to use instead. The doctor shows it too.
const ProxmoxKernelBootReason = "Proxmox boots a bare kernel only through the VM option `args` (-kernel, -initrd, -append), and Proxmox lets only a root@pam login set `args`, never an API token; " +
	"use a disk image instead (make linux-amd64-disk-image builds one)"

// KernelBoot implements KernelBooter: it never can.
func (*Proxmox) KernelBoot() error {
	return fmt.Errorf("proxmox cannot boot a bare kernel and initramfs: %s: %w", ProxmoxKernelBootReason, ErrUnsupported)
}

// secretKeys are VM options that can hold a secret; Diagnose leaves them out.
var secretKeys = regexp.MustCompile(`(?i)pass|secret|key|token|sshkeys`)

// Diagnose implements Diagnoser: the VM's configuration as Proxmox sees it
// (what `qm config` prints), its state, and the last 20 lines of the log of the
// latest termproxy task, which says why a console relay did not come up.
func (c *Proxmox) Diagnose(ctx context.Context, name string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	r, err := c.find(ctx, name)
	if err != nil {
		return fmt.Sprintf("proxmox: cannot find %q to describe it: %v", name, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "proxmox guest %q, vmid %d on node %q", name, r.VMID, c.node)
	if st, err := c.state(ctx, r.VMID, name); err == nil {
		fmt.Fprintf(&b, ", state %s", st)
	}
	b.WriteString("\nvm config as Proxmox sees it:\n")
	var cfg map[string]any
	if err := c.get(ctx, c.vmPath(r.VMID, "/config"), nil, &cfg); err != nil {
		fmt.Fprintf(&b, "  (cannot read it: %v)\n", err)
	} else {
		keys := make([]string, 0, len(cfg))
		for k := range cfg {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if secretKeys.MatchString(k) {
				continue
			}
			fmt.Fprintf(&b, "  %s: %v\n", k, cfg[k])
		}
	}
	c.termMu.Lock()
	upid := c.lastTerm
	c.termMu.Unlock()
	if upid == "" {
		b.WriteString("no console relay (termproxy) was started\n")
	} else if tail := c.taskLogTail(ctx, upid, 20); tail == "" {
		fmt.Fprintf(&b, "termproxy task %s: no log lines\n", upid)
	} else {
		fmt.Fprintf(&b, "termproxy task %s, last log lines:\n  %s\n", upid, strings.ReplaceAll(tail, "; ", "\n  "))
	}
	return strings.TrimRight(b.String(), "\n")
}
