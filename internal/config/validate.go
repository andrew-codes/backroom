package config

import (
	"fmt"
	"regexp"
	"strings"
)

// ValidationError lists every problem found in a definition.
type ValidationError struct {
	Problems []string
}

// Error joins the problems into one message.
func (e *ValidationError) Error() string {
	return "invalid config: " + strings.Join(e.Problems, "; ")
}

var (
	vmNamePattern    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	imageNamePattern = regexp.MustCompile(`^[a-z0-9]+([._/-][a-z0-9]+)*$`)
	tagPattern       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	envNamePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	userPattern      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@\\-]*$`)
	winPathPattern   = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// Validate returns the problems with the reference, each prefixed with the
// image field it concerns. It returns nil when the reference is valid.
func (r ImageRef) Validate() []string {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }
	switch {
	case !imageNamePattern.MatchString(r.Name):
		add("image.name: %q must be lowercase letters, digits and . _ / - separators", r.Name)
	case r.Tag == "" && r.Digest == "":
		add("image: one of tag or digest is required")
	}
	if r.Tag != "" && !tagPattern.MatchString(r.Tag) {
		add("image.tag: %q is not a valid tag", r.Tag)
	}
	if r.Digest != "" && !digestPattern.MatchString(r.Digest) {
		add("image.digest: %q must be sha256: followed by 64 hex characters", r.Digest)
	}
	return p
}

// Validate checks the definition and returns a *ValidationError listing all
// problems, or nil when it is valid.
func (c *Config) Validate() error {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }

	if c.Version != CurrentVersion {
		add("version: must be %d, got %d", CurrentVersion, c.Version)
	}
	if !vmNamePattern.MatchString(c.Name) {
		add("name: %q must be lowercase letters, digits and dashes, 1-63 chars, not starting or ending with a dash", c.Name)
	}

	switch c.Backend {
	case "", BackendVZ, BackendHyperV, BackendQEMU:
	default:
		add("backend: %q must be one of vz, hyperv or qemu", c.Backend)
	}

	p = append(p, c.Image.Validate()...)

	if c.Resources.CPUs < 1 || c.Resources.CPUs > 256 {
		add("resources.cpus: must be between 1 and 256, got %d", c.Resources.CPUs)
	}
	if c.Resources.Memory < 256*MiB {
		add("resources.memory: must be at least 256MiB, got %s", c.Resources.Memory)
	}
	if c.Resources.Disk < GiB {
		add("resources.disk: must be at least 1GiB, got %s", c.Resources.Disk)
	}

	targets := map[string]bool{}
	for i, m := range c.Mounts {
		if m.Source == "" {
			add("mounts[%d].source: required", i)
		}
		if !strings.HasPrefix(m.Target, "/") {
			add("mounts[%d].target: %q must be an absolute guest path", i, m.Target)
		} else if targets[m.Target] {
			add("mounts[%d].target: duplicate target %q", i, m.Target)
		}
		targets[m.Target] = true
	}

	seenPorts := map[string]bool{}
	for i, pt := range c.Ports {
		if pt.Host < 1 || pt.Host > 65535 {
			add("ports[%d].host: must be 1-65535, got %d", i, pt.Host)
		}
		if pt.Guest < 1 || pt.Guest > 65535 {
			add("ports[%d].guest: must be 1-65535, got %d", i, pt.Guest)
		}
		if pt.Protocol != "tcp" && pt.Protocol != "udp" {
			add("ports[%d].protocol: must be tcp or udp, got %q", i, pt.Protocol)
		}
		key := fmt.Sprintf("%s/%d", pt.Protocol, pt.Host)
		if seenPorts[key] {
			add("ports[%d]: host port %s is forwarded twice", i, key)
		}
		seenPorts[key] = true
	}

	steps := map[string]bool{}
	for i, s := range c.Provision {
		if strings.TrimSpace(s.Name) == "" {
			add("provision[%d].name: required", i)
		} else if steps[s.Name] {
			add("provision[%d].name: duplicate step name %q", i, s.Name)
		}
		steps[s.Name] = true
		if strings.TrimSpace(s.Run) == "" {
			add("provision[%d].run: required", i)
		}
		if s.Timeout < 0 {
			add("provision[%d].timeout: must not be negative", i)
		}
	}

	p = append(p, c.validateExec()...)

	if len(p) > 0 {
		return &ValidationError{Problems: p}
	}
	return nil
}

// validateExec checks secrets, env, workdir and user.
func (c *Config) validateExec() []string {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }

	for k := range c.Env {
		if !envNamePattern.MatchString(k) {
			add("env: %q is not a valid variable name", k)
		}
	}
	names := map[string]bool{}
	for i, s := range c.Secrets {
		switch {
		case !envNamePattern.MatchString(s.Name):
			add("secrets[%d].name: %q is not a valid variable name", i, s.Name)
		case names[s.Name]:
			add("secrets[%d].name: duplicate secret %q", i, s.Name)
		}
		names[s.Name] = true
		if _, ok := c.Env[s.Name]; ok {
			add("secrets[%d].name: %q is also set in env; a secret must not be written in the file", i, s.Name)
		}
		switch {
		case s.FromEnv == "" && s.FromFile == "":
			add("secrets[%d]: one of from_env or from_file is required", i)
		case s.FromEnv != "" && s.FromFile != "":
			add("secrets[%d]: from_env and from_file are mutually exclusive", i)
		case s.FromEnv != "" && !envNamePattern.MatchString(s.FromEnv):
			add("secrets[%d].from_env: %q is not a valid variable name", i, s.FromEnv)
		}
	}
	if w := c.Workdir; w != "" && !strings.HasPrefix(w, "/") && !winPathPattern.MatchString(w) {
		add("workdir: %q must be an absolute guest path", w)
	}
	if c.User != "" && !userPattern.MatchString(c.User) {
		add("user: %q must be a user name or numeric id", c.User)
	}
	return p
}
