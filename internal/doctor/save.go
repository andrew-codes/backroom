package doctor

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// forSave is what the save-state checks are for.
const forSave = "pause --save"

// minSaveMacOS is the first macOS whose Virtualization framework can save and
// restore a guest's machine state (saveMachineState and restoreMachineState).
const minSaveMacOS = 14

// saveStateVZ checks that this Mac can save a guest to disk: Apple silicon and
// macOS 14 or newer. It only warns, since everything else works without it.
func saveStateVZ(ctx context.Context, h Host) Check {
	const name = "save-state"
	if h.Arch() != "arm64" {
		return optional(missing(name, "saving a guest to disk needs an Apple silicon Mac", ""), forSave)
	}
	out, err := h.Output(ctx, "sw_vers", "-productVersion")
	ver := strings.TrimSpace(out)
	if err != nil || ver == "" {
		return optional(missing(name, "could not read the macOS version with sw_vers", ""), forSave)
	}
	major, _ := strconv.Atoi(strings.SplitN(ver, ".", 2)[0])
	if major < minSaveMacOS {
		return optional(missing(name, fmt.Sprintf("macOS %s cannot save a guest to disk, need %d or newer", ver, minSaveMacOS), "update macOS"), forSave)
	}
	c := ok(name, fmt.Sprintf("macOS %s can save and restore a guest", ver))
	c.Required, c.For = false, forSave
	return c
}

var qemuVersionRE = regexp.MustCompile(`version (\d+)\.(\d+)`)

// saveStateQEMU says how the installed QEMU saves a guest to disk. QEMU 8.2 and
// newer writes the migration stream straight to a file; an older one is driven
// through `cat`, which backroom falls back to by itself, so both work.
func saveStateQEMU(ctx context.Context, h Host, bin string) Check {
	const name = "save-state"
	out, err := h.Output(ctx, bin, "--version")
	if err != nil {
		return optional(missing(name, "could not run "+bin+" --version: "+errText(err), qemuHint(h, bin)), forSave)
	}
	m := qemuVersionRE.FindStringSubmatch(out)
	if m == nil {
		c := ok(name, "the QEMU version was not reported; pause --save tries a direct file write, then cat")
		c.Required, c.For = false, forSave
		return c
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	detail := fmt.Sprintf("QEMU %d.%d saves a guest straight to a file", major, minor)
	if major < 8 || (major == 8 && minor < 2) {
		detail = fmt.Sprintf("QEMU %d.%d saves a guest through cat (exec:), which works but is slower", major, minor)
	}
	c := ok(name, detail)
	c.Required, c.For = false, forSave
	return c
}
