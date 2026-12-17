package backend

import (
	"fmt"

	"github.com/andrew-codes/backroom/internal/config"
)

// displayScalePPI is the pixel density the vz driver gives a macOS guest per
// unit of display.scale: 72 for scale 1, 144 (what it always used) for 2.
const displayScalePPI = 72

// guestPicksSize is the sizeWhy of the drivers that give the guest a standard
// display card and have no screen size to pass on.
const guestPicksSize = "the guest's firmware and display driver pick the size"

// checkDisplay rejects a definition's display section that the driver cannot
// apply, at create time, so a setting is never silently ignored. sizeWhy is
// empty when the driver can set the screen size, else why it cannot. maxScale
// is the highest display.scale the driver can apply; 1 means only the default
// density, which every guest already has.
func checkDisplay(who string, d config.Display, sizeWhy string, maxScale int) error {
	if d.HasSize() && sizeWhy != "" {
		return fmt.Errorf("%s cannot set display.width and display.height (%s): %w", who, sizeWhy, ErrNotSupported)
	}
	if d.Scale > maxScale {
		return fmt.Errorf("%s cannot apply display.scale %d, only up to %d: %w", who, d.Scale, maxScale, ErrNotSupported)
	}
	return nil
}
