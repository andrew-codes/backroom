package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// hostEnv looks up host environment variables for mount sources. Tests replace
// it.
var hostEnv = os.LookupEnv

// sourceVars returns the variable names a mount source refers to, or the
// first syntax error. $$ is a literal dollar sign.
func sourceVars(src string) ([]string, error) {
	var names []string
	err := scanSource(src, func(name string) (string, error) {
		names = append(names, name)
		return "", nil
	})
	return names, err
}

// ExpandSource replaces $VAR and ${VAR} in a mount source with host
// environment values. A reference to an undefined or empty variable is an
// error that names the variable. Only names are ever reported, never values.
func ExpandSource(src string, lookup func(string) (string, bool)) (string, error) {
	var b strings.Builder
	err := scanSourceTo(src, &b, func(name string) (string, error) {
		v, ok := lookup(name)
		switch {
		case !ok:
			return "", fmt.Errorf("variable %s is not defined on the host", name)
		case v == "":
			return "", fmt.Errorf("variable %s is empty on the host", name)
		}
		return v, nil
	})
	if err != nil {
		return "", err
	}
	return b.String(), nil
}

// scanSource walks src and calls resolve for each variable reference.
func scanSource(src string, resolve func(string) (string, error)) error {
	return scanSourceTo(src, nil, resolve)
}

func scanSourceTo(src string, out *strings.Builder, resolve func(string) (string, error)) error {
	w := func(s string) {
		if out != nil {
			out.WriteString(s)
		}
	}
	for i := 0; i < len(src); i++ {
		if src[i] != '$' {
			w(src[i : i+1])
			continue
		}
		rest := src[i+1:]
		var name string
		switch {
		case strings.HasPrefix(rest, "$"):
			w("$")
			i++
			continue
		case strings.HasPrefix(rest, "{"):
			end := strings.IndexByte(rest, '}')
			if end < 0 {
				return errors.New("unterminated ${")
			}
			name = rest[1:end]
			i += end + 1
		default:
			n := 0
			for n < len(rest) && isNameByte(rest[n], n == 0) {
				n++
			}
			name = rest[:n]
			i += n
		}
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("%q is not a valid variable reference (write $$ for a literal $)", "$"+name)
		}
		v, err := resolve(name)
		if err != nil {
			return err
		}
		w(v)
	}
	return nil
}

func isNameByte(c byte, first bool) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || !first && c >= '0' && c <= '9'
}

// ResolveSource expands the mount source against the host environment and
// returns it as an absolute path.
func (m Mount) ResolveSource() (string, error) {
	src, err := ExpandSource(m.Source, hostEnv)
	if err != nil {
		return "", fmt.Errorf("mount source %q: %w", m.Source, err)
	}
	return filepath.Abs(src)
}

// validateMounts checks every mount. Secrets are never expanded into a source:
// the expanded path is stored with the VM and shown in errors.
func (c *Config) validateMounts() []string {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }
	secret := map[string]bool{}
	for _, s := range c.Secrets {
		secret[s.Name] = true
		if s.FromEnv != "" {
			secret[s.FromEnv] = true
		}
	}
	targets := map[string]bool{}
	for i, m := range c.Mounts {
		if m.Source == "" {
			add("mounts[%d].source: required", i)
		} else {
			names, err := sourceVars(m.Source)
			if err != nil {
				add("mounts[%d].source: %v", i, err)
			}
			usesSecret := false
			for _, n := range names {
				if secret[n] {
					usesSecret = true
					add("mounts[%d].source: %s is a secret and must not be expanded into a path", i, n)
				}
			}
			if err == nil && !usesSecret {
				if _, err := ExpandSource(m.Source, hostEnv); err != nil {
					add("mounts[%d].source: %v", i, err)
				}
			}
		}
		if !strings.HasPrefix(m.Target, "/") {
			add("mounts[%d].target: %q must be an absolute guest path", i, m.Target)
		} else if targets[m.Target] {
			add("mounts[%d].target: duplicate target %q", i, m.Target)
		}
		targets[m.Target] = true
		switch m.Mode {
		case "", MountShare:
		case MountCopy:
			if m.ReadOnly {
				add("mounts[%d].readonly: only a share mount can be read-only; a copy is the guest's own", i)
			}
		default:
			add("mounts[%d].mode: %q must be share or copy", i, m.Mode)
		}
	}
	return p
}

// validatePorts checks bounds, matching lengths and overlaps per protocol.
func (c *Config) validatePorts() []string {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }
	type claim struct {
		r PortRange
		i int
	}
	taken := map[string][]claim{}
	for i, pt := range c.Ports {
		hp := pt.Host.validate(fmt.Sprintf("ports[%d].host", i))
		gp := pt.Guest.validate(fmt.Sprintf("ports[%d].guest", i))
		p = append(p, hp...)
		p = append(p, gp...)
		if pt.Protocol != "tcp" && pt.Protocol != "udp" {
			add("ports[%d].protocol: must be tcp or udp, got %q", i, pt.Protocol)
		}
		if len(hp) > 0 || len(gp) > 0 {
			continue
		}
		if pt.Host.Len() != pt.Guest.Len() {
			add("ports[%d]: host %s has %d ports but guest %s has %d; the ranges must be the same length", i, pt.Host, pt.Host.Len(), pt.Guest, pt.Guest.Len())
			continue
		}
		for _, o := range taken[pt.Protocol] {
			if pt.Host.Start <= o.r.End && o.r.Start <= pt.Host.End {
				add("ports[%d]: host %s/%s overlaps ports[%d] (%s)", i, pt.Protocol, pt.Host, o.i, o.r)
			}
		}
		taken[pt.Protocol] = append(taken[pt.Protocol], claim{pt.Host, i})
	}
	return p
}
