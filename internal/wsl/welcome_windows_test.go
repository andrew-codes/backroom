package wsl

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// The first distro registered on a WSL that never ran makes WSL open its
// welcome window, unless OOBEComplete is set (decision 0050). These run
// markWelcomeSeen against a scratch key of the real registry, never WSL's own.
func TestMarkWelcomeSeen(t *testing.T) {
	for _, tc := range []struct {
		name string
		// before is the value before the call; nil means absent.
		before any
		want   uint64
	}{
		{name: "absent", before: nil, want: 1},
		{name: "zero", before: uint32(0), want: 1},
		{name: "set", before: uint32(1), want: 1},
		// WSL treats any non-zero value as set; one the user chose stays.
		{name: "other non-zero", before: uint32(2), want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := scratchKey(t)
			k, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := tc.before.(uint32); ok {
				err = k.SetDWordValue(welcomeValue, v)
			}
			_ = k.Close()
			if err != nil {
				t.Fatal(err)
			}

			if err := markWelcomeSeen(registry.CURRENT_USER, path); err != nil {
				t.Fatal(err)
			}
			if got := readWelcome(t, path); got != tc.want {
				t.Errorf("%s = %d, want %d", welcomeValue, got, tc.want)
			}
		})
	}
}

// WSL's key does not exist until WSL writes to it; the flag still lands.
func TestMarkWelcomeSeenCreatesTheKey(t *testing.T) {
	path := scratchKey(t)
	if err := markWelcomeSeen(registry.CURRENT_USER, path); err != nil {
		t.Fatal(err)
	}
	if got := readWelcome(t, path); got != 1 {
		t.Errorf("%s = %d, want 1", welcomeValue, got)
	}
}

// scratchKey is a key path under HKEY_CURRENT_USER that no one else uses. It
// does not exist yet and is deleted when the test ends.
func scratchKey(t *testing.T) string {
	t.Helper()
	path := fmt.Sprintf(`Software\backroom-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		if err := registry.DeleteKey(registry.CURRENT_USER, path); err != nil && !errors.Is(err, registry.ErrNotExist) {
			t.Errorf("delete scratch key: %v", err)
		}
	})
	return path
}

func readWelcome(t *testing.T, path string) uint64 {
	t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Close() }()
	v, typ, err := k.GetIntegerValue(welcomeValue)
	if err != nil {
		t.Fatalf("read %s: %v", welcomeValue, err)
	}
	if typ != registry.DWORD {
		t.Errorf("%s has type %d, want REG_DWORD", welcomeValue, typ)
	}
	return v
}
