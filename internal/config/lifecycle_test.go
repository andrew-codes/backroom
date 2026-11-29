package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseReadyDefaults(t *testing.T) {
	c, err := Parse([]byte(execBase + "ready: {command: [\"true\"]}\nstop_timeout: 30s\n"))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Ready
	if r == nil || time.Duration(r.Interval) != DefaultReadyInterval || time.Duration(r.Timeout) != DefaultReadyTimeout || r.Retries != DefaultReadyRetries {
		t.Errorf("ready = %+v", r)
	}
	if time.Duration(c.StopTimeout) != 30*time.Second {
		t.Errorf("stop_timeout = %v", c.StopTimeout)
	}
}

func TestParseReadyExplicit(t *testing.T) {
	c, err := Parse([]byte(execBase + "ready:\n  command: [curl, -fs, localhost:8080]\n  interval: 1s\n  timeout: 3s\n  retries: 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Ready
	if len(r.Command) != 3 || time.Duration(r.Interval) != time.Second || time.Duration(r.Timeout) != 3*time.Second || r.Retries != 5 {
		t.Errorf("ready = %+v", r)
	}
	out, err := json.Marshal(c)
	if err != nil || !strings.Contains(string(out), `"interval":"1s"`) || strings.Contains(string(out), "stop_timeout") {
		t.Errorf("json %s %v", out, err)
	}
}

func TestParseNoReadyOmitted(t *testing.T) {
	c, err := Parse([]byte(execBase))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(c)
	if c.Ready != nil || strings.Contains(string(out), "ready") || strings.Contains(string(out), "stop_timeout") {
		t.Errorf("unset fields leaked: %s", out)
	}
}

func TestValidateLifecycleProblems(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"no command":      {"ready: {interval: 1s}", "ready.command"},
		"blank command":   {"ready: {command: [\" \"]}", "ready.command"},
		"neg interval":    {"ready: {command: [a], interval: -1s}", "ready.interval"},
		"neg timeout":     {"ready: {command: [a], timeout: -1s}", "ready.timeout"},
		"neg retries":     {"ready: {command: [a], retries: -1}", "ready.retries"},
		"neg stop":        {"stop_timeout: -5s", "stop_timeout"},
		"bad duration":    {"stop_timeout: soon", "invalid duration"},
		"bad ready field": {"ready: {command: [a], interval: nope}", "invalid duration"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(execBase + tc.yaml + "\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
