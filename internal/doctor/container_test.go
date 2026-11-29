package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

// containerHost is a Mac with macOS 26 and Apple's container tool running.
func containerHost() *fakeHost {
	h := darwinHost()
	h.outputs["sw_vers"] = "26.1\n"
	h.tools["container"] = "/usr/local/bin/container"
	h.outputs["container"] = "apiserver is running"
	return h
}

func containerCfg() config.Config {
	return config.Config{Name: "box", Backend: "container", Image: config.ImageRef{Name: "ubuntu", Tag: "24.04"}}
}

func TestDarwinContainerReady(t *testing.T) {
	r := Run(context.Background(), containerHost())
	b := backendNamed(t, r, "container")
	if !b.Ready || b.Default {
		t.Fatalf("%+v", b)
	}
	for _, c := range b.Checks {
		if c.Status != StatusOK {
			t.Errorf("%+v", c)
		}
	}
}

func TestDarwinContainerFailures(t *testing.T) {
	cases := map[string]struct {
		edit  func(*fakeHost)
		check string
		hint  string
	}{
		"intel":       {func(h *fakeHost) { h.arch = "amd64" }, "apple-silicon", ""},
		"old macOS":   {func(h *fakeHost) { h.outputs["sw_vers"] = "15.1" }, "macos-version", ""},
		"no sw_vers":  {func(h *fakeHost) { h.outputs["sw_vers"] = "" }, "macos-version", ""},
		"no tool":     {func(h *fakeHost) { delete(h.tools, "container") }, "container", "github.com/apple/container/releases"},
		"not started": {func(h *fakeHost) { h.outErr = map[string]error{"container": errors.New("exit 1")} }, "container-system", "container system start"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := containerHost()
			tc.edit(h)
			b := backendNamed(t, Run(context.Background(), h), "container")
			c := find(t, b, tc.check)
			if b.Ready || c.Status != StatusFail || !strings.Contains(c.Hint, tc.hint) {
				t.Errorf("ready %v, check %+v", b.Ready, c)
			}
		})
	}
	t.Run("not started shows the tool's words", func(t *testing.T) {
		h := containerHost()
		h.outErr = map[string]error{"container": errors.New("exit 1")}
		h.outputs["container"] = "apiserver is not running\n"
		c := find(t, backendNamed(t, Run(context.Background(), h), "container"), "container-system")
		if !strings.Contains(c.Detail, "apiserver is not running") {
			t.Errorf("%+v", c)
		}
	})
}

func TestConfigContainer(t *testing.T) {
	ctx := context.Background()
	r := RunConfig(ctx, containerHost(), containerCfg(), ImageInfo{})
	if !r.Ready || r.Config.Backend != "container" || r.Config.BackendFrom != "config" {
		t.Fatalf("%+v", r)
	}
	if c := find(t, r.Backends[0], "image"); c.Status != StatusOK || !strings.Contains(c.Detail, "ubuntu:24.04") {
		t.Errorf("image check = %+v", c)
	}
	// The other Mac backends' tools are not a need of this definition.
	h := containerHost()
	h.tools = map[string]string{"container": "/usr/local/bin/container"}
	if r := RunConfig(ctx, h, containerCfg(), ImageInfo{}); !r.Ready {
		t.Errorf("qemu tools are not a container need: %+v", r)
	}
	none := containerCfg()
	none.Network.Mode = config.NetworkNone
	r = RunConfig(ctx, containerHost(), none, ImageInfo{})
	if c := find(t, r.Backends[0], "network-mode"); r.Ready || c.Status != StatusFail || c.Hint == "" {
		t.Errorf("network none: %+v", c)
	}
	h = containerHost()
	delete(h.tools, "container")
	if r := RunConfig(ctx, h, containerCfg(), ImageInfo{}); r.Ready {
		t.Error("a missing tool must fail the definition")
	}
	// BACKROOM_CONTAINER names the tool instead of PATH.
	h = containerHost()
	delete(h.tools, "container")
	h.env = map[string]string{"BACKROOM_CONTAINER": "/opt/c/container"}
	h.paths["/opt/c/container"] = true
	h.outputs["/opt/c/container"] = "running"
	if r := RunConfig(ctx, h, containerCfg(), ImageInfo{}); !r.Ready {
		t.Errorf("override: %+v", r)
	}
	h.paths = map[string]bool{}
	if r := RunConfig(ctx, h, containerCfg(), ImageInfo{}); r.Ready {
		t.Error("an override that does not exist must fail")
	}
	// Not offered on Linux.
	lin := &fakeHost{os: "linux", arch: "amd64", tools: tools("qemu-system-x86_64")}
	r = RunConfig(ctx, lin, containerCfg(), ImageInfo{})
	if c := find(t, r.Backends[0], "backend-available"); r.Ready || c.Status != StatusFail {
		t.Errorf("container on linux: %+v", c)
	}
}
