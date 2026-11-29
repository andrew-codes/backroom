package agent

// features lists what this agent supports beyond the original exec-stream.
func features() []string {
	f := []string{FeatureStdin}
	if ttySupported {
		f = append(f, FeatureTTY)
	}
	return f
}
