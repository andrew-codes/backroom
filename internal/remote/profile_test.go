package remote

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func envSource(env map[string]string, files map[string]string) Source {
	return Source{
		Getenv: func(k string) string { return env[k] },
		ReadFile: func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, fs.ErrNotExist
		},
		Stat: func(p string) (fs.FileInfo, error) {
			if _, ok := files[p]; ok {
				return fakeInfo{}, nil
			}
			return nil, fs.ErrNotExist
		},
		Now:  func() time.Time { return time.Unix(0, 0) },
		User: func() string { return "Ann Lee" },
	}
}

type fakeInfo struct{ mode fs.FileMode }

func (fakeInfo) Name() string        { return "f" }
func (fakeInfo) Size() int64         { return 0 }
func (f fakeInfo) Mode() fs.FileMode { return f.mode }
func (fakeInfo) ModTime() time.Time  { return time.Time{} }
func (fakeInfo) IsDir() bool         { return false }
func (fakeInfo) Sys() any            { return nil }

var pveEnv = map[string]string{
	"BACKROOM_PROXMOX_URL":          "https://pve.lab:8006",
	"BACKROOM_PROXMOX_TOKEN_ID":     "backroom@pve!ci",
	"BACKROOM_PROXMOX_TOKEN_SECRET": "super-secret-value",
	"BACKROOM_PROXMOX_NODE":         "pve1",
	"BACKROOM_PROXMOX_STORAGE":      "local-lvm",
}

func cloneEnv(m map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestLoadProfileFromEnvironment(t *testing.T) {
	p, err := LoadProfile(envSource(pveEnv, nil), KindProxmox)
	if err != nil {
		t.Fatal(err)
	}
	if p.Origin != "environment" || p.Get(SetNode) != "pve1" || p.Or(SetBridge, "vmbr0") != "vmbr0" || p.Or(SetNode, "x") != "pve1" {
		t.Errorf("profile = %+v", p)
	}
	if p.TTL != DefaultTTL || p.Owner != "ann-lee" {
		t.Errorf("ttl %s owner %q", p.TTL, p.Owner)
	}
	if p.Insecure() {
		t.Error("verification must be on by default")
	}
}

func TestLoadProfileNotConfiguredAndIncomplete(t *testing.T) {
	_, err := LoadProfile(envSource(nil, nil), KindProxmox)
	if !errors.Is(err, ErrNotConfigured) || !strings.Contains(err.Error(), "BACKROOM_PROXMOX_URL") {
		t.Errorf("empty = %v", err)
	}
	_, err = LoadProfile(envSource(map[string]string{"BACKROOM_LIBVIRT_POOL": "p"}, nil), KindLibvirt)
	if errors.Is(err, ErrNotConfigured) || err == nil || !strings.Contains(err.Error(), "BACKROOM_LIBVIRT_URI") {
		t.Errorf("incomplete = %v", err)
	}
	_, err = LoadProfile(envSource(map[string]string{"BACKROOM_PROXMOX_URL": "https://x:8006"}, nil), KindProxmox)
	if err == nil || strings.Contains(err.Error(), "BACKROOM_PROXMOX_URL,") || !strings.Contains(err.Error(), "TOKEN_ID") {
		t.Errorf("incomplete list = %v", err)
	}
	if _, err := LoadProfile(envSource(nil, nil), "bogus"); err == nil {
		t.Error("an unknown kind should fail")
	}
}

func TestLoadProfileTTLAndOwner(t *testing.T) {
	for in, want := range map[string]time.Duration{"": DefaultTTL, "0": 0, "90m": 90 * time.Minute} {
		p, err := LoadProfile(envSource(cloneEnv(pveEnv, EnvTTL, in), nil), KindProxmox)
		if err != nil || p.TTL != want {
			t.Errorf("ttl %q = %s, %v", in, p.TTL, err)
		}
	}
	for _, bad := range []string{"soon", "-1h"} {
		if _, err := LoadProfile(envSource(cloneEnv(pveEnv, EnvTTL, bad), nil), KindProxmox); err == nil || !strings.Contains(err.Error(), EnvTTL) {
			t.Errorf("ttl %q = %v", bad, err)
		}
	}
	p, _ := LoadProfile(envSource(cloneEnv(pveEnv, EnvOwner, "CI Runner #4"), nil), KindProxmox)
	if p.Owner != "ci-runner-4" {
		t.Errorf("owner = %q", p.Owner)
	}
	src := envSource(pveEnv, nil)
	src.User = nil
	if p, _ := LoadProfile(src, KindProxmox); p.Owner != "" {
		t.Errorf("owner without a user = %q", p.Owner)
	}
}

func TestLoadProfileCredentialsFile(t *testing.T) {
	file := `
proxmox:
  url: https://pve.lab:8006
  token_id: backroom@pve!ci
  token_secret: from-the-file
  node: pve1
  storage: local-lvm
  bridge: vmbr7
libvirt:
  uri: qemu+ssh://root@kvm.lab/system
`
	src := envSource(map[string]string{EnvCredentials: "/creds.yaml", "BACKROOM_PROXMOX_NODE": "env-wins"}, map[string]string{"/creds.yaml": file})
	p, err := LoadProfile(src, KindProxmox)
	if err != nil {
		t.Fatal(err)
	}
	if p.Origin != "credentials file" || p.Get(SetTokenSecret) != "from-the-file" || p.Get(SetNode) != "env-wins" || p.Get(SetBridge) != "vmbr7" {
		t.Errorf("profile = %+v", p)
	}
	if lv, err := LoadProfile(src, KindLibvirt); err != nil || lv.Get(SetURI) != "qemu+ssh://root@kvm.lab/system" {
		t.Errorf("libvirt = %+v, %v", lv, err)
	}
	// A file with no section for the kind is "not configured".
	only := envSource(map[string]string{EnvCredentials: "/c.yaml"}, map[string]string{"/c.yaml": "libvirt:\n  uri: qemu:///system\n"})
	if _, err := LoadProfile(only, KindProxmox); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("no section = %v", err)
	}
	for name, src := range map[string]Source{
		"missing": envSource(map[string]string{EnvCredentials: "/none.yaml"}, nil),
		"broken":  envSource(map[string]string{EnvCredentials: "/b.yaml"}, map[string]string{"/b.yaml": "proxmox: [1"}),
	} {
		if _, err := LoadProfile(src, KindProxmox); err == nil || !strings.Contains(err.Error(), EnvCredentials) {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func TestLoadProfileSecretFile(t *testing.T) {
	env := cloneEnv(pveEnv, "BACKROOM_PROXMOX_TOKEN_SECRET_FILE", "/run/secrets/pve")
	delete(env, "BACKROOM_PROXMOX_TOKEN_SECRET")
	p, err := LoadProfile(envSource(env, map[string]string{"/run/secrets/pve": "  file-secret\n"}), KindProxmox)
	if err != nil || p.Get(SetTokenSecret) != "file-secret" {
		t.Fatalf("secret file = %+v, %v", p, err)
	}
	if _, err := LoadProfile(envSource(env, nil), KindProxmox); err == nil || !strings.Contains(err.Error(), "SECRET_FILE") {
		t.Errorf("missing secret file = %v", err)
	}
}

func TestCheckPrivateRefusesOpenFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX file modes, so checkPrivate does not check them")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "creds.yaml")
	if err := os.WriteFile(path, []byte("proxmox:\n  url: https://x:8006\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := SystemSource()
	src.Getenv = func(k string) string {
		if k == EnvCredentials {
			return path
		}
		return ""
	}
	if _, err := LoadProfile(src, KindProxmox); err == nil || strings.Contains(err.Error(), "readable by other users") {
		t.Errorf("0600 file = %v (should only complain about the incomplete section)", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProfile(src, KindProxmox); err == nil || !strings.Contains(err.Error(), "readable by other users") || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("0644 file = %v", err)
	}
	if err := checkPrivate(src, filepath.Join(dir, "gone")); err == nil {
		t.Error("a missing file should fail")
	}
	if err := checkPrivate(Source{}, path); err != nil {
		t.Errorf("no Stat means no check: %v", err)
	}
}

func TestValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		kind string
		env  map[string]string
		want string
	}{
		"bad url":     {KindProxmox, cloneEnv(pveEnv, "BACKROOM_PROXMOX_URL", "pve.lab"), "not a URL"},
		"http":        {KindProxmox, cloneEnv(pveEnv, "BACKROOM_PROXMOX_URL", "http://pve.lab:8006"), "plain http"},
		"token":       {KindProxmox, cloneEnv(pveEnv, "BACKROOM_PROXMOX_TOKEN_ID", "root@pam"), "user@realm!tokenname"},
		"fingerprint": {KindProxmox, cloneEnv(pveEnv, "BACKROOM_PROXMOX_FINGERPRINT", "abc"), "SHA-256"},
		"uri":         {KindLibvirt, map[string]string{"BACKROOM_LIBVIRT_URI": "nonsense"}, "libvirt URI"},
	} {
		if _, err := LoadProfile(envSource(tc.env, nil), tc.kind); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s = %v, want %q", name, err, tc.want)
		}
		if _, err := LoadProfile(envSource(tc.env, nil), tc.kind); err != nil && strings.Contains(err.Error(), "super-secret-value") {
			t.Errorf("%s leaks the secret: %v", name, err)
		}
	}
	// http is accepted only with the explicit insecure opt-out.
	env := cloneEnv(pveEnv, "BACKROOM_PROXMOX_URL", "http://pve.lab:8006", "BACKROOM_PROXMOX_INSECURE", "yes")
	if p, err := LoadProfile(envSource(env, nil), KindProxmox); err != nil || !p.Insecure() {
		t.Errorf("insecure http = %+v, %v", p, err)
	}
}

func TestEnvName(t *testing.T) {
	if got := EnvName(KindProxmox, SetTokenID); got != "BACKROOM_PROXMOX_TOKEN_ID" {
		t.Errorf("EnvName = %q", got)
	}
}

func TestParseFingerprint(t *testing.T) {
	sum := sha256.Sum256([]byte("cert"))
	hexs := hex.EncodeToString(sum[:])
	colons := strings.ToUpper(strings.Join(splitEvery(hexs, 2), ":"))
	for _, in := range []string{hexs, colons, " " + hexs + "\n"} {
		got, err := ParseFingerprint(in)
		if err != nil || hex.EncodeToString(got) != hexs {
			t.Errorf("ParseFingerprint(%q) = %x, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "zz", hexs[:62]} {
		if _, err := ParseFingerprint(bad); err == nil {
			t.Errorf("ParseFingerprint(%q) should fail", bad)
		}
	}
}

func splitEvery(s string, n int) []string {
	var out []string
	for i := 0; i < len(s); i += n {
		out = append(out, s[i:i+n])
	}
	return out
}

func TestTLSConfigModes(t *testing.T) {
	src := envSource(nil, map[string]string{"/ca.pem": "not pem", "/empty.pem": ""})
	p := Profile{Kind: KindProxmox, Values: map[string]string{}}
	cfg, err := p.TLSConfig(src)
	if err != nil || cfg.InsecureSkipVerify || cfg.VerifyConnection != nil || cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("default = %+v, %v", cfg, err)
	}
	p.Values[SetInsecure] = "1"
	if cfg, err := p.TLSConfig(src); err != nil || !cfg.InsecureSkipVerify {
		t.Errorf("insecure = %+v, %v", cfg, err)
	}
	p.Values = map[string]string{SetCAFile: "/missing.pem"}
	if _, err := p.TLSConfig(src); err == nil || !strings.Contains(err.Error(), "CA_FILE") {
		t.Errorf("missing CA = %v", err)
	}
	p.Values = map[string]string{SetCAFile: "/ca.pem"}
	if _, err := p.TLSConfig(src); err == nil || !strings.Contains(err.Error(), "no PEM") {
		t.Errorf("bad CA = %v", err)
	}
	p.Values = map[string]string{SetFingerprint: "nope"}
	if _, err := p.TLSConfig(src); err == nil {
		t.Error("bad fingerprint should fail")
	}
}

func TestTLSFingerprintPin(t *testing.T) {
	leaf := []byte("leaf-certificate-der")
	sum := sha256.Sum256(leaf)
	p := Profile{Kind: KindProxmox, Values: map[string]string{SetFingerprint: hex.EncodeToString(sum[:])}}
	cfg, err := p.TLSConfig(envSource(nil, nil))
	if err != nil || !cfg.SessionTicketsDisabled || cfg.VerifyConnection == nil {
		t.Fatalf("pin config = %+v, %v", cfg, err)
	}
	if err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: leaf}}}); err != nil {
		t.Errorf("the pinned certificate must pass: %v", err)
	}
	err = cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: []byte("other")}}})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("a different certificate = %v", err)
	}
	if err := cfg.VerifyConnection(tls.ConnectionState{}); err == nil {
		t.Error("no certificate must fail")
	}
}
