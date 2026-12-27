package vzhost

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

// The intent behind these tests: on macOS 27 a pulled macOS 27 image is set up
// with no window and no click, only after the user accepts Apple's license
// themselves, under an account that is not the host's. Older hosts and guests
// keep the by-hand way, and the command says which way applies.

// imageDir writes a pulled base image of macOS version osVersion, in a path
// short enough for its unix sockets.
func imageDir(t *testing.T, osVersion string) string {
	t.Helper()
	dir := vmDir(t)
	img := vzstore.Image{Name: "macos", Tag: "latest", Build: "26B123", OSVersion: osVersion, DiskBytes: 64 << 30}
	if err := vzstore.WriteJSON(filepath.Join(dir, vzstore.ImageFile), img); err != nil {
		t.Fatal(err)
	}
	return dir
}

func booted(t *testing.T, dir string) bool {
	t.Helper()
	img, err := readImage(dir)
	if err != nil {
		t.Fatal(err)
	}
	return img.Booted
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestSetupWaySaysWhichWayApplies(t *testing.T) {
	for _, c := range []struct{ name, host, guest, want string }{
		{"macOS 27 on both", "27.3.1", "27.2.0", "no-clicks\n"},
		{"newer than 27", "28.0", "28.1", "no-clicks\n"},
		{"older host", "26.6", "27.2.0", "by-hand: this Mac runs macOS 26.6"},
		{"older guest", "27.3", "26.6.0", "by-hand: the image is macOS 26.6.0"},
		{"image pulled before versions were recorded", "27.3", "", "by-hand: the image does not record its macOS version"},
	} {
		env, out, errb, _, _ := testEnv()
		args := []string{"setup-way", "--image", imageDir(t, c.guest), "--accept-macos-license"}
		if code := Main(&fakeFW{host: c.host}, env, args); code != 0 || !strings.HasPrefix(out.String(), c.want) {
			t.Errorf("%s: code %d, out %q, err %q", c.name, code, out.String(), errb.String())
		}
	}
}

func TestByHandNeedsNoLicenseFlag(t *testing.T) {
	// Setup Assistant asks for the license itself.
	env, out, errb, _, _ := testEnv()
	if code := Main(&fakeFW{host: "26.6"}, env, []string{"setup-way", "--image", imageDir(t, "26.6.0")}); code != 0 || !strings.HasPrefix(out.String(), "by-hand: ") {
		t.Errorf("code %d, out %q, err %q", code, out.String(), errb.String())
	}
}

func TestNoClicksRefusesWithoutTheLicenseFlag(t *testing.T) {
	for _, command := range [][]string{{"setup-way"}, {"provision", "--user", "backroom", "--full-name", "Backroom Guest"}} {
		env, out, errb, _, _ := testEnv()
		env.Getenv = func(string) string { return "s3cretpassw0rd" }
		dir := imageDir(t, "27.2.0")
		fw := &fakeFW{host: "27.3"}
		code := Main(fw, env, append(command, "--image", dir))
		if code != 1 || !strings.Contains(errb.String(), "https://www.apple.com/legal/sla/") || !strings.Contains(errb.String(), "--accept-macos-license") {
			t.Errorf("%s: code %d, out %q, err %q", command[0], code, out.String(), errb.String())
		}
		if fw.account != nil || booted(t, dir) {
			t.Errorf("%s: the guest was started without the flag", command[0])
		}
	}
}

func TestNoClicksRefusesAnImageThatAlreadyStarted(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	dir := imageDir(t, "27.2.0")
	if err := setBooted(dir, true); err != nil {
		t.Fatal(err)
	}
	code := Main(&fakeFW{host: "27.3"}, env, []string{"setup-way", "--image", dir, "--accept-macos-license"})
	if code != 1 || !strings.Contains(errb.String(), "first start after the restore") {
		t.Errorf("code %d, err %q", code, errb.String())
	}
}

func TestByHandSetupSpendsTheFirstStart(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	dir := imageDir(t, "27.2.0")
	if code := Main(&fakeFW{}, env, []string{"prepare", "--image", dir, "--share", t.TempDir()}); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !booted(t, dir) {
		t.Error("the image was not recorded as started")
	}
}

func provisionArgs(dir, user, fullName string) []string {
	return []string{"provision", "--image", dir, "--user", user, "--full-name", fullName, "--accept-macos-license"}
}

func TestProvisionCreatesTheAccountAndPrintsTheAddress(t *testing.T) {
	env, _, errb, sig, _ := testEnv()
	out := &syncBuffer{}
	env.Stdout = out
	env.HostUser, env.HostFullName = "pat", "Pat Doe"
	env.Getenv = func(k string) string {
		return map[string]string{"BACKROOM_GUEST_PASSWORD": "s3cretpassw0rd"}[k]
	}
	env.LeaseFile = filepath.Join(t.TempDir(), "leases")
	dir := imageDir(t, "27.2.0")
	fw := &fakeFW{host: "27.3", loopWait: true}
	done := make(chan int)
	go func() { done <- Main(fw, env, provisionArgs(dir, "backroom", "Backroom Guest")) }()
	fw.waitMachine(t)
	fw.mu.Lock()
	account, provisioned := fw.account, fw.provisioned
	fw.mu.Unlock()

	if account == nil || *account != (Account{FullName: "Backroom Guest", User: "backroom", Password: "s3cretpassw0rd"}) {
		t.Fatalf("account %+v", account)
	}
	hw, err := net.ParseMAC(provisioned.MAC)
	if err != nil {
		t.Fatalf("the guest needs a known network address: %v", err)
	}
	// bootpd writes each octet without leading zeros.
	lease := fmt.Sprintf("{\n\tip_address=192.168.64.9\n\thw_address=1,%x:%x:%x:%x:%x:%x\n\tlease=0x6b2eb573\n}\n",
		hw[0], hw[1], hw[2], hw[3], hw[4], hw[5])
	if err := os.WriteFile(env.LeaseFile, []byte(lease), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the address line", func() bool { return strings.Contains(out.String(), "address: 192.168.64.9\n") })

	sig <- os.Interrupt
	if code := <-done; code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, vzstore.SpecFile)); err == nil {
		t.Error("provision left vm.json behind")
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestProvisionRefusesTheHostAccount(t *testing.T) {
	for _, c := range []struct{ user, fullName, want string }{
		{"pat", "Backroom Guest", "this Mac's account name"},
		{"backroom", "pat doe", "this Mac's account name"},
		{"root", "Backroom Guest", "cannot be root"},
		{"-oProxyCommand=x", "Backroom Guest", "user name"},
	} {
		env, _, errb, _, _ := testEnv()
		env.HostUser, env.HostFullName = "pat", "Pat Doe"
		env.Getenv = func(string) string { return "s3cretpassw0rd" }
		fw := &fakeFW{host: "27.3"}
		dir := imageDir(t, "27.2.0")
		if code := Main(fw, env, provisionArgs(dir, c.user, c.fullName)); code != 1 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s/%s: code %d, err %q", c.user, c.fullName, code, errb.String())
		}
		if fw.account != nil || booted(t, dir) {
			t.Errorf("%s/%s: the guest was started", c.user, c.fullName)
		}
	}
}

func TestProvisionThatFailsToStartKeepsTheFirstStart(t *testing.T) {
	env, _, errb, _, _ := testEnv()
	env.Getenv = func(string) string { return "s3cretpassw0rd" }
	dir := imageDir(t, "27.2.0")
	fw := &fakeFW{host: "27.3", bootErr: errors.New("no room for another guest")}
	if code := Main(fw, env, provisionArgs(dir, "backroom", "Backroom Guest")); code != 1 || !strings.Contains(errb.String(), "no room") {
		t.Errorf("code %d, err %q", code, errb.String())
	}
	if booted(t, dir) {
		t.Error("a guest that never started must still be provisionable")
	}
}

// startSpy reads the image record at the moment the guest is started, which is
// what a crash during the start leaves behind, then fails the start with err.
type startSpy struct {
	*fakeFW
	t        *testing.T
	err      error
	recorded bool
}

func (s *startSpy) Boot(dir string, _ vzstore.Spec, _ string, _ func() error) (Machine, error) {
	s.recorded = booted(s.t, dir)
	return nil, s.err
}

func (s *startSpy) BootProvisioned(dir string, sp vzstore.Spec, _ Account) (Machine, error) {
	return s.Boot(dir, sp, "", nil)
}

func TestTheStartIsRecordedBeforeTheGuestStarts(t *testing.T) {
	notStarted := errors.New("no room for another guest")
	startedThenFailed := errors.Join(ErrStartedThenFailed, errors.New("no state events"))
	for _, c := range []struct {
		name, command string
		before        bool
		err           error
		after         bool
	}{
		{"provision, guest did not start", "provision", false, notStarted, false},
		{"provision, guest started", "provision", false, startedThenFailed, true},
		{"by hand, guest did not start", "prepare", false, notStarted, false},
		{"by hand, guest started", "prepare", false, startedThenFailed, true},
		{"by hand again, guest did not start", "prepare", true, notStarted, true},
	} {
		env, _, errb, _, _ := testEnv()
		env.Getenv = func(string) string { return "s3cretpassw0rd" }
		dir := imageDir(t, "27.2.0")
		if err := setBooted(dir, c.before); err != nil {
			t.Fatal(err)
		}
		args := provisionArgs(dir, "backroom", "Backroom Guest")
		if c.command == "prepare" {
			args = []string{"prepare", "--image", dir, "--share", t.TempDir()}
		}
		fw := &startSpy{fakeFW: &fakeFW{host: "27.3"}, t: t, err: c.err}
		if code := Main(fw, env, args); code != 1 {
			t.Errorf("%s: code %d, err %q", c.name, code, errb.String())
		}
		if !fw.recorded {
			t.Errorf("%s: the guest was started before the record was written", c.name)
		}
		if got := booted(t, dir); got != c.after {
			t.Errorf("%s: recorded as started %v, want %v", c.name, got, c.after)
		}
	}
}
