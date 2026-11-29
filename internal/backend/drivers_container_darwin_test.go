//go:build darwin

package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/paths"
)

func TestContainerDriverIsOptionalOnDarwin(t *testing.T) {
	t.Setenv(paths.EnvHome, t.TempDir())
	t.Setenv(EnvContainer, "")
	t.Setenv("PATH", t.TempDir()) // no container tool
	f, ok := optionalDrivers()[config.BackendContainer]
	if !ok {
		t.Fatal("the container driver must be offered on macOS")
	}
	b, err := f()
	if err != nil || b.Name() != "container" {
		t.Fatalf("%v, %v", b, err)
	}
	// With no tool and no VMs, the driver must not get in the router's way.
	if _, err := b.Status(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("status = %v", err)
	}
	if got, err := b.List(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("list = %v, %v", got, err)
	}
	if _, err := b.Create(context.Background(), CreateSpec{Config: testContainerConfig("dev")}); err == nil {
		t.Fatal("create without the tool must fail with the install hint")
	}
}

func TestContainerDriverNeedsAHome(t *testing.T) {
	t.Setenv(paths.EnvHome, "")
	t.Setenv("HOME", "")
	if _, err := containerDrivers()[config.BackendContainer](); err == nil {
		t.Skip("this host has a home directory without HOME")
	}
}
