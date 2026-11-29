package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxPortRange is the most ports one `ports` entry may forward. A range is
// expanded into one host forward per port, so an unbounded one would make a
// huge command line.
const MaxPortRange = 1024

// PortRange is one TCP or UDP port or an inclusive range of ports. In YAML and
// JSON it is a number ("8080") or a "first-last" string ("8000-8010"). A
// single port has End equal to Start.
type PortRange struct {
	Start int
	End   int
}

// Single returns the range holding just port p.
func Single(p int) PortRange { return PortRange{Start: p, End: p} }

// Len is the number of ports in the range.
func (r PortRange) Len() int { return r.End - r.Start + 1 }

// String renders "8080" for one port and "8000-8010" for a range.
func (r PortRange) String() string {
	if r.End == r.Start {
		return strconv.Itoa(r.Start)
	}
	return fmt.Sprintf("%d-%d", r.Start, r.End)
}

// ParsePortRange parses "8080" or "8000-8010". It checks the syntax only;
// Config.Validate checks bounds and overlaps.
func ParsePortRange(s string) (PortRange, error) {
	first, last, isRange := strings.Cut(strings.TrimSpace(s), "-")
	start, err := strconv.Atoi(first)
	if err != nil {
		return PortRange{}, fmt.Errorf("invalid port %q: want a number or a range such as 8000-8010", s)
	}
	if !isRange {
		return Single(start), nil
	}
	end, err := strconv.Atoi(last)
	if err != nil {
		return PortRange{}, fmt.Errorf("invalid port range %q: want first-last such as 8000-8010", s)
	}
	return PortRange{Start: start, End: end}, nil
}

// MarshalYAML renders a single port as a number and a range as a string.
func (r PortRange) MarshalYAML() (any, error) {
	if r.End == r.Start {
		return r.Start, nil
	}
	return r.String(), nil
}

// UnmarshalYAML parses a number or a "first-last" string.
func (r *PortRange) UnmarshalYAML(n *yaml.Node) error {
	var raw string
	if err := n.Decode(&raw); err != nil {
		return err
	}
	v, err := ParsePortRange(raw)
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// MarshalJSON renders a single port as a number and a range as a string, so
// records written before ranges existed still read back.
func (r PortRange) MarshalJSON() ([]byte, error) {
	if r.End == r.Start {
		return []byte(strconv.Itoa(r.Start)), nil
	}
	return []byte(strconv.Quote(r.String())), nil
}

// UnmarshalJSON parses a number or a "first-last" string.
func (r *PortRange) UnmarshalJSON(data []byte) error {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch v := raw.(type) {
	case float64:
		if v != float64(int(v)) {
			return fmt.Errorf("invalid port %s: want a whole number", data)
		}
		*r = Single(int(v))
	case string:
		p, err := ParsePortRange(v)
		if err != nil {
			return err
		}
		*r = p
	default:
		return fmt.Errorf("invalid port %s: want a number or a string such as \"8000-8010\"", data)
	}
	return nil
}

// Forward is one host port forwarded to one guest port.
type Forward struct {
	Host     int
	Guest    int
	Protocol string
}

// Forwards expands the entry into one Forward per port. Host and guest ranges
// are matched in order: host 8000-8002 and guest 9000-9002 forward 8000 to
// 9000, 8001 to 9001 and 8002 to 9002.
func (p Port) Forwards() []Forward {
	n := min(p.Host.Len(), p.Guest.Len())
	out := make([]Forward, 0, max(n, 0))
	for i := range n {
		out = append(out, Forward{Host: p.Host.Start + i, Guest: p.Guest.Start + i, Protocol: p.Protocol})
	}
	return out
}

// Forwards expands every port entry of the definition.
func (c *Config) Forwards() []Forward {
	var out []Forward
	for _, p := range c.Ports {
		out = append(out, p.Forwards()...)
	}
	return out
}

// validate returns the problems with one range, named by field.
func (r PortRange) validate(field string) []string {
	switch {
	case r.Start < 1 || r.Start > 65535 || r.End < 1 || r.End > 65535:
		return []string{fmt.Sprintf("%s: %s must be within 1-65535", field, r)}
	case r.End < r.Start:
		return []string{fmt.Sprintf("%s: range %s ends before it starts", field, r)}
	case r.Len() > MaxPortRange:
		return []string{fmt.Sprintf("%s: range %s has %d ports, at most %d are allowed", field, r, r.Len(), MaxPortRange)}
	}
	return nil
}
