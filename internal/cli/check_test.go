package cli

import "testing"

// TestCheckArgsAcceptsAndRejectsCommandLines covers CheckArgs directly. The docs
// check calls it from another package, which Go's coverage for internal/cli does
// not count, so the lines it resolves need a test here. Intent: the docs check
// rejects a command line the CLI would refuse and accepts one it would run,
// including group help.
func TestCheckArgsAcceptsAndRejectsCommandLines(t *testing.T) {
	accepted := [][]string{
		{"version"},
		{"--help"},
		{"snapshot", "--help"},
	}
	for _, args := range accepted {
		if err := CheckArgs(args); err != nil {
			t.Errorf("CheckArgs(%q) = %v, want nil", args, err)
		}
	}
	rejected := [][]string{
		{"nosuchcommand"},
		{"snapshot", "creat", "x"},
		{"version", "--nosuchflag"},
		{"version", "-o", "shot.png"},
		{"snapshot", "create", "a", "b", "c"},
	}
	for _, args := range rejected {
		if err := CheckArgs(args); err == nil {
			t.Errorf("CheckArgs(%q) = nil, want an error", args)
		}
	}
}
