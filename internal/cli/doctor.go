package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/doctor"
	"github.com/andrew-codes/backroom/internal/image"
)

func newDoctorCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check which backends are ready on this host, or what a definition needs",
		Long: "Check each backend this host offers and report whether it is ready, with the reason and the exact fix when it is not. " +
			"Exits 0 when at least one backend is ready and 1 when none is. " +
			"With --config <file> (or -c) it reads that definition instead and answers whether `up` would take it: it checks only the backend the definition selects, what its image needs, and whether that backend accepts its resources, network, display, mounts, ports and provision, and exits 1 when `up` would refuse. " +
			"An image that is only in a registry is looked up there and not pulled, and a remote backend's hypervisor is asked. It creates and changes nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var h doctor.Host = doctor.SystemHost{}
			if d.Host != nil {
				h = d.Host
			}
			var rep doctor.Report
			if cmd.Flags().Changed("config") {
				c, err := config.Load(opts.config)
				if err != nil {
					return err
				}
				rep = doctor.RunConfig(cmd.Context(), h, *c, lookupImage(cmd.Context(), d, h, *c))
			} else {
				rep = doctor.Run(cmd.Context(), h)
			}
			if opts.structured() {
				if err := writeOut(d.Out, opts.output, rep); err != nil {
					return err
				}
			} else {
				writeDoctorText(d.Out, rep)
			}
			if !rep.Ready {
				return &exitError{code: ExitError}
			}
			return nil
		},
	}
}

// registryTimeout bounds doctor's look at a registry: two small reads.
const registryTimeout = time.Minute

// lookupImage finds the definition's image the way `up` does: a macOS base
// image in the vz store, else a bundle in the shared store, else the bundle
// `up` would pull from a registry, of which it reads the manifest only. A
// failure is reported as a failed check, not as an error.
func lookupImage(ctx context.Context, d Deps, h doctor.Host, c config.Config) doctor.ImageInfo {
	if c.Backend == config.BackendContainer {
		return doctor.ImageInfo{} // an OCI image, which only the container tool reads
	}
	mac, err := h.MacOSImage(c.Image)
	if c.Backend == "" || c.Backend == config.BackendVZ {
		if err != nil {
			return doctor.ImageInfo{Err: err}
		}
		if mac != nil {
			return doctor.ImageInfo{Kind: doctor.ImageMacOS, MacOS: *mac}
		}
	}
	info := lookupBundle(ctx, d, c.Image)
	if info.Manifest == nil && mac != nil {
		return doctor.ImageInfo{Kind: doctor.ImageMacOS, MacOS: *mac}
	}
	return info
}

func lookupBundle(ctx context.Context, d Deps, ref config.ImageRef) doctor.ImageInfo {
	store, err := d.Images()
	if err != nil {
		return doctor.ImageInfo{Err: err}
	}
	dir, ref, err := findImage(store, ref)
	if err != nil {
		return doctor.ImageInfo{Err: err}
	}
	if dir == "" {
		ctx, cancel := context.WithTimeout(ctx, registryTimeout)
		defer cancel()
		info := doctor.ImageInfo{Registry: pullTarget(ref)}
		in, err := d.Registry(registryOptions(d, false, 0)).Inspect(ctx, info.Registry)
		if err != nil {
			info.Err = registryErr(ref, err)
			return info
		}
		info.Kind, info.Manifest, info.DiskFileBytes = doctor.ImageBundle, in.Manifest, in.DiskFileSize
		return info
	}
	m, err := image.LoadManifest(dir)
	if err != nil {
		return doctor.ImageInfo{Err: err}
	}
	return doctor.ImageInfo{Kind: doctor.ImageBundle, Manifest: m, Dir: dir}
}

func writeDoctorText(w io.Writer, rep doctor.Report) {
	pf := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	pf("host: %s/%s\n", rep.OS, rep.Arch)
	if sc := rep.Config; sc != nil {
		guest := ""
		if sc.Guest != "" {
			guest = ", " + sc.Guest + " guest"
		}
		pf("definition: %s (backend %s from %s, image %s%s)\n", sc.Name, sc.Backend, sc.BackendFrom, sc.Image, guest)
	}
	for _, b := range rep.Backends {
		state, tag := "ready", ""
		if !b.Ready {
			state = "NOT READY"
		}
		if b.Default {
			tag = " (default)"
		}
		pf("\n%s%s: %s\n", b.Name, tag, state)
		for _, c := range b.Checks {
			mark := map[string]string{doctor.StatusOK: "ok  ", doctor.StatusWarn: "warn", doctor.StatusFail: "FAIL"}[c.Status]
			use := ""
			if !c.Required && c.For != "" {
				use = " [optional, for " + c.For + "]"
			}
			pf("  %s %s: %s%s\n", mark, c.Name, c.Detail, use)
			if c.Hint != "" && c.Status != doctor.StatusOK {
				pf("       fix: %s\n", c.Hint)
			}
		}
		if b.Reason != "" && len(b.Checks) == 0 {
			pf("  %s\n", b.Reason)
		}
	}
	switch {
	case rep.Config != nil && rep.Ready:
		pf("\nthis definition can run on this host\n")
	case rep.Config != nil:
		pf("\nthis definition cannot run on this host\n")
	case rep.Ready:
		pf("\nat least one backend is ready\n")
	default:
		pf("\nno backend is ready on this host\n")
	}
}
