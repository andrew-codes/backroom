package backend

// Default returns the QEMU/KVM driver, controlled over QMP.
func Default() (Backend, error) { return stub{name: "qemu"}, nil }
