package fuzztape

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"regexp"
	"strings"
	"testing"
)

const (
	replayTokenPrefix  = "ft1_"
	replayTokenVersion = 1

	// replayFlagTestNameHash is reserved for an optional test-name hash
	// slot behind the version/flags header. It is not yet emitted; any
	// non-zero flags byte is rejected by decodeReplayToken.
	replayFlagTestNameHash = 1 << 0
)

var replayTokenCRC = crc32.MakeTable(crc32.Castagnoli)

// encodeReplayToken encodes seed and shrunk corpus bytes into a
// self-contained, URL-safe, CRC-32C-checked replay token:
//
//	"ft1_" + base64.RawURLEncoding(version || flags || seed_be64 || uvarint(len(data)) || data || crc32c_be32)
func encodeReplayToken(seed uint64, data []byte) string {
	buf := make([]byte, 0, 1+1+8+binary.MaxVarintLen64+len(data)+4)
	buf = append(buf, replayTokenVersion, 0)
	buf = binary.BigEndian.AppendUint64(buf, seed)
	buf = binary.AppendUvarint(buf, uint64(len(data)))
	buf = append(buf, data...)
	sum := crc32.Checksum(buf, replayTokenCRC)
	buf = binary.BigEndian.AppendUint32(buf, sum)
	return replayTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
}

// decodeReplayToken decodes and validates a token produced by
// encodeReplayToken.
func decodeReplayToken(tok string) (seed uint64, data []byte, err error) {
	rest, ok := strings.CutPrefix(tok, replayTokenPrefix)
	if !ok {
		return 0, nil, fmt.Errorf("fuzztape: replay token missing %q prefix", replayTokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return 0, nil, fmt.Errorf("fuzztape: replay token invalid base64: %w", err)
	}
	// Minimum wire length: version (1) + flags (1) + seed (8) + dataLen (1) + crc (4).
	const minLen = 1 + 1 + 8 + 1 + 4
	if len(raw) < minLen {
		return 0, nil, fmt.Errorf("fuzztape: replay token truncated (%d bytes)", len(raw))
	}
	payload := raw[:len(raw)-4]
	wantCRC := binary.BigEndian.Uint32(raw[len(raw)-4:])
	if gotCRC := crc32.Checksum(payload, replayTokenCRC); gotCRC != wantCRC {
		return 0, nil, fmt.Errorf("fuzztape: replay token checksum mismatch (got %08x, want %08x)", gotCRC, wantCRC)
	}
	if ver := payload[0]; ver != replayTokenVersion {
		return 0, nil, fmt.Errorf("fuzztape: replay token unsupported version %d", ver)
	}
	if flags := payload[1]; flags != 0 {
		return 0, nil, fmt.Errorf("fuzztape: replay token unsupported flags 0x%02x", flags)
	}
	seed = binary.BigEndian.Uint64(payload[2:10])
	dataLen, n := binary.Uvarint(payload[10:])
	if n <= 0 {
		return 0, nil, fmt.Errorf("fuzztape: replay token invalid data length")
	}
	body := payload[10+n:]
	if uint64(len(body)) != dataLen {
		return 0, nil, fmt.Errorf("fuzztape: replay token data length mismatch (header %d, body %d)", dataLen, len(body))
	}
	data = make([]byte, len(body))
	copy(data, body)
	return seed, data, nil
}

// rerunReplay returns the go test command line that replays the top-level
// test of name with the replay token for seed and data, or outside a test
// binary the command that reruns this program with FUZZTAPE_REPLAY set.
func rerunReplay(name string, seed uint64, data []byte) string {
	tok := encodeReplayToken(seed, data)
	if !testing.Testing() {
		return fmt.Sprintf("FUZZTAPE_REPLAY=%s %s", tok, os.Args[0])
	}
	top, _, _ := strings.Cut(name, "/")
	return fmt.Sprintf("go test -run '^%s$' -fuzztape.replay=%s", regexp.QuoteMeta(top), tok)
}

// runReplayToken decodes tok and executes a single case against m with
// zero search and zero shrinking.
func (m Machine[S]) runReplayToken(t *testing.T, tok string, w *watchdog) {
	t.Helper()
	seed, data, err := decodeReplayToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fuzztape: replaying token (seed %d, %d bytes)", seed, len(data))
	t.Run("replay", func(t *testing.T) {
		m.runTape(t, data, true, nil, nil, w, nil, nil)
	})
}
