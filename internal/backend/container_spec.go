package backend

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/andrew-codes/backroom/internal/config"
)

// What backroom remembers about a container VM, next to the container the tool
// keeps: the definition's parts the tool does not hold (exec defaults,
// provision, copy mounts), what has been done once, and the snapshots. It
// lives at <home>/container/<id>/spec.json. A container the tool has but this
// store lacks is not a backroom VM, so Status and List never report it.

const containerSpecFile = "spec.json"

// containerSpec is the stored record of one VM.
type containerSpec struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	// Image is the reference the definition names; Current is what the
	// container is built from now (Image, a snapshot image or a clone base).
	Image   string `json:"image"`
	Current string `json:"current"`
	// Flags are the `container create` flags that shape the container (cpus,
	// memory, mounts), so a restore or a clone can build it again.
	Flags []string `json:"flags"`
	// Publish are the host port forwards. A restore keeps them; a clone does
	// not, so branches never contend for host ports.
	Publish   []string            `json:"publish,omitempty"`
	Exec      config.ExecDefaults `json:"exec,omitzero"`
	Provision []config.Provision  `json:"provision,omitempty"`
	Copies    []vmMount           `json:"copies,omitempty"`
	// Started is set by the first Start, so a never-started VM reads as created.
	Started     bool                `json:"started,omitempty"`
	Copied      bool                `json:"copied,omitempty"`
	Provisioned bool                `json:"provisioned,omitempty"`
	Snapshots   []containerSnapshot `json:"snapshots,omitempty"`
	// Owned are the images this VM created (snapshots, a clone base); Delete
	// removes them.
	Owned []string `json:"owned,omitempty"`
}

// containerSnapshot is one named image of the VM's filesystem.
type containerSnapshot struct {
	Name        string    `json:"name"`
	Image       string    `json:"image"`
	Created     time.Time `json:"created"`
	Started     bool      `json:"started,omitempty"`
	Copied      bool      `json:"copied,omitempty"`
	Provisioned bool      `json:"provisioned,omitempty"`
}

var containerNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// validContainerName reports whether s can be both a path element and a
// container id: lower case letters, digits, '.', '_' and '-'.
func validContainerName(s string) bool { return containerNameRE.MatchString(s) }

var containerSnapRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

type containerStore struct{ root string }

func (s containerStore) dir(id string) string { return filepath.Join(s.root, id) }

func (s containerStore) load(id string) (containerSpec, error) {
	var sp containerSpec
	if !validContainerName(id) {
		return sp, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	b, err := os.ReadFile(filepath.Join(s.dir(id), containerSpecFile))
	if errors.Is(err, os.ErrNotExist) {
		return sp, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if err != nil {
		return sp, err
	}
	if err := json.Unmarshal(b, &sp); err != nil {
		return sp, fmt.Errorf("read %s: %w", filepath.Join(s.dir(id), containerSpecFile), err)
	}
	return sp, nil
}

func (s containerStore) save(sp containerSpec) error {
	if err := os.MkdirAll(s.dir(sp.ID), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(sp, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir(sp.ID), containerSpecFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir(sp.ID), containerSpecFile))
}

func (s containerStore) remove(id string) error { return os.RemoveAll(s.dir(id)) }

// ids lists the stored VMs, sorted by name.
func (s containerStore) ids() ([]string, error) {
	entries, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.dir(e.Name()), containerSpecFile)); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}
