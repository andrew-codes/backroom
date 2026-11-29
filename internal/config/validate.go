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
	imageNamePattern = regexp.MustCompile(`^((\[[0-9a-f:.]+\]|[a-z0-9]+([._-][a-z0-9]+)*):[0-9]{1,5}/)?[a-z0-9]+(([._/]|__|-+)[a-z0-9]+)*$`)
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
		add("image.name: %q must be lowercase letters, digits and . _ / - separators, optionally after a host:port/ prefix", r.Name)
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
	case "", BackendVZ, BackendHyperV, BackendQEMU, BackendContainer, BackendFirecracker, BackendWSL2, BackendVirtualBox, BackendVMware, BackendUTM, BackendProxmox, BackendLibvirt:
	default:
		add("backend: %q must be one of vz, hyperv, qemu, container, firecracker, wsl2, virtualbox, vmware, utm, proxmox or libvirt", c.Backend)
	}

	switch c.Network.Mode {
	case "", NetworkNAT, NetworkNone:
	default:
		add("network.mode: %q must be none or nat", c.Network.Mode)
	}
	if c.Network.Mode == NetworkNone && len(c.Ports) > 0 {
		add("ports: port forwards need a network; remove them or set network.mode to nat")
	}

	p = append(p, c.Display.Validate()...)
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

	p = append(p, c.validateMounts()...)
	p = append(p, c.validatePorts()...)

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
		switch s.Shell {
		case "", ShellSh, ShellBash, ShellPowerShell, ShellCmd:
		default:
			add("provision[%d].shell: %q must be sh, bash, powershell or cmd", i, s.Shell)
		}
		if s.User != "" && !userPattern.MatchString(s.User) {
			add("provision[%d].user: %q must be a user name or numeric id", i, s.User)
		}
		if s.Timeout < 0 {
			add("provision[%d].timeout: must not be negative", i)
		}
	}

	p = append(p, c.validateExec()...)
	p = append(p, c.validateLifecycle()...)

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

// validateLifecycle checks the ready probe and stop_timeout.
func (c *Config) validateLifecycle() []string {
	var p []string
	add := func(msg string) { p = append(p, msg) }

	if c.StopTimeout < 0 {
		add("stop_timeout: must not be negative")
	}
	if r := c.Ready; r != nil {
		if len(r.Command) == 0 || strings.TrimSpace(r.Command[0]) == "" {
			add("ready.command: required, the argv to run in the guest")
		}
		if r.Interval < 0 {
			add("ready.interval: must not be negative")
		}
		if r.Timeout < 0 {
			add("ready.timeout: must not be negative")
		}
		if r.Retries < 0 {
			add("ready.retries: must not be negative")
		}
	}
	return p
}
