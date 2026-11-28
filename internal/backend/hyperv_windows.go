package backend

// Default returns the Hyper-V driver.
func Default() (Backend, error) { return stub{name: "hyperv"}, nil }
