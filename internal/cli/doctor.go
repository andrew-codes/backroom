package cli

import (
	"fmt"
	"io"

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
			"With --config <file> (or -c) it reads that definition instead, checks only the backend it selects, what its image needs, and whether that backend accepts its mounts, ports and provision, and exits 1 when that backend or image cannot run. It only reads the host and changes nothing.",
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
				rep = doctor.RunConfig(cmd.Context(), h, *c, lookupImage(d, h, *c))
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

// lookupImage finds the definition's image the way `up` does: a macOS base
// image in the vz store, else a bundle in the shared store. A failure is
// reported as a failed check, not as an error.
func lookupImage(d Deps, h doctor.Host, c config.Config) doctor.ImageInfo {
	if h.HasMacOSImage(c.Image) {
		return doctor.ImageInfo{Kind: doctor.ImageMacOS, AgentReady: h.MacOSAgentReady(c.Image)}
	}
	store, err := d.Images()
	if err != nil {
		return doctor.ImageInfo{Err: err}
	}
	dir, err := store.Resolve(c.Image)
	if err != nil {
		return doctor.ImageInfo{Err: err}
	}
	m, err := image.LoadManifest(dir)
	if err != nil {
		return doctor.ImageInfo{Err: err}
	}
	return doctor.ImageInfo{Kind: doctor.ImageBundle, Manifest: m}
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
