package remote

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Environment variables the remote drivers read. Credentials only ever come
// from here or from the credentials file; backroom.yaml never holds them.
const (
	// EnvCredentials names a YAML credentials file with a section per kind.
	EnvCredentials = "BACKROOM_REMOTE_CREDENTIALS"
	// EnvTTL is how long a guest lives before `reap` may remove it (a Go
	// duration, "0" for never). The default is DefaultTTL.
	EnvTTL = "BACKROOM_REMOTE_TTL"
	// EnvOwner labels the guests this backroom creates; the default is the
	// current user.
	EnvOwner = "BACKROOM_REMOTE_OWNER"
)

// DefaultTTL bounds how long a leaked guest lives on shared lab capacity.
const DefaultTTL = 8 * time.Hour

// Setting names, shared by the environment (BACKROOM_<KIND>_<NAME>, upper
// case) and the credentials file (<kind>: <name>: value).
const (
	SetURL                  = "url"
	SetTokenID              = "token_id"
	SetTokenSecret          = "token_secret"
	SetNode                 = "node"
	SetStorage              = "storage"
	SetImportStorage        = "import_storage"
	SetImportWorkingStorage = "import_working_storage"
	SetBridge               = "bridge"
	SetBIOS                 = "bios"
	SetURI                  = "uri"
	SetPool                 = "pool"
	SetNetwork              = "network"
	SetDomainType           = "domain_type"
	SetWindowsDisk          = "windows_disk"
	SetWindowsNIC           = "windows_nic"
	SetCAFile               = "ca_file"
	SetFingerprint          = "fingerprint"
	SetInsecure             = "insecure"
)

// secretFileSuffix: BACKROOM_<KIND>_TOKEN_SECRET_FILE names a file holding the
// secret, for orchestrators that mount secrets as files.
const secretFileSuffix = "_FILE"

// Source is where settings come from. Tests replace it.
type Source struct {
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
	Stat     func(string) (fs.FileInfo, error)
	Now      func() time.Time
	// User is the default owner label.
	User func() string
}

// SystemSource reads the real environment and files.
func SystemSource() Source {
	return Source{
		Getenv: os.Getenv, ReadFile: os.ReadFile, Stat: os.Stat, Now: time.Now,
		User: func() string {
			if v := os.Getenv("USER"); v != "" {
				return v
			}
			return os.Getenv("USERNAME")
		},
	}
}

// Profile is the resolved connection settings for one remote kind.
type Profile struct {
	Kind string
	// Values holds every setting by the Set* names, from the environment first,
	// then the credentials file.
	Values map[string]string
	// TTL and Owner label the guests this process creates.
	TTL   time.Duration
	Owner string
	// Origin says where the credentials came from, for diagnostics: never
	// their values.
	Origin string
}

// Get returns a setting, or "" when it is not set.
func (p Profile) Get(name string) string { return p.Values[name] }

// Or returns a setting, or def when it is not set.
func (p Profile) Or(name, def string) string {
	if v := p.Values[name]; v != "" {
		return v
	}
	return def
}

// ErrNotConfigured means no setting for the kind is present at all, so the
// driver does not apply on this host. A partly configured kind is a different
// error that names what is missing.
var ErrNotConfigured = errors.New("remote backend is not configured")

// required lists what each kind cannot work without.
var required = map[string][]string{
	KindProxmox: {SetURL, SetTokenID, SetTokenSecret, SetNode, SetStorage},
	KindLibvirt: {SetURI},
}

// settingsOf lists every setting a kind reads.
var settingsOf = map[string][]string{
	KindProxmox: {SetURL, SetTokenID, SetTokenSecret, SetNode, SetStorage, SetImportStorage, SetImportWorkingStorage, SetBridge, SetBIOS, SetWindowsDisk, SetWindowsNIC, SetCAFile, SetFingerprint, SetInsecure},
	KindLibvirt: {SetURI, SetPool, SetNetwork, SetDomainType, SetWindowsDisk, SetWindowsNIC},
}

// EnvName is the environment variable for a setting of a kind.
func EnvName(kind, setting string) string {
	return "BACKROOM_" + strings.ToUpper(kind) + "_" + strings.ToUpper(setting)
}

// credentialFile is the parsed credentials file: kind, then setting.
type credentialFile map[string]map[string]string

// LoadProfile resolves the settings for kind. ErrNotConfigured means nothing
// was set; any other error says what is wrong, without printing a secret.
func LoadProfile(src Source, kind string) (Profile, error) {
	names, ok := settingsOf[kind]
	if !ok {
		return Profile{}, fmt.Errorf("unknown remote kind %q", kind)
	}
	p := Profile{Kind: kind, Values: map[string]string{}, Origin: "environment"}
	fileVals, fromFile, err := loadCredentialFile(src, kind)
	if err != nil {
		return Profile{}, err
	}
	any := false
	for _, n := range names {
		v := src.Getenv(EnvName(kind, n))
		if v == "" && n == SetTokenSecret {
			v, err = secretFromFile(src, EnvName(kind, n)+secretFileSuffix)
			if err != nil {
				return Profile{}, err
			}
		}
		if v == "" {
			if fv := fileVals[n]; fv != "" {
				v = fv
				p.Origin = "credentials file"
			}
		}
		if v != "" {
			p.Values[n] = v
			any = true
		}
	}
	if !any && !fromFile {
		return Profile{}, fmt.Errorf("%w: set %s", ErrNotConfigured, EnvName(kind, requiredFirst(kind)))
	}
	if fromFile && p.Origin == "environment" {
		p.Origin = "credentials file"
	}
	var missing []string
	for _, n := range required[kind] {
		if p.Values[n] == "" {
			missing = append(missing, EnvName(kind, n))
		}
	}
	if len(missing) > 0 {
		return Profile{}, fmt.Errorf("%s is incomplete: set %s (or the %s section of $%s)", kind, strings.Join(missing, ", "), kind, EnvCredentials)
	}
	if p.TTL, err = ttlFrom(src); err != nil {
		return Profile{}, err
	}
	p.Owner = CleanOwner(src.Getenv(EnvOwner))
	if p.Owner == "" && src.User != nil {
		p.Owner = CleanOwner(src.User())
	}
	return p, p.validate()
}

func requiredFirst(kind string) string { return required[kind][0] }

func ttlFrom(src Source) (time.Duration, error) {
	v := src.Getenv(EnvTTL)
	if v == "" {
		return DefaultTTL, nil
	}
	if v == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s: %q is not a duration such as 4h, or 0 for never", EnvTTL, v)
	}
	return d, nil
}

func secretFromFile(src Source, env string) (string, error) {
	path := src.Getenv(env)
	if path == "" {
		return "", nil
	}
	if err := checkPrivate(src, path); err != nil {
		return "", fmt.Errorf("%s: %w", env, err)
	}
	data, err := src.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", env, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// checkPrivate refuses a secrets file other users can read. Windows has no
// mode bits to check.
func checkPrivate(src Source, path string) error {
	if runtime.GOOS == "windows" || src.Stat == nil {
		return nil
	}
	fi, err := src.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is readable by other users (mode %o); run chmod 600", path, fi.Mode().Perm())
	}
	return nil
}

func loadCredentialFile(src Source, kind string) (map[string]string, bool, error) {
	path := src.Getenv(EnvCredentials)
	if path == "" {
		return nil, false, nil
	}
	if err := checkPrivate(src, path); err != nil {
		return nil, false, fmt.Errorf("%s: %w", EnvCredentials, err)
	}
	data, err := src.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", EnvCredentials, err)
	}
	var f credentialFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, false, fmt.Errorf("%s: parse %s: %w", EnvCredentials, path, err)
	}
	sec, ok := f[kind]
	return sec, ok, nil
}

func (p Profile) validate() error {
	disks := []string{DiskSATA, DiskVirtio}
	if p.Kind == KindProxmox {
		disks = append(disks, DiskSCSI)
	}
	if d := p.Get(SetWindowsDisk); d != "" && !slices.Contains(disks, d) {
		return fmt.Errorf("%s: %q must be one of %s", EnvName(p.Kind, SetWindowsDisk), d, strings.Join(disks, ", "))
	}
	if n := p.Get(SetWindowsNIC); n != "" && n != NICE1000E && n != NICVirtio {
		return fmt.Errorf("%s: %q must be %s or %s", EnvName(p.Kind, SetWindowsNIC), n, NICE1000E, NICVirtio)
	}
	switch p.Kind {
	case KindProxmox:
		u, err := url.Parse(p.Get(SetURL))
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("%s: %q is not a URL such as https://pve.example:8006", EnvName(p.Kind, SetURL), p.Get(SetURL))
		}
		if u.Scheme == "http" && !p.Insecure() {
			return fmt.Errorf("%s: refusing a plain http control plane, the token would cross the network in the clear", EnvName(p.Kind, SetURL))
		}
		if !strings.Contains(p.Get(SetTokenID), "!") {
			return fmt.Errorf("%s: %q must look like user@realm!tokenname", EnvName(p.Kind, SetTokenID), p.Get(SetTokenID))
		}
		if fp := p.Get(SetFingerprint); fp != "" {
			if _, err := ParseFingerprint(fp); err != nil {
				return fmt.Errorf("%s: %w", EnvName(p.Kind, SetFingerprint), err)
			}
		}
	case KindLibvirt:
		switch p.Or(SetDomainType, "kvm") {
		case "kvm", "qemu", "hvf":
		default:
			return fmt.Errorf("%s: %q must be kvm, qemu (software emulation) or hvf", EnvName(p.Kind, SetDomainType), p.Get(SetDomainType))
		}
		u, err := url.Parse(p.Get(SetURI))
		if err != nil || u.Scheme == "" {
			return fmt.Errorf("%s: %q is not a libvirt URI such as qemu+ssh://root@host/system", EnvName(p.Kind, SetURI), p.Get(SetURI))
		}
	}
	return nil
}

// Insecure reports the explicit opt-out of TLS verification.
func (p Profile) Insecure() bool {
	switch strings.ToLower(p.Get(SetInsecure)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// ParseFingerprint reads a SHA-256 certificate fingerprint written as hex, with
// or without colons.
func ParseFingerprint(s string) ([]byte, error) {
	raw, err := hex.DecodeString(strings.ReplaceAll(strings.TrimSpace(s), ":", ""))
	if err != nil || len(raw) != sha256.Size {
		return nil, errors.New("not a SHA-256 fingerprint (64 hex digits, colons allowed)")
	}
	return raw, nil
}

// TLSConfig builds the client TLS settings. Verification is on by default
// against the system roots; CA_FILE adds a private CA; FINGERPRINT pins the
// server certificate (for the self-signed certificate a fresh Proxmox has) and
// replaces chain verification with an exact match; INSECURE turns verification
// off and is the only way to do that.
func (p Profile) TLSConfig(src Source) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if p.Insecure() {
		cfg.InsecureSkipVerify = true //nolint:gosec // explicit opt-out, named in the docs and reported by doctor
		return cfg, nil
	}
	if ca := p.Get(SetCAFile); ca != "" {
		data, err := src.ReadFile(ca)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvName(p.Kind, SetCAFile), err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(data) {
			return nil, fmt.Errorf("%s: %s holds no PEM certificate", EnvName(p.Kind, SetCAFile), ca)
		}
		cfg.RootCAs = pool
	}
	if fp := p.Get(SetFingerprint); fp != "" {
		want, err := ParseFingerprint(fp)
		if err != nil {
			return nil, err
		}
		// The chain is checked by hand below, against the pinned leaf only. A
		// resumed session skips the certificate callbacks, so resumption is off.
		cfg.InsecureSkipVerify = true //nolint:gosec // replaced by the exact fingerprint match in VerifyConnection
		cfg.SessionTicketsDisabled = true
		cfg.ClientSessionCache = nil
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server sent no certificate")
			}
			got := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if hex.EncodeToString(got[:]) != hex.EncodeToString(want) {
				return fmt.Errorf("server certificate fingerprint %s does not match the pinned %s", hex.EncodeToString(got[:]), hex.EncodeToString(want))
			}
			return nil
		}
	}
	return cfg, nil
}
