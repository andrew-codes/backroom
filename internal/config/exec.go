package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Secret is an environment variable for exec whose value is read from the host
// at run time. Exactly one of FromEnv and FromFile is set. Only the reference
// is ever stored; the value is never written to a file or a log.
type Secret struct {
	Name     string `yaml:"name" json:"name"`
	FromEnv  string `yaml:"from_env,omitempty" json:"from_env,omitempty"`
	FromFile string `yaml:"from_file,omitempty" json:"from_file,omitempty"`
}

// ExecDefaults are the definition's defaults for exec. A driver persists it
// with the VM so exec needs no definition file. It holds secret references,
// never secret values.
type ExecDefaults struct {
	Env     map[string]string `json:"env,omitempty"`
	Workdir string            `json:"workdir,omitempty"`
	User    string            `json:"user,omitempty"`
	Secrets []Secret          `json:"secrets,omitempty"`
}

// ExecDefaults returns the exec defaults of the definition.
func (c *Config) ExecDefaults() ExecDefaults {
	return ExecDefaults{Env: c.Env, Workdir: c.Workdir, User: c.User, Secrets: c.Secrets}
}

// IsZero reports whether no default is set.
func (d ExecDefaults) IsZero() bool {
	return len(d.Env) == 0 && d.Workdir == "" && d.User == "" && len(d.Secrets) == 0
}

// SecretSource reads secret values from the host. The zero value uses the
// process environment and the file system.
type SecretSource struct {
	LookupEnv func(string) (string, bool)
	ReadFile  func(string) ([]byte, error)
}

// Resolve reads the value of every secret and returns them by name. Errors
// name the secret and its source but never a value.
func (d ExecDefaults) Resolve(src SecretSource) (map[string]string, error) {
	if len(d.Secrets) == 0 {
		return nil, nil
	}
	lookup, read := src.LookupEnv, src.ReadFile
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if read == nil {
		read = os.ReadFile
	}
	out := make(map[string]string, len(d.Secrets))
	var missing []string
	for _, s := range d.Secrets {
		switch {
		case s.FromEnv != "":
			v, ok := lookup(s.FromEnv)
			if !ok {
				missing = append(missing, fmt.Sprintf("secret %s: host environment variable %s is not set", s.Name, s.FromEnv))
				continue
			}
			out[s.Name] = v
		case s.FromFile != "":
			b, err := read(s.FromFile)
			if err != nil {
				missing = append(missing, fmt.Sprintf("secret %s: %v", s.Name, err))
				continue
			}
			// A trailing newline is an editor artifact, not part of the secret.
			b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
			out[s.Name] = string(b)
		default:
			missing = append(missing, fmt.Sprintf("secret %s: no source", s.Name))
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("resolve secrets: %s", strings.Join(missing, "; "))
	}
	return out, nil
}

// absSecretFiles makes relative from_file paths absolute against dir, so exec
// finds the same file no matter where it runs.
func (c *Config) absSecretFiles(dir string) {
	for i := range c.Secrets {
		if f := c.Secrets[i].FromFile; f != "" && !filepath.IsAbs(f) {
			c.Secrets[i].FromFile = filepath.Join(dir, f)
		}
	}
}
