package fuzztape

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
)

const (
	replayTokenPrefix  = "ft1_"
	replayTokenVersion = 1

	// replayFlagTestName marks that the token payload carries a length-prefixed
	// user test path between the seed and the tape bytes. Tokens with flags == 0
	// (legacy ft1_ tokens) omit the test path and replay against any test.
	replayFlagTestName = 1 << 0
)

var replayTokenCRC = crc32.MakeTable(crc32.Castagnoli)

// encodeReplayTokenFor encodes seed, an optional user test identity (stripped
// of fuzztape-internal subtest elements), and shrunk corpus bytes into a
// replay token. When testName is non-empty, replayFlagTestName is set and the
// test path is embedded between seed and data so replaying against a different
// test fails loudly.
func encodeReplayTokenFor(testName string, seed uint64, data []byte) string {
	var flags byte
	if testName != "" {
		flags |= replayFlagTestName
	}
	buf := make([]byte, 0, 1+1+8+binary.MaxVarintLen64+len(testName)+binary.MaxVarintLen64+len(data)+4)
	buf = append(buf, replayTokenVersion, flags)
	buf = binary.BigEndian.AppendUint64(buf, seed)
	if testName != "" {
		buf = binary.AppendUvarint(buf, uint64(len(testName)))
		buf = append(buf, testName...)
	}
	buf = binary.AppendUvarint(buf, uint64(len(data)))
	buf = append(buf, data...)
	sum := crc32.Checksum(buf, replayTokenCRC)
	buf = binary.BigEndian.AppendUint32(buf, sum)
	return replayTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
}

// decodeReplayTokenFull decodes tok and also returns its embedded user test
// identity (empty for legacy flags == 0 tokens).
func decodeReplayTokenFull(tok string) (seed uint64, testName string, data []byte, err error) {
	rest, ok := strings.CutPrefix(tok, replayTokenPrefix)
	if !ok {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token missing %q prefix", replayTokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token invalid base64: %w", err)
	}
	// Minimum wire length: version (1) + flags (1) + seed (8) + dataLen (1) + crc (4).
	const minLen = 1 + 1 + 8 + 1 + 4
	if len(raw) < minLen {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token truncated (%d bytes)", len(raw))
	}
	payload := raw[:len(raw)-4]
	wantCRC := binary.BigEndian.Uint32(raw[len(raw)-4:])
	if gotCRC := crc32.Checksum(payload, replayTokenCRC); gotCRC != wantCRC {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token checksum mismatch (got %08x, want %08x)", gotCRC, wantCRC)
	}
	if ver := payload[0]; ver != replayTokenVersion {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token unsupported version %d", ver)
	}
	flags := payload[1]
	if flags&^replayFlagTestName != 0 {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token unsupported flags 0x%02x", flags)
	}
	seed = binary.BigEndian.Uint64(payload[2:10])
	pos := 10
	if flags&replayFlagTestName != 0 {
		nameLen, n := binary.Uvarint(payload[pos:])
		if n <= 0 || nameLen > uint64(len(payload)-pos-n) {
			return 0, "", nil, fmt.Errorf("fuzztape: replay token invalid test name length")
		}
		pos += n
		testName = string(payload[pos : pos+int(nameLen)])
		pos += int(nameLen)
	}
	dataLen, n := binary.Uvarint(payload[pos:])
	if n <= 0 {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token invalid data length")
	}
	body := payload[pos+n:]
	if uint64(len(body)) != dataLen {
		return 0, "", nil, fmt.Errorf("fuzztape: replay token data length mismatch (header %d, body %d)", dataLen, len(body))
	}
	data = make([]byte, len(body))
	copy(data, body)
	return seed, testName, data, nil
}

// userTestPath strips fuzztape-internal subtest elements (caseNNNN,
// seed/<file>, replay, trace, splits) from a t.Name() path, preserving the
// full user subtest hierarchy.
func userTestPath(name string) string {
	if name == "" {
		return ""
	}
	parts := strings.Split(name, "/")
	end := len(parts)
	for i := 1; i < len(parts); i++ {
		if isInternalSubtest(parts[i]) {
			end = i
			break
		}
	}
	return strings.Join(parts[:end], "/")
}

func isInternalSubtest(seg string) bool {
	switch seg {
	case "seed", "replay", "trace", "splits":
		return true
	}
	if len(seg) >= 5 && strings.HasPrefix(seg, "case") {
		for i := 4; i < len(seg); i++ {
			if seg[i] < '0' || seg[i] > '9' {
				return false
			}
		}
		return true
	}
	return false
}

// runPattern formats a user test path as an anchored go test -run regex,
// quoting each path segment independently: "TestX/raft" -> "^TestX$/^raft$".
func runPattern(userPath string) string {
	parts := strings.Split(userPath, "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return strings.Join(parts, "/")
}

type testBuildContext struct {
	pkg   string
	flags []string
}

var currentTestBuild = sync.OnceValue(func() testBuildContext {
	var ctx testBuildContext
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ctx
	}
	if p := strings.TrimSuffix(bi.Path, ".test"); p != "" && p != "command-line-arguments" {
		ctx.pkg = p
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "-tags":
			if s.Value != "" {
				ctx.flags = append(ctx.flags, "-tags="+quoteShellArg(s.Value))
			}
		case "-race":
			if s.Value == "true" {
				ctx.flags = append(ctx.flags, "-race")
			}
		}
	}
	return ctx
})

func quoteShellArg(s string) string {
	if !strings.ContainsAny(s, " \t\n'\"\\$`") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// formatGoTestCommand builds an exact go test invocation including build flags
// recorded in BuildInfo, the package import path (or a working-directory note
// if unavailable), the anchored -run regex for the full user subtest path, and
// trailing fuzztape flag(s).
func formatGoTestCommand(name, extraFlag string) string {
	ctx := currentTestBuild()
	var b strings.Builder
	b.WriteString("go test")
	for _, f := range ctx.flags {
		b.WriteByte(' ')
		b.WriteString(f)
	}
	if ctx.pkg != "" {
		b.WriteByte(' ')
		b.WriteString(ctx.pkg)
	}
	fmt.Fprintf(&b, " -run '%s' %s", runPattern(userTestPath(name)), extraFlag)
	if ctx.pkg == "" {
		if wd, err := os.Getwd(); err == nil && wd != "" {
			fmt.Fprintf(&b, " (run from %s)", wd)
		}
	}
	return b.String()
}

// rerunReplay returns the go test command line that replays name (preserving
// user subtests, package import path, and recorded build flags) with a replay
// token carrying the user test identity, or outside a test binary the command
// that reruns this program with FUZZTAPE_REPLAY set.
func rerunReplay(name string, seed uint64, data []byte) string {
	id := userTestPath(name)
	tok := encodeReplayTokenFor(id, seed, data)
	if !testing.Testing() {
		return fmt.Sprintf("FUZZTAPE_REPLAY=%s %s", tok, os.Args[0])
	}
	return formatGoTestCommand(name, "-fuzztape.replay="+tok)
}

// runReplayToken decodes tok and executes a single case against m with
// zero search and zero shrinking. If tok carries a test identity that differs
// from t's user test path, runReplayToken reports an error and does not run m.
func (m Machine[S]) runReplayToken(t *testing.T, tok string, w *watchdog) {
	t.Helper()
	seed, tokenTest, data, err := decodeReplayTokenFull(tok)
	if err != nil {
		t.Fatal(err)
	}
	curTest := userTestPath(t.Name())
	if tokenTest != "" && tokenTest != curTest {
		t.Errorf("fuzztape: replay token is for test %s, not %s", tokenTest, curTest)
		return
	}
	t.Logf("fuzztape: replaying token (seed %d, %d bytes)", seed, len(data))
	t.Run("replay", func(t *testing.T) {
		m.runTape(t, data, true, nil, nil, w, nil, nil)
	})
}
