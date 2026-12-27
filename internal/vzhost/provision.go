package vzhost

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

// Setup without clicks uses Apple's guest provisioning, which creates the first
// account while the guest starts. It needs macOS 27 on the host and in the
// guest, and applies only on the first start after the restore. It also stands
// for the Agree button of Setup Assistant, so it never happens without the
// user's own license flag.

// LicenseURL is where Apple publishes its software license agreements.
const LicenseURL = "https://www.apple.com/legal/sla/"

// PasswordEnv carries the guest account's password to `provision`, so that it
// is not on a command line other users of the Mac can read.
const PasswordEnv = "BACKROOM_GUEST_PASSWORD" //nolint:gosec // the variable's name, not a password

const licenseFlag = "accept-macos-license"

// The two ways `setup-way` prints.
const (
	wayNoClicks = "no-clicks"
	wayByHand   = "by-hand"
)

// provisioningMajor is the first macOS major version with guest provisioning.
const provisioningMajor = 27

// Account is the first account of a provisioned guest.
type Account struct {
	FullName, User, Password string
}

// The user name is also an ssh login, so it may not start with a dash.
var userName = regexp.MustCompile(`^[a-z_][a-z0-9._-]{0,30}$`)

func majorVersion(v string) int {
	s, _, _ := strings.Cut(v, ".")
	n, _ := strconv.Atoi(s)
	return n
}

// byHandReason says why img cannot be set up without clicks on a host running
// macOS host, or "" when it can.
func byHandReason(host string, img vzstore.Image) string {
	switch {
	case majorVersion(host) < provisioningMajor:
		return fmt.Sprintf("this Mac runs macOS %s; setup without clicks needs macOS %d or newer", host, provisioningMajor)
	case img.OSVersion == "":
		return "the image does not record its macOS version; pull it again to set it up without clicks"
	case majorVersion(img.OSVersion) < provisioningMajor:
		return fmt.Sprintf("the image is macOS %s; setup without clicks needs macOS %d or newer in the guest", img.OSVersion, provisioningMajor)
	}
	return ""
}

// noClicksCheck refuses a setup without clicks that must not or cannot happen.
func noClicksCheck(img vzstore.Image, accepted bool) error {
	if img.Booted {
		return errors.New("this image has already been started, and macOS creates the account only on the first start after the restore: remove the image and pull it again, or set it up with --by-hand")
	}
	if !accepted {
		return fmt.Errorf("setting up macOS without clicks accepts Apple's macOS license for this guest. Read it at %s and, if you accept it, run again with --%s (or with --by-hand, to agree in Setup Assistant yourself)", LicenseURL, licenseFlag)
	}
	return nil
}

func readImage(dir string) (img vzstore.Image, err error) {
	err = vzstore.ReadJSON(filepath.Join(dir, vzstore.ImageFile), &img)
	return img, err
}

// ErrStartedThenFailed marks a boot error that came after the guest started.
var ErrStartedThenFailed = errors.New("the guest started and was powered off")

func setBooted(dir string, booted bool) error {
	img, err := readImage(dir)
	if err != nil {
		return err
	}
	img.Booted = booted
	return vzstore.WriteJSON(filepath.Join(dir, vzstore.ImageFile), img)
}

type bootFunc = func(dir string, sp vzstore.Spec) (Machine, error)

// recordingStart records that the base image in dir has been started, which
// spends its only chance of being provisioned. The record is written before the
// start, so that a crash in between cannot leave a started image looking new,
// and is taken back only when the guest did not start.
func recordingStart(boot bootFunc) bootFunc {
	return func(dir string, sp vzstore.Spec) (Machine, error) {
		img, err := readImage(dir)
		// An image directory without image.json has nothing to record.
		if errors.Is(err, os.ErrNotExist) {
			return boot(dir, sp)
		}
		if err != nil {
			return nil, err
		}
		if err := setBooted(dir, true); err != nil {
			return nil, err
		}
		m, err := boot(dir, sp)
		if err != nil && !img.Booted && !errors.Is(err, ErrStartedThenFailed) {
			err = errors.Join(err, setBooted(dir, false))
		}
		return m, err
	}
}

// cmdSetupWay prints which way the image at --image is set up on this Mac, and
// fails when that way is without clicks and it must not go ahead.
func cmdSetupWay(fw Framework, env Env, args []string) error {
	fs := newFlags("setup-way", Env{Stderr: io.Discard})
	image := fs.String("image", "", "base image directory")
	accepted := fs.Bool(licenseFlag, false, "you accept Apple's macOS license for this guest")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *image == "" {
		return errors.New("setup-way: --image is required")
	}
	img, err := readImage(*image)
	if err != nil {
		return err
	}
	host, err := fw.HostVersion()
	if err != nil {
		return fmt.Errorf("host macOS version: %w", err)
	}
	if reason := byHandReason(host, img); reason != "" {
		_, err = fmt.Fprintf(env.Stdout, "%s: %s\n", wayByHand, reason)
		return err
	}
	if err := noClicksCheck(img, *accepted); err != nil {
		return err
	}
	_, err = fmt.Fprintln(env.Stdout, wayNoClicks)
	return err
}

func checkAccount(env Env, a Account) error {
	switch {
	case !userName.MatchString(a.User):
		return fmt.Errorf("provision: user name %q: want lower-case letters, digits, dot, dash or underscore, at most 31, not starting with a digit, dot or dash", a.User)
	case a.User == "root":
		return errors.New("provision: the guest account cannot be root")
	case strings.EqualFold(a.User, env.HostUser):
		return fmt.Errorf("provision: user name %q is this Mac's account name; choose another with --user", a.User)
	case a.FullName == "":
		return errors.New("provision: the full name is empty")
	case strings.EqualFold(a.FullName, env.HostUser), strings.EqualFold(a.FullName, env.HostFullName):
		return fmt.Errorf("provision: full name %q is this Mac's account name; choose another with --full-name", a.FullName)
	case a.Password == "":
		return fmt.Errorf("provision: set the guest password in %s", PasswordEnv)
	}
	return nil
}

// cmdProvision starts a freshly restored base image with no window, creating
// its first account, and prints the guest's address once it has one. The guest
// then runs until it is shut down, which ends the process.
func cmdProvision(fw Framework, env Env, args []string) error {
	fs := newFlags("provision", Env{Stderr: io.Discard})
	image := fs.String("image", "", "base image directory")
	user := fs.String("user", "", "guest account's user name")
	fullName := fs.String("full-name", "", "guest account's full name")
	accepted := fs.Bool(licenseFlag, false, "you accept Apple's macOS license for this guest")
	cpus := fs.Uint("cpus", 4, "cpus")
	memGiB := fs.Uint64("memory-gib", 8, "memory in GiB")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *image == "" {
		return errors.New("provision: --image is required")
	}
	img, err := readImage(*image)
	if err != nil {
		return err
	}
	host, err := fw.HostVersion()
	if err != nil {
		return fmt.Errorf("host macOS version: %w", err)
	}
	if reason := byHandReason(host, img); reason != "" {
		return fmt.Errorf("provision: %s", reason)
	}
	if err := noClicksCheck(img, *accepted); err != nil {
		return err
	}
	account := Account{FullName: *fullName, User: *user, Password: env.Getenv(PasswordEnv)}
	if err := checkAccount(env, account); err != nil {
		return err
	}
	// A fixed address lets us find the guest among the NAT leases.
	sp := vzstore.Spec{
		ID: "provision", Name: "provision", CPUs: *cpus, Memory: *memGiB << 30,
		Width: 1920, Height: 1080, PPI: 144, MAC: vzstore.NewMAC(),
	}
	specPath := filepath.Join(*image, vzstore.SpecFile)
	if err := vzstore.WriteJSON(specPath, sp); err != nil {
		return err
	}
	defer func() { _ = os.Remove(specPath) }()
	return run(fw, env, guest{
		dir:        *image,
		firstStart: true,
		remove:     []string{specPath},
		boot: func(dir string, sp vzstore.Spec) (Machine, error) {
			return fw.BootProvisioned(dir, sp, account)
		},
		started: func(m Machine) {
			go printAddress(env, LeaseResolver(env.leaseFile(), sp.MAC), m.Stopped())
		},
	})
}

// printAddress prints the guest's address once the DHCP leases name it.
func printAddress(env Env, address func() (string, error), stopped <-chan struct{}) {
	tick := time.NewTicker(env.Poll)
	defer tick.Stop()
	for {
		if ip, err := address(); err == nil {
			_, _ = fmt.Fprintf(env.Stdout, "address: %s\n", ip)
			return
		}
		select {
		case <-stopped:
			return
		case <-tick.C:
		}
	}
}
