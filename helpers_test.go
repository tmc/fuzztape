package fuzztape

// regions returns the groups of regionsWithSig(log).
func regions(log *choiceLog) [][]region {
	groups, _ := regionsWithSig(log)
	return groups
}

// formatReplayFlag formats the -fuzztape.replay flag for seed and data.
func formatReplayFlag(seed uint64, data []byte) string {
	return "-fuzztape.replay=" + encodeReplayToken(seed, data)
}
