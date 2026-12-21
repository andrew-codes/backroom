package backend

import (
	"errors"
	"os"
	"path/filepath"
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
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mount := func(source string, mode string) []config.Mount {
		return []config.Mount{{Source: source, Target: "/b", Mode: mode}}
	}
	share, cp := mount(dir, config.MountShare), mount(dir, config.MountCopy)
	owned := []config.Mount{{Source: dir, Target: "/b", Mode: config.MountCopy, Owner: "builder"}}
	comma := []config.Mount{{Source: dir, Target: "/a,b", Mode: config.MountShare}}
	tcp, udp := []config.Port{{Protocol: "tcp"}}, []config.Port{{Protocol: "udp"}}
	prov := []config.Provision{{Name: "p", Run: "true"}}
	badShell := []config.Provision{{Name: "p", Run: "true", Shell: config.ShellCmd}}
	none := config.Network{Mode: config.NetworkNone}
	size := config.Display{Width: 1024, Height: 768}
	res := func(cpus int, memory, disk config.Size) config.Config {
		return config.Config{Resources: config.Resources{CPUs: cpus, Memory: memory, Disk: disk}}
	}
	linux := Guest{OS: image.OSLinux, Arch: "amd64", AgentReady: true}
	win := Guest{OS: image.OSWindows, Arch: "amd64", AgentReady: true}
	mac := Guest{OS: GuestMacOS}
	macAgent := Guest{OS: GuestMacOS, AgentReady: true}
	macNeeds := Guest{OS: GuestMacOS, AgentReady: true, MinCPUs: 4, MinMemory: 4 << 30}
	raw := Guest{OS: image.OSLinux, AgentReady: true, DiskFormat: "raw", DiskBytes: 10 << 30}
	qcow := Guest{OS: image.OSLinux, AgentReady: true, DiskFormat: "qcow2", DiskBytes: 10 << 30}
	cases := []struct {
		name   string
		driver string
		g      Guest
		c      config.Config
		want   []string
	}{
		{"qemu linux takes all", config.BackendQEMU, linux, config.Config{Mounts: share, Ports: udp, Provision: prov, Display: size, Network: none}, nil},
		{"qemu scale 1", config.BackendQEMU, linux, config.Config{Display: config.Display{Scale: 1}}, nil},
		{"qemu scale 2", config.BackendQEMU, linux, config.Config{Display: config.Display{Scale: 2}}, []string{FieldDisplay}},
		{"qemu missing copy source", config.BackendQEMU, linux, config.Config{Mounts: mount(filepath.Join(dir, "gone"), config.MountCopy)}, []string{FieldMounts}},
		{"qemu missing share source", config.BackendQEMU, linux, config.Config{Mounts: mount(filepath.Join(dir, "gone"), config.MountShare)}, []string{FieldMounts}},
		{"qemu copy of a file", config.BackendQEMU, linux, config.Config{Mounts: mount(file, config.MountCopy)}, nil},
		{"qemu share of a file", config.BackendQEMU, linux, config.Config{Mounts: mount(file, config.MountShare)}, []string{FieldMounts}},
		{"qemu unset variable", config.BackendQEMU, linux, config.Config{Mounts: mount("$BR_TEST_UNSET/x", config.MountCopy)}, []string{FieldMounts}},
		{"qemu bad shell", config.BackendQEMU, linux, config.Config{Provision: badShell}, []string{FieldProvision}},
		{"qemu windows share", config.BackendQEMU, win, config.Config{Resources: res(2, 4*config.GiB, 0).Resources, Mounts: share}, []string{FieldMounts}},
		{"qemu windows copy", config.BackendQEMU, win, config.Config{Resources: res(2, 4*config.GiB, 0).Resources, Mounts: cp}, nil},
		{"qemu windows memory", config.BackendQEMU, win, res(2, config.GiB, 0), []string{FieldResources}},
		{"qemu windows size", config.BackendQEMU, win, config.Config{Resources: res(2, 4*config.GiB, 0).Resources, Display: size}, []string{FieldDisplay}},
		{"hyperv udp", config.BackendHyperV, win, config.Config{Ports: udp}, []string{FieldPorts}},
		{"hyperv windows share", config.BackendHyperV, win, config.Config{Mounts: share}, []string{FieldMounts}},
		{"hyperv linux share", config.BackendHyperV, linux, config.Config{Mounts: share, Ports: tcp, Display: size, Network: none}, nil},
		{"hyperv bigger disk", config.BackendHyperV, raw, res(1, 0, 20*config.GiB), []string{FieldResources}},
		{"hyperv same disk", config.BackendHyperV, raw, res(1, 0, 10*config.GiB), nil},
		{"hyperv unknown disk size", config.BackendHyperV, linux, res(1, 0, 20*config.GiB), nil},
		{"vz mac copy no agent", config.BackendVZ, mac, config.Config{Mounts: cp}, []string{FieldMounts}},
		{"vz mac share no agent", config.BackendVZ, mac, config.Config{Mounts: share}, nil},
		{"vz mac provision no agent", config.BackendVZ, mac, config.Config{Provision: prov}, []string{FieldProvision}},
		{"vz mac all with agent", config.BackendVZ, macAgent, config.Config{Mounts: cp, Provision: prov, Ports: udp, Display: config.Display{Scale: 2}}, nil},
		{"vz mac owner", config.BackendVZ, macAgent, config.Config{Mounts: owned}, []string{FieldMounts}},
		{"vz linux owner", config.BackendVZ, linux, config.Config{Mounts: owned}, []string{FieldMounts}},
		{"vz mac bad shell with agent", config.BackendVZ, macAgent, config.Config{Provision: badShell}, []string{FieldProvision}},
		{"vz mac too few cpus", config.BackendVZ, macNeeds, res(2, 8*config.GiB, 0), []string{FieldResources}},
		{"vz mac too little memory", config.BackendVZ, macNeeds, res(4, 2*config.GiB, 0), []string{FieldResources}},
		{"vz mac enough", config.BackendVZ, macNeeds, res(4, 4*config.GiB, 0), nil},
		{"vz linux scale 2", config.BackendVZ, linux, config.Config{Display: config.Display{Scale: 2}}, []string{FieldDisplay}},
		{"utm network none and share", config.BackendUTM, linux, config.Config{Network: none, Mounts: share}, []string{FieldNetwork, FieldMounts}},
		{"utm copy", config.BackendUTM, linux, config.Config{Mounts: owned, Ports: tcp}, nil},
		{"utm size", config.BackendUTM, linux, config.Config{Display: size}, []string{FieldDisplay}},
		{"utm grows raw", config.BackendUTM, raw, res(1, 0, 30*config.GiB), []string{FieldResources}},
		{"utm default disk on raw", config.BackendUTM, raw, res(1, 0, config.DefaultDisk), nil},
		{"utm grows qcow2", config.BackendUTM, qcow, res(1, 0, 30*config.GiB), nil},
		{"firecracker share", config.BackendFirecracker, linux, config.Config{Mounts: share}, []string{FieldMounts}},
		{"firecracker copy, udp, no network", config.BackendFirecracker, linux, config.Config{Mounts: owned, Network: none, Ports: udp}, nil},
		{"wsl2 network none and udp", config.BackendWSL2, linux, config.Config{Network: none, Ports: udp}, []string{FieldNetwork, FieldPorts}},
		{"wsl2 share", config.BackendWSL2, linux, config.Config{Mounts: share, Ports: tcp}, nil},
		{"container network none", config.BackendContainer, ContainerGuest(), config.Config{Network: none}, []string{FieldNetwork}},
		{"container comma", config.BackendContainer, ContainerGuest(), config.Config{Mounts: comma}, []string{FieldMounts}},
		{"container share", config.BackendContainer, ContainerGuest(), config.Config{Mounts: share, Ports: udp}, nil},
		{"virtualbox share", config.BackendVirtualBox, linux, config.Config{Mounts: share, Ports: udp}, []string{FieldMounts}},
		{"vmware ports", config.BackendVMware, linux, config.Config{Mounts: cp, Ports: tcp}, []string{FieldPorts}},
		{"proxmox share and size", config.BackendProxmox, linux, config.Config{Mounts: share, Display: size}, []string{FieldDisplay, FieldMounts}},
		{"libvirt windows user", config.BackendLibvirt, win, config.Config{Provision: []config.Provision{{Name: "p", Run: "x", User: "u"}}}, []string{FieldProvision}},
		{"unknown driver", "other", win, config.Config{Mounts: mount("/nowhere", config.MountShare), Ports: udp}, nil},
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
	owned := []config.Mount{{Source: t.TempDir(), Target: "/b", Mode: config.MountCopy, Owner: "builder"}}
	gone := []config.Mount{{Source: filepath.Join(t.TempDir(), "gone"), Target: "/b", Mode: config.MountCopy}}
	for _, tc := range []struct {
		name, field string
		g           Guest
		c           config.Config
		want        string
	}{
		{"missing source", FieldMounts, Guest{OS: GuestMacOS, AgentReady: true}, config.Config{Mounts: gone}, "create the directory"},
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

// The rule of agent-docs/decisions/0065-qemu-never-cuts-the-image-disk.md, for
// every whole GiB up to 70 on both sides and the nearest sizes around each: the
// guest's disk is never smaller than the image's nor than the size asked for, it
// is no bigger than the larger of the two, and only a written size that is too
// small is refused.
func TestQEMUDiskIsNeverSmallerThanTheImage(t *testing.T) {
	sizes := []uint64{0}
	for n := uint64(1); n <= 70; n++ {
		sizes = append(sizes, n<<30-1<<20, n<<30-1, n<<30, n<<30+1, n<<30+1<<20)
	}
	for _, img := range sizes {
		for _, asked := range sizes {
			for _, omitted := range []bool{false, true} {
				g := Guest{OS: image.OSLinux, DiskBytes: img}
				r := config.Resources{Disk: config.Size(asked), DiskOmitted: omitted}
				got, err := QEMUDiskBytes(g, r)
				if refuse := !omitted && asked < img; refuse != (err != nil) {
					t.Fatalf("image %d, asked %d, omitted %t: err = %v", img, asked, omitted, err)
				}
				if err == nil && (got < img || got < asked || got != img && got != asked) {
					t.Fatalf("image %d, asked %d, omitted %t: the guest gets %d", img, asked, omitted, got)
				}
			}
		}
	}
}

// Both causes of a refused resources field on qemu name their own fix.
func TestQEMUResourcesHintNamesTheCause(t *testing.T) {
	win := Guest{OS: image.OSWindows, Arch: "amd64", DiskFormat: "qcow2", DiskBytes: 64 << 30}
	for _, tc := range []struct {
		memory, disk config.Size
		want         string
	}{
		{config.GiB, 64 * config.GiB, "set resources.memory to 2GiB or more"},
		{4 * config.GiB, 40 * config.GiB, "remove resources.disk from backroom.yaml, or set it to 64GiB or more"},
	} {
		c := config.Config{Resources: config.Resources{CPUs: 2, Memory: tc.memory, Disk: tc.disk}}
		for _, ch := range CheckDefinition(config.BackendQEMU, win, c) {
			if ch.Field == FieldResources && !strings.Contains(ch.Hint, tc.want) {
				t.Errorf("%s of memory and a %s disk: hint = %q, want %q", tc.memory, tc.disk, ch.Hint, tc.want)
			}
		}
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
