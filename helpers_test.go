package fuzztape

import "testing"

// regions returns the groups of regionsWithSig(log).
func regions(log *choiceLog) [][]region {
	groups, _ := regionsWithSig(log)
	return groups
}

// formatReplayFlag formats the -fuzztape.replay flag for seed and data.
func formatReplayFlag(seed uint64, data []byte) string {
	return "-fuzztape.replay=" + encodeReplayToken(seed, data)
}

// reportFailure shrinks a failing input, which failed as found, logs the
// result, and saves it as a seed for permanent replay.
func (m Machine[S]) reportFailure(t *testing.T, data []byte, found *Failure, w *watchdog) {
	m.reportFailureWith(t, 0, data, found, -1, w)
}
