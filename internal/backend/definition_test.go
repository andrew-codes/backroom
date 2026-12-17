package backend

import (
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

func refusedFields(driver string, g Guest, c config.Config) map[string]bool {
	out := map[string]bool{}
	for _, ch := range CheckDefinition(driver, g, c) {
		if ch.Err != nil {
			out[ch.Field] = true
			if ch.Hint == "" {
				out[ch.Field+":nohint"] = true
			}
		} else if ch.Hint != "" {
			out[ch.Field+":hintonok"] = true
		}
	}
	return out
}

func TestCheckDefinition(t *testing.T) {
	share := []config.Mount{{Source: "/a", Target: "/b", Mode: config.MountShare}}
	cp := []config.Mount{{Source: "/a", Target: "/b", Mode: config.MountCopy}}
	owned := []config.Mount{{Source: "/a", Target: "/b", Mode: config.MountCopy, Owner: "builder"}}
	udp := []config.Port{{Protocol: "udp"}}
	prov := []config.Provision{{Name: "p", Run: "true"}}
	badShell := []config.Provision{{Name: "p", Run: "true", Shell: config.ShellCmd}}
	linux := Guest{OS: image.OSLinux, AgentReady: true}
	win := Guest{OS: image.OSWindows, AgentReady: true}
	mac := Guest{OS: GuestMacOS}
	macAgent := Guest{OS: GuestMacOS, AgentReady: true}
	cases := []struct {
		name   string
		driver string
		g      Guest
		c      config.Config
		want   []string
	}{
		{"qemu linux takes all", config.BackendQEMU, linux, config.Config{Mounts: share, Ports: udp, Provision: prov}, nil},
		{"qemu windows share", config.BackendQEMU, win, config.Config{Mounts: share}, []string{FieldMounts}},
		{"qemu windows copy", config.BackendQEMU, win, config.Config{Mounts: cp}, nil},
		{"qemu bad shell", config.BackendQEMU, linux, config.Config{Provision: badShell}, []string{FieldProvision}},
		{"hyperv udp", config.BackendHyperV, win, config.Config{Ports: udp}, []string{FieldPorts}},
		{"hyperv windows share", config.BackendHyperV, win, config.Config{Mounts: share}, []string{FieldMounts}},
		{"hyperv linux share", config.BackendHyperV, linux, config.Config{Mounts: share, Ports: []config.Port{{Protocol: "tcp"}}}, nil},
		{"vz mac copy no agent", config.BackendVZ, mac, config.Config{Mounts: cp}, []string{FieldMounts}},
		{"vz mac share no agent", config.BackendVZ, mac, config.Config{Mounts: share}, nil},
		{"vz mac provision no agent", config.BackendVZ, mac, config.Config{Provision: prov}, []string{FieldProvision}},
		{"vz mac all with agent", config.BackendVZ, macAgent, config.Config{Mounts: cp, Provision: prov, Ports: udp}, nil},
		{"vz mac owner", config.BackendVZ, macAgent, config.Config{Mounts: owned}, []string{FieldMounts}},
		{"vz linux owner", config.BackendVZ, linux, config.Config{Mounts: owned}, []string{FieldMounts}},
		{"vz mac bad shell with agent", config.BackendVZ, macAgent, config.Config{Provision: badShell}, []string{FieldProvision}},
		{"unknown driver", "other", win, config.Config{Mounts: share, Ports: udp}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := refusedFields(tc.driver, tc.g, tc.c)
			for _, f := range tc.want {
				if !got[f] {
					t.Errorf("%s was not refused: %v", f, got)
				}
				delete(got, f)
				delete(got, f+":nohint")
			}
			if len(got) != 0 {
				t.Errorf("unexpected: %v", got)
			}
			err := FirstDefinitionError(tc.driver, tc.g, tc.c)
			if (err != nil) != (len(tc.want) > 0) {
				t.Errorf("FirstDefinitionError = %v, want refusal %v", err, tc.want)
			}
		})
	}
}

// A failing check carries a fix for its own cause. On vz the cause is the
// missing agent or, where the image has one, the owner of a copy mount. See
// agent-docs/decisions/0022-doctor-config-checks-the-definition.md.
func TestCheckDefinitionHints(t *testing.T) {
	owned := []config.Mount{{Source: "/a", Target: "/b", Mode: config.MountCopy, Owner: "builder"}}
	for _, tc := range []struct {
		name, field string
		g           Guest
		c           config.Config
		want        string
	}{
		{"provision without the agent", FieldProvision, Guest{OS: GuestMacOS}, config.Config{Provision: []config.Provision{{Name: "p", Run: "true"}}}, "guest-install.sh"},
		{"copy mount without the agent", FieldMounts, Guest{OS: GuestMacOS}, config.Config{Mounts: owned}, "guest-install.sh"},
		{"owner with the agent", FieldMounts, Guest{OS: GuestMacOS, AgentReady: true}, config.Config{Mounts: owned}, "run chown in a provision step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hints := map[string]string{}
			for _, ch := range CheckDefinition(config.BackendVZ, tc.g, tc.c) {
				hints[ch.Field] = ch.Hint
			}
			if !strings.Contains(hints[tc.field], tc.want) {
				t.Errorf("hints = %q, want %s to say %q", hints, tc.field, tc.want)
			}
		})
	}
}

// The remote drivers forward ports through a helper that runs on Linux and
// macOS hosts only; doctor --config says so before `up` does.
func TestCheckDefinitionRemotePorts(t *testing.T) {
	c := config.Config{Ports: []config.Port{{Host: config.Single(8080), Guest: config.Single(80)}}}
	for _, driver := range []string{config.BackendProxmox, config.BackendLibvirt} {
		for _, avail := range []bool{true, false} {
			old := remotePortsAvailable
			remotePortsAvailable = avail
			err := FirstDefinitionError(driver, Guest{OS: "linux"}, c)
			remotePortsAvailable = old
			if avail && err != nil {
				t.Errorf("%s with the helper available: %v", driver, err)
			}
			if !avail && (!errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "Linux or macOS")) {
				t.Errorf("%s without it: %v", driver, err)
			}
		}
	}
	var hint string
	for _, ch := range CheckDefinition(config.BackendLibvirt, Guest{OS: "linux"}, config.Config{}) {
		if ch.Field == FieldPorts {
			hint = portsHint(config.BackendLibvirt)
			if ch.Err != nil {
				t.Errorf("no ports must pass: %v", ch.Err)
			}
		}
	}
	if !strings.Contains(hint, "Linux or macOS") || strings.Contains(portsHint(config.BackendHyperV), "Linux or macOS") {
		t.Errorf("hints = %q / %q", hint, portsHint(config.BackendHyperV))
	}
}
