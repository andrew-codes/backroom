package backend

// Default returns the Apple Virtualization (vz) driver.
func Default() (Backend, error) { return stub{name: "vz"}, nil }
