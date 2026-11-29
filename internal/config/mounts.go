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
		if !IsGuestPath(m.Target) {
			add("mounts[%d].target: %q must be an absolute guest path (/dir, or C:\\dir for a Windows guest)", i, m.Target)
		} else if key := targetKey(m.Target); targets[key] {
			add("mounts[%d].target: duplicate target %q", i, m.Target)
		} else {
			targets[key] = true
		}
		switch m.Mode {
		case "", MountShare:
		case MountCopy:
			if m.ReadOnly {
				add("mounts[%d].readonly: only a share mount can be read-only; a copy is the guest's own", i)
			}
		default:
			add("mounts[%d].mode: %q must be share or copy", i, m.Mode)
		}
		if m.Owner != "" {
			if m.Mode != MountCopy {
				add("mounts[%d].owner: only a copy mount can set an owner; a share belongs to the host user", i)
			}
			if err := checkOwner(m.Owner); err != nil {
				add("mounts[%d].owner: %v", i, err)
			}
		}
	}
	return p
}

// IsGuestPath reports whether p is an absolute guest path: it starts with a
// slash, or is a Windows drive path such as C:\work or C:/work.
func IsGuestPath(p string) bool {
	return strings.HasPrefix(p, "/") || IsWindowsPath(p)
}

// IsWindowsPath reports whether p starts with a drive letter, a colon and a
// separator, which only a Windows guest has.
func IsWindowsPath(p string) bool {
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return false
	}
	c := p[0] | 0x20
	return c >= 'a' && c <= 'z'
}

// targetKey is the form two targets are compared in: Windows paths ignore
// case and the kind of separator.
func targetKey(p string) string {
	if IsWindowsPath(p) {
		return strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	}
	return p
}

// checkOwner accepts what chown takes as its owner argument, and nothing that
// it could read as an option or split into several arguments.
func checkOwner(o string) error {
	if strings.HasPrefix(o, "-") {
		return fmt.Errorf("%q must not start with a dash", o)
	}
	for _, r := range o {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("%q must not contain spaces or control characters", o)
		}
	}
	if strings.Count(o, ":") > 1 {
		return fmt.Errorf("%q is not a user or user:group", o)
	}
	return nil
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
