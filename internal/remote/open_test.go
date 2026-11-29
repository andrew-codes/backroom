package remote

import (
	"testing"
)

func TestOpen(t *testing.T) {
	src := envSource(nil, nil)
	pve, err := LoadProfile(envSource(pveEnv, nil), KindProxmox)
	if err != nil {
		t.Fatal(err)
	}
	h, err := Open(pve, src)
	if err != nil || h.Kind() != KindProxmox {
		t.Fatalf("proxmox = %v, %v", h, err)
	}
	lv, err := LoadProfile(envSource(map[string]string{"BACKROOM_LIBVIRT_URI": "qemu:///session"}, nil), KindLibvirt)
	if err != nil {
		t.Fatal(err)
	}
	h, err = Open(lv, src)
	if err != nil || h.Kind() != KindLibvirt {
		t.Fatalf("libvirt = %v, %v", h, err)
	}
	if _, err := Open(Profile{Kind: "bogus"}, src); err == nil {
		t.Error("an unknown kind should fail")
	}
	// A bad certificate setting surfaces at Open, before any request.
	bad := pve
	bad.Values = map[string]string{}
	for k, v := range pve.Values {
		bad.Values[k] = v
	}
	bad.Values[SetCAFile] = "/does/not/exist.pem"
	if _, err := Open(bad, src); err == nil {
		t.Error("a missing CA file should fail Open")
	}
}

func TestSystemSource(t *testing.T) {
	t.Setenv("USER", "Ann")
	src := SystemSource()
	if src.User() != "Ann" || src.Getenv == nil || src.ReadFile == nil || src.Stat == nil || src.Now == nil {
		t.Errorf("source = %+v", src)
	}
	t.Setenv("USER", "")
	t.Setenv("USERNAME", "winann")
	if got := SystemSource().User(); got != "winann" {
		t.Errorf("fallback user = %q", got)
	}
}
