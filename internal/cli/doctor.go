package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/doctor"
)

func newDoctorCmd(d Deps, opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check which backends are ready on this host",
		Long: "Check each backend this host offers and report whether it is ready, with the reason and the exact fix when it is not. " +
			"Exits 0 when at least one backend is ready and 1 when none is. It only reads the host and changes nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var h doctor.Host = doctor.SystemHost{}
			if d.Host != nil {
				h = d.Host
			}
			rep := doctor.Run(cmd.Context(), h)
			if opts.output == formatJSON {
				if err := writeJSON(d.Out, rep); err != nil {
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

func writeDoctorText(w io.Writer, rep doctor.Report) {
	pf := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	pf("host: %s/%s\n", rep.OS, rep.Arch)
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
	if rep.Ready {
		pf("\nat least one backend is ready\n")
	} else {
		pf("\nno backend is ready on this host\n")
	}
}
