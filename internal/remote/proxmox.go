package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Proxmox is a Host over the Proxmox VE API with token authentication.
//
// A guest is a QEMU VM tagged ManagedTag on one node. The guest agent is the
// guest's first UART, which the VM exposes as serial0 (a unix socket on the
// node); termproxy relays that socket over a websocket, so every image that
// runs the agent on ttyS0 works unchanged.
//
// Unverified against a real host: every endpoint, parameter and wire detail
// below follows the PVE 8 API documentation and was exercised only against a
// fake server (proxmox_test.go).
type Proxmox struct {
	base          string
	wsBase        string
	auth          string
	node          string
	storage       string
	importStorage string
	bridge        string
	bios          string
	windowsDisk   string
	windowsNIC    string
	hc            *http.Client

	// poll is the interval of task and state polling; keepalive the interval
	// of the termproxy ping.
	poll      time.Duration
	keepalive time.Duration
	// vncHold and vncTypePause override the key hold and typing pace of the
	// display session when positive; tests shorten them.
	vncHold, vncTypePause time.Duration
}

var (
	_ Host         = (*Proxmox)(nil)
	_ GuestChecker = (*Proxmox)(nil)
)

type proxmoxOption func(*Proxmox)

func withFastPoll() proxmoxOption                 { return func(c *Proxmox) { c.poll = time.Millisecond } }
func withKeepalive(d time.Duration) proxmoxOption { return func(c *Proxmox) { c.keepalive = d } }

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
		bridge:        p.Or(SetBridge, "vmbr0"),
		bios:          p.Or(SetBIOS, "seabios"),
		windowsDisk:   p.Or(SetWindowsDisk, DiskSATA),
		windowsNIC:    p.Or(SetWindowsNIC, NICE1000E),
		hc:            &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, Proxy: http.ProxyFromEnvironment}},
		poll:          time.Second,
		keepalive:     30 * time.Second,
	}
	for _, o := range opts {
		o(c)
	}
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
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil && e.Message != "" {
		return strings.TrimSpace(e.Message)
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
	for _, s := range []struct{ name, content, role string }{
		{c.storage, "images", "disk storage"},
		{c.importStorage, "import", "import storage"},
	} {
		var st struct {
			Content string `json:"content"`
		}
		if err := c.get(ctx, c.nodePath("/storage/"+esc(s.name)+"/status"), nil, &st); err != nil {
			return fmt.Errorf("%s %q: %w", s.role, s.name, err)
		}
		if !hasItem(st.Content, s.content) {
			return fmt.Errorf("%s %q does not allow content type %q: enable it under Datacenter > Storage, or point %s at a storage that does",
				s.role, s.name, s.content, EnvName(KindProxmox, map[string]string{"images": SetStorage, "import": SetImportStorage}[s.content]))
		}
	}
	return nil
}

// CheckGuest implements GuestChecker. Proxmox VE runs amd64 guests only; a
// Windows guest needs the q35 machine type, and the storage for its EFI and TPM
// state disks, which Check already proved allows disk images.
func (c *Proxmox) CheckGuest(ctx context.Context, guestOS, arch string) error {
	if arch == ArchARM64 {
		return fmt.Errorf("%w: Proxmox VE runs amd64 guests; run arm64 guests on a libvirt host", ErrUnsupported)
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
		if _, ok := r.guest(); ok {
			out = append(out, r)
		}
	}
	return out, nil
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
	switch len(found) {
	case 0:
		return resource{}, fmt.Errorf("%w: %q", ErrNotFound, name)
	case 1:
		return found[0], nil
	}
	return resource{}, fmt.Errorf("%d guests are named %q on this host (a concurrent create raced); refusing to pick one, remove the extra by hand", len(found), name)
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
			if st.ExitStatus != "OK" {
				return fmt.Errorf("proxmox task %s failed: %s", upid, st.ExitStatus)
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

// importFile is the name the image's disk has in the import storage, keyed by
// content so a second guest from the same image reuses the upload.
func importFile(spec CreateSpec) (string, error) {
	ext := spec.DiskFormat
	if ext != "qcow2" && ext != "raw" {
		return "", fmt.Errorf("proxmox imports qcow2 or raw disks, not %q", spec.DiskFormat)
	}
	if len(spec.DiskSHA256) < 16 {
		return "", errors.New("proxmox: the image disk needs a sha256 to key its upload")
	}
	return "backroom-" + spec.DiskSHA256[:16] + "." + ext, nil
}

func (c *Proxmox) ensureImported(ctx context.Context, spec CreateSpec, file string) error {
	var items []struct {
		VolID string `json:"volid"`
	}
	if err := c.get(ctx, c.nodePath("/storage/"+esc(c.importStorage)+"/content"), url.Values{"content": {"import"}}, &items); err != nil {
		return fmt.Errorf("list import storage %q: %w", c.importStorage, err)
	}
	want := c.importStorage + ":import/" + file
	for _, it := range items {
		if it.VolID == want {
			return nil
		}
	}
	return c.upload(ctx, spec.Disk, file)
}

func (c *Proxmox) upload(ctx context.Context, path, file string) error {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		err := mw.WriteField("content", "import")
		if err == nil {
			var part io.Writer
			part, err = mw.CreateFormFile("filename", file)
			if err == nil {
				_, err = io.Copy(part, f)
			}
		}
		if err == nil {
			err = mw.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+c.nodePath("/storage/"+esc(c.importStorage)+"/upload"), pr)
	if err != nil {
		_ = pr.Close()
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	data, err := c.send(req)
	_ = pr.Close()
	if err != nil {
		return fmt.Errorf("upload %s to storage %q: %w", file, c.importStorage, err)
	}
	return c.task(ctx, data)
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
	file, err := importFile(spec)
	if err != nil {
		return err
	}
	if err := c.ensureImported(ctx, spec, file); err != nil {
		return err
	}
	vmid, err := c.nextID(ctx)
	if err != nil {
		return err
	}
	claim := newClaim()
	params := c.createParams(spec, vmid, file)
	params.Set("description", claim)
	if err := c.do(ctx, http.MethodPost, c.nodePath("/qemu"), params); err != nil {
		c.cleanup(vmid, claim)
		return fmt.Errorf("create guest %q: %w", spec.Name, err)
	}
	if err := c.growDisk(ctx, vmid, c.diskKey(spec), spec.DiskBytes); err != nil {
		c.cleanup(vmid, claim)
		return fmt.Errorf("grow disk of %q: %w", spec.Name, err)
	}
	return nil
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

func (c *Proxmox) createParams(spec CreateSpec, vmid int, file string) url.Values {
	key := c.diskKey(spec)
	v := url.Values{
		"vmid":    {strconv.Itoa(vmid)},
		"name":    {spec.Name},
		"memory":  {strconv.FormatUint(spec.MemoryMiB, 10)},
		"cores":   {strconv.Itoa(spec.CPUs)},
		"sockets": {"1"},
		"ostype":  {"l26"},
		key:       {c.storage + ":0,import-from=" + c.importStorage + ":import/" + file},
		"boot":    {"order=" + key},
		"serial0": {"socket"},
		"vga":     {"std"},
		"agent":   {"0"},
		"onboot":  {"0"},
		"tags":    {strings.Join(spec.Labels.Tags(), ";")},
	}
	nic := "virtio"
	if spec.Windows() {
		// Windows 11 needs UEFI, a TPM 2.0 and a CPU level it accepts. The
		// agent talks over serial0, which Windows sees as COM1. The virtual
		// disk and NIC models are the ones the image has drivers for.
		v.Set("ostype", "win11")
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

// growDisk resizes the disk key to want bytes when that is larger than it is
// now. A disk whose size the config does not state is left as imported.
func (c *Proxmox) growDisk(ctx context.Context, vmid int, key string, want uint64) error {
	if want == 0 {
		return nil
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
		return err
	}
	return vmErr(c.do(ctx, http.MethodDelete, c.vmPath(r.VMID, ""),
		url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"1"}}), r.Name)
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

// DialAgent implements Host. It asks termproxy for a relay of serial0, then
// opens the websocket the relay serves.
func (c *Proxmox) DialAgent(ctx context.Context, name string) (io.ReadWriteCloser, error) {
	r, err := c.find(ctx, name)
	if err != nil {
		return nil, err
	}
	data, err := c.raw(ctx, http.MethodPost, c.vmPath(r.VMID, "/termproxy"), url.Values{"serial": {"serial0"}})
	if err != nil {
		return nil, fmt.Errorf("termproxy for %q: %w", name, vmErr(err, name))
	}
	var tp struct {
		Port   json.Number `json:"port"`
		Ticket string      `json:"ticket"`
		User   string      `json:"user"`
	}
	if err := json.Unmarshal(data, &tp); err != nil || tp.Ticket == "" || tp.Port == "" {
		return nil, fmt.Errorf("termproxy for %q: unexpected answer", name)
	}
	wsURL := c.wsBase + c.vmPath(r.VMID, "/vncwebsocket") + "?" + url.Values{"port": {tp.Port.String()}, "vncticket": {tp.Ticket}}.Encode()
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:   c.hc,
		HTTPHeader:   http.Header{"Authorization": {c.auth}},
		Subprotocols: []string{"binary"},
	})
	if err != nil {
		return nil, fmt.Errorf("open serial console of %q: %w", name, c.tlsHint(err))
	}
	ws.SetReadLimit(1 << 20)
	conn := newTermConn(ws, c.keepalive)
	if err := conn.handshake(ctx, tp.User, tp.Ticket); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("open serial console of %q: %w", name, err)
	}
	return conn, nil
}

// termChunk is the most payload bytes one termproxy input frame carries.
const termChunk = 4096

// frameInput wraps data as the termproxy input message "0:<len>:<data>".
func frameInput(data []byte) []byte {
	head := "0:" + strconv.Itoa(len(data)) + ":"
	return append([]byte(head), data...)
}

// termConn is the serial console of a guest as a byte stream. Writes are
// framed for termproxy; reads are the console's raw output.
type termConn struct {
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	rmu  sync.Mutex
	rbuf []byte

	once sync.Once
}

func newTermConn(ws *websocket.Conn, keepalive time.Duration) *termConn {
	ctx, cancel := context.WithCancel(context.Background())
	t := &termConn{ws: ws, ctx: ctx, cancel: cancel}
	if keepalive > 0 {
		go t.ping(keepalive)
	}
	return t
}

func (t *termConn) ping(every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-tick.C:
			if t.ws.Write(t.ctx, websocket.MessageBinary, []byte("2")) != nil {
				return
			}
		}
	}
}

// handshake authenticates the relay with "<user>:<ticket>\n" and waits for OK.
func (t *termConn) handshake(ctx context.Context, user, ticket string) error {
	if err := t.ws.Write(ctx, websocket.MessageBinary, []byte(user+":"+ticket+"\n")); err != nil {
		return err
	}
	_, msg, err := t.ws.Read(ctx)
	if err != nil {
		return fmt.Errorf("waiting for the console relay: %w", err)
	}
	if !bytes.HasPrefix(msg, []byte("OK")) {
		return errors.New("the console relay refused the ticket")
	}
	// Console output may ride in the same message as the OK.
	t.rbuf = append(t.rbuf, msg[2:]...)
	return nil
}

// Read implements io.Reader.
func (t *termConn) Read(p []byte) (int, error) {
	t.rmu.Lock()
	defer t.rmu.Unlock()
	for len(t.rbuf) == 0 {
		_, msg, err := t.ws.Read(t.ctx)
		if err != nil {
			if t.ctx.Err() != nil || websocket.CloseStatus(err) != -1 {
				return 0, io.EOF
			}
			return 0, err
		}
		t.rbuf = msg
	}
	n := copy(p, t.rbuf)
	t.rbuf = t.rbuf[n:]
	return n, nil
}

// Write implements io.Writer, framing at most termChunk bytes per message.
func (t *termConn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), termChunk)
		if err := t.ws.Write(t.ctx, websocket.MessageBinary, frameInput(p[:n])); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// Close implements io.Closer.
func (t *termConn) Close() error {
	t.once.Do(func() {
		t.cancel()
		// The peer may already be gone; there is nothing to report then.
		_ = t.ws.Close(websocket.StatusNormalClosure, "")
	})
	return nil
}
