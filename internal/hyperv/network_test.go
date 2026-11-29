package hyperv

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestShareNames(t *testing.T) {
	u := ShareUser("a-very-long-vm-name-that-would-not-fit-in-twenty-characters")
	if len(u) > 20 || !strings.HasPrefix(u, "brm-") {
		t.Errorf("user = %q", u)
	}
	again := ShareUser("web")
	if ShareUser("web") == ShareUser("db") || again != ShareUser("web") {
		t.Error("user must be stable and per VM")
	}
	if n := ShareName("web", 3); !strings.HasPrefix(n, "brm-"+tag("web")+"-") || !strings.HasSuffix(n, "-3") {
		t.Errorf("share = %q", n)
	}
}

func TestAddrScripts(t *testing.T) {
	r := &recorder{out: "172.20.0.5\r\n"}
	ps := PowerShell{r}
	ctx := context.Background()
	if a, err := ps.GuestAddr(ctx, "web"); err != nil || a != "172.20.0.5" {
		t.Errorf("GuestAddr = %q, %v", a, err)
	}
	if !strings.Contains(r.scripts[0], "Get-VMNetworkAdapter -VMName 'backroom-web'") || !strings.Contains(r.scripts[0], "169.254") {
		t.Errorf("script = %s", r.scripts[0])
	}
	if a, err := ps.HostAddr(ctx, "web"); err != nil || a != "172.20.0.5" {
		t.Errorf("HostAddr = %q, %v", a, err)
	}
	if !strings.Contains(r.scripts[1], "vEthernet (") || !strings.Contains(r.scripts[1], "'backroom-web'") {
		t.Errorf("script = %s", r.scripts[1])
	}
	r.out = ""
	if a, err := ps.GuestAddr(ctx, "web"); err != nil || a != "" {
		t.Errorf("no address: %q, %v", a, err)
	}
	if _, err := ps.HostAddr(ctx, "web"); err == nil {
		t.Error("HostAddr with no output should fail")
	}
	r.out = "garbage"
	if _, err := ps.GuestAddr(ctx, "web"); err == nil {
		t.Error("garbage should fail")
	}
	r.err = errors.New("boom")
	if _, err := ps.GuestAddr(ctx, "web"); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
	if _, err := ps.HostAddr(ctx, "web"); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
}

func TestShareScript(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{r}
	user := ShareUser("web")
	err := ps.Share(context.Background(), ShareSpec{VM: "web", User: user, Password: "pw", GuestAddr: "10.0.0.2",
		Shares: []Share{{Name: "s0", Path: `C:\a'b`}, {Name: "s1", Path: `C:\c`, ReadOnly: true}}})
	if err != nil {
		t.Fatal(err)
	}
	s := r.scripts[0]
	for _, want := range []string{
		"Remove-SmbShare", "Remove-LocalUser", // stale leftovers go first
		`ConvertTo-SecureString 'pw' -AsPlainText -Force`,
		`New-LocalUser -Name '` + user + `'`,
		`icacls.exe 'C:\a''b' /grant '` + user + `:(OI)(CI)M'`,
		`New-SmbShare -Name 's0' -Path 'C:\a''b' -FullAccess '` + user + `'`,
		`icacls.exe 'C:\c' /grant '` + user + `:(OI)(CI)RX'`,
		`New-SmbShare -Name 's1' -Path 'C:\c' -ReadAccess '` + user + `'`,
		`New-NetFirewallRule -DisplayName 'backroom-smb-` + tag("web") + `'`, `-LocalPort 445`, `-RemoteAddress '10.0.0.2'`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if strings.Index(s, "Remove-LocalUser") > strings.Index(s, "New-LocalUser") {
		t.Error("the old user must go before the new one is made")
	}
	r.err = errors.New("boom")
	if err := ps.Share(context.Background(), ShareSpec{VM: "web"}); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
}

func TestUnshareScript(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{r}
	if err := ps.Unshare(context.Background(), "web", []string{`C:\a'b`}); err != nil {
		t.Fatal(err)
	}
	s := r.scripts[0]
	for _, want := range []string{"Remove-SmbShare", "Remove-NetFirewallRule", `icacls.exe 'C:\a''b' /remove:g '` + ShareUser("web") + `'`, "Remove-LocalUser", "$global:LASTEXITCODE = 0"} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	r.err = errors.New("boom")
	if err := ps.Unshare(context.Background(), "web", nil); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
}

func TestForwardScripts(t *testing.T) {
	r := &recorder{}
	ps := PowerShell{r}
	ctx := context.Background()
	if err := ps.Forward(ctx, "10.0.0.2", nil); err != nil || len(r.scripts) != 0 {
		t.Errorf("empty forward ran %v, %v", r.scripts, err)
	}
	if err := ps.Unforward(ctx, nil); err != nil || len(r.scripts) != 0 {
		t.Errorf("empty unforward ran %v, %v", r.scripts, err)
	}
	if err := ps.Forward(ctx, "10.0.0.2", []Forward{{Host: 8000, Guest: 80}, {Host: 8001, Guest: 81}}); err != nil {
		t.Fatal(err)
	}
	s := r.scripts[0]
	for _, want := range []string{
		"portproxy add v4tov4 listenaddress=127.0.0.1 listenport=8000 connectaddress=10.0.0.2 connectport=80",
		"portproxy add v4tov4 listenaddress=127.0.0.1 listenport=8001 connectaddress=10.0.0.2 connectport=81",
		"$LASTEXITCODE -ne 0",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if err := ps.Forward(ctx, "10.0.0.2'; evil", []Forward{{Host: 1, Guest: 2}}); err == nil {
		t.Error("a non-address must be refused")
	}
	if err := ps.Unforward(ctx, []Forward{{Host: 8000, Guest: 80}}); err != nil {
		t.Fatal(err)
	}
	if s := r.scripts[1]; !strings.Contains(s, "portproxy delete v4tov4 listenaddress=127.0.0.1 listenport=8000") || !strings.Contains(s, "$global:LASTEXITCODE = 0") {
		t.Errorf("script = %s", s)
	}
	r.err = errors.New("boom")
	if err := ps.Forward(ctx, "10.0.0.2", []Forward{{Host: 1, Guest: 2}}); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
	if err := ps.Unforward(ctx, []Forward{{Host: 1, Guest: 2}}); !errors.Is(err, r.err) {
		t.Errorf("err = %v", err)
	}
}
