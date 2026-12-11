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

// encodeReplayToken encodes seed and data into a token with no
// optional sections, which replays in any test, unverified:
//
//	"ft1_" + base64.RawURLEncoding(version || 0 || seed_be64 || uvarint(len(data)) || data || crc32c_be32)
func encodeReplayToken(seed uint64, data []byte) string {
	return encodeReplayTokenFor("", seed, data, nil)
}

// decodeReplayToken returns the seed and input of tok.
func decodeReplayToken(tok string) (seed uint64, data []byte, err error) {
	rt, err := parseReplayToken(tok)
	if err != nil {
		return 0, nil, err
	}
	return rt.seed, rt.data, nil
}
