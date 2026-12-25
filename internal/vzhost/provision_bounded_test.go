package vzhost

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/andrew-codes/backroom/internal/vzstore"
)

// The intent behind these tests, checked over every case up to a bound: macOS is
// asked to create the guest's account only on macOS 27 or newer on both sides,
// only after the user's own license flag, only on an image that never started,
// and never under the host account's name.

// provisionSpy records each start with provisioning and fails it, so that no
// case leaves a guest running.
type provisionSpy struct {
	*fakeFW
	starts int
}

var errSpyStop = errors.New("spy: not starting")

func (s *provisionSpy) BootProvisioned(string, vzstore.Spec, Account) (Machine, error) {
	s.starts++
	return nil, errSpyStop
}

func TestProvisioningStartsOnlyWhenEveryConditionHolds(t *testing.T) {
	hosts := []string{"", "26.6", "27.0", "27.3.1", "28.0"}
	guests := []string{"", "26.6.0", "27.0", "28.1"}
	flags := []bool{false, true}
	users := []string{"backroom", "pat", "root", ""}
	fullNames := []string{"Backroom Guest", "pat", "Pat Doe", "PAT DOE", ""}
	passwords := []string{"", "s3cretpassw0rd"}

	for _, guestVersion := range guests {
		for _, started := range flags {
			dir := imageDir(t, guestVersion)
			if started {
				if err := setBooted(dir, true); err != nil {
					t.Fatal(err)
				}
			}
			for _, host := range hosts {
				for _, accepted := range flags {
					for _, user := range users {
						for _, fullName := range fullNames {
							for _, password := range passwords {
								env, _, errb, _, _ := testEnv()
								env.HostUser, env.HostFullName = "pat", "Pat Doe"
								env.Getenv = func(string) string { return password }
								fw := &provisionSpy{fakeFW: &fakeFW{host: host}}
								args := []string{"provision", "--image", dir, "--user", user, "--full-name", fullName}
								if accepted {
									args = append(args, "--accept-macos-license")
								}
								want := 0
								if slices.Contains([]string{"27.0", "27.3.1", "28.0"}, host) &&
									slices.Contains([]string{"27.0", "28.1"}, guestVersion) &&
									!started && accepted && user == "backroom" && fullName == "Backroom Guest" && password != "" {
									want = 1
								}
								Main(fw, env, args)
								if fw.starts != want {
									t.Fatalf("host %q guest %q started %v accepted %v user %q full name %q password set %v: %d starts, want %d: %s",
										host, guestVersion, started, accepted, user, fullName, password != "", fw.starts, want, errb.String())
								}
							}
						}
					}
				}
			}
		}
	}
}

func TestAnImageThatStartedOnceIsNeverProvisionedAgain(t *testing.T) {
	const (
		withoutFlag = iota
		failsToStart
		provisions
		byHand
		events
	)
	// Every sequence of four events on one image.
	for n := range events * events * events * events {
		sequence := []int{n % events, n / events % events, n / events / events % events, n / events / events / events}
		dir := imageDir(t, "27.2.0")
		share := filepath.Dir(dir)
		everStarted := false
		for step, event := range sequence {
			env, _, errb, _, _ := testEnv()
			env.Stdout = &syncBuffer{}
			env.Getenv = func(string) string { return "s3cretpassw0rd" }
			env.LeaseFile = filepath.Join(dir, "leases")
			fw := &fakeFW{host: "27.3"}
			args := provisionArgs(dir, "backroom", "Backroom Guest")
			switch event {
			case withoutFlag:
				args = args[:len(args)-1]
			case failsToStart:
				fw.bootErr = errors.New("no room for another guest")
			case byHand:
				args = []string{"prepare", "--image", dir, "--share", share}
			}
			Main(fw, env, args)
			if fw.account != nil && everStarted {
				t.Fatalf("sequence %v step %d: provisioned an image that had started: %s", sequence, step, errb.String())
			}
			started := event == byHand || (event == provisions && !everStarted)
			if got := fw.machine != nil; event == provisions && got != started {
				t.Fatalf("sequence %v step %d: guest started %v, want %v: %s", sequence, step, got, started, errb.String())
			}
			everStarted = everStarted || started
			if booted(t, dir) != everStarted {
				t.Fatalf("sequence %v step %d: recorded as started %v, want %v: %s", sequence, step, !everStarted, everStarted, errb.String())
			}
		}
	}
}
