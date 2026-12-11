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

// encodeReplayToken encodes seed and shrunk corpus bytes into a legacy
// (flags == 0) self-contained, URL-safe, CRC-32C-checked replay token:
//
//	"ft1_" + base64.RawURLEncoding(version || 0 || seed_be64 || uvarint(len(data)) || data || crc32c_be32)
func encodeReplayToken(seed uint64, data []byte) string {
	return encodeReplayTokenFor("", seed, data)
}

// decodeReplayToken decodes and validates a token produced by
// encodeReplayToken or encodeReplayTokenFor.
func decodeReplayToken(tok string) (seed uint64, data []byte, err error) {
	seed, _, data, err = decodeReplayTokenFull(tok)
	return seed, data, err
}
