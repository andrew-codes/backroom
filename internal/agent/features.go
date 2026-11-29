package agent

// features lists what this agent supports beyond the original exec-stream. The
// terminal (tty) is there on every OS: pseudo-terminals on Linux and macOS,
// ConPTY on Windows (decision 0024).
func features() []string {
	return []string{FeatureStdin, FeatureTTY, FeatureTunnel}
}
