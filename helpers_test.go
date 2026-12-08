package fuzztape

// regions returns the groups of regionsWithSig(log).
func regions(log *choiceLog) [][]region {
	groups, _ := regionsWithSig(log)
	return groups
}
