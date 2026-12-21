package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Default resource values applied when a field is omitted.
const (
	DefaultCPUs   = 2
	DefaultMemory = 2 * GiB
	DefaultDisk   = 20 * GiB
)

// Parse decodes and validates a definition. Unknown fields are rejected so
// typos fail loudly. Defaults are applied before validation.
func Parse(data []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &ValidationError{Problems: []string{"file is empty"}}
		}
		return nil, &ValidationError{Problems: []string{fmt.Sprintf("yaml: %v", err)}}
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Load reads, parses and validates the definition at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is the user-chosen config file
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	c, err := Parse(data)
	if err != nil {
		return nil, err
	}
	// Relative secret files are relative to the definition, not the cwd.
	c.absSecretFiles(filepath.Dir(path))
	return c, nil
}

func (c *Config) applyDefaults() {
	if c.Resources.CPUs == 0 {
		c.Resources.CPUs = DefaultCPUs
	}
	if c.Resources.Memory == 0 {
		c.Resources.Memory = DefaultMemory
	}
	if c.Resources.Disk == 0 {
		c.Resources.Disk = DefaultDisk
		c.Resources.DiskOmitted = true
	}
	for i := range c.Mounts {
		if c.Mounts[i].Mode == "" {
			c.Mounts[i].Mode = MountShare
		}
	}
	if r := c.Ready; r != nil {
		if r.Interval == 0 {
			r.Interval = Duration(DefaultReadyInterval)
		}
		if r.Timeout == 0 {
			r.Timeout = Duration(DefaultReadyTimeout)
		}
		if r.Retries == 0 {
			r.Retries = DefaultReadyRetries
		}
	}
	for i := range c.Ports {
		if c.Ports[i].Protocol == "" {
			c.Ports[i].Protocol = "tcp"
		}
	}
}
