package vzhost

// fileLocked is only asked on macOS, where the virtual machine host runs.
func fileLocked(string) (bool, error) { return false, nil }
