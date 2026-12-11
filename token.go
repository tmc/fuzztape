package fuzztape

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	replayTokenPrefix  = "ft1_"
	replayTokenVersion = 1

	// The flags byte says which optional sections the payload carries.
	// Each bit adds one section, in bit order, between the seed and the
	// tape bytes; a decoder refuses a bit it does not know, so an older
	// fuzztape rejects a newer token loudly rather than misread it. The
	// version byte changes only if the layout of an existing field does.

	// replayFlagTestName marks a token that carries the user test path,
	// as uvarint(len) || path. A token without it replays in any test.
	replayFlagTestName = 1 << 0

	// replayFlagTrace marks a token that carries the op trace of the
	// run that made it (see replayTrace). A token without it replays
	// unverified.
	replayFlagTrace = 1 << 1

	replayFlagsKnown = replayFlagTestName | replayFlagTrace
)

var replayTokenCRC = crc32.MakeTable(crc32.Castagnoli)

// A replayToken is a decoded replay token.
type replayToken struct {
	seed  uint64
	test  string       // user test path, or "" to replay in any test
	trace *replayTrace // nil if the token carries none
	data  []byte
}

// A replayTrace is what a token records of the run that made it, so
// that replay can tell whether its bytes still mean the same thing.
//
// On the wire it is
//
//	table_be64 || uvarint(tableLen) || uvarint(len(names)) || names || uvarint(len(ops)) || ops
//
// where each name is uvarint(len) || bytes and each op is a uvarint
// index into names.
type replayTrace struct {
	table    uint64   // opTableHash of the machine's Ops
	tableLen int      // len of the machine's Ops
	ops      []string // the op names the run selected, in order
}

// newReplayTrace returns the trace of a run of a machine with ops that
// selected records.
func newReplayTrace[S any](ops []Op[S], records []Record) *replayTrace {
	tr := &replayTrace{table: opTableHash(ops), tableLen: len(ops), ops: make([]string, len(records))}
	for i, r := range records {
		tr.ops[i] = r.Name
	}
	return tr
}

// opTableHash returns the FNV-1a hash of the names and weights of ops,
// in order: everything about the op table that decides which op a
// selector byte picks, except When, which is code.
func opTableHash[S any](ops []Op[S]) uint64 {
	h := fnv.New64a()
	var buf []byte
	for _, op := range ops {
		buf = binary.AppendUvarint(buf[:0], uint64(len(op.Name)))
		buf = append(buf, op.Name...)
		buf = binary.AppendUvarint(buf, uint64(max(op.Weight, 1)))
		h.Write(buf)
	}
	return h.Sum64()
}

func (tr *replayTrace) append(b []byte) []byte {
	b = binary.BigEndian.AppendUint64(b, tr.table)
	b = binary.AppendUvarint(b, uint64(tr.tableLen))
	var names []string
	index := make(map[string]int)
	for _, name := range tr.ops {
		if _, ok := index[name]; !ok {
			index[name] = len(names)
			names = append(names, name)
		}
	}
	b = binary.AppendUvarint(b, uint64(len(names)))
	for _, name := range names {
		b = binary.AppendUvarint(b, uint64(len(name)))
		b = append(b, name...)
	}
	b = binary.AppendUvarint(b, uint64(len(tr.ops)))
	for _, name := range tr.ops {
		b = binary.AppendUvarint(b, uint64(index[name]))
	}
	return b
}

// A tokenReader reads the fields of a token payload, remembering the
// first error.
type tokenReader struct {
	b   []byte
	err error
}

func (r *tokenReader) uvarint(what string) uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = fmt.Errorf("fuzztape: replay token invalid %s", what)
		return 0
	}
	r.b = r.b[n:]
	return v
}

// count reads a uvarint that counts items of at least one byte each.
func (r *tokenReader) count(what string) int {
	v := r.uvarint(what)
	if r.err == nil && v > uint64(len(r.b)) {
		r.err = fmt.Errorf("fuzztape: replay token invalid %s", what)
		return 0
	}
	return int(v)
}

func (r *tokenReader) str(what string) string {
	n := r.count(what)
	if r.err != nil {
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}

func (r *tokenReader) trace() *replayTrace {
	if len(r.b) < 8 {
		r.err = fmt.Errorf("fuzztape: replay token invalid trace")
		return nil
	}
	tr := &replayTrace{table: binary.BigEndian.Uint64(r.b)}
	r.b = r.b[8:]
	tr.tableLen = int(r.uvarint("trace"))
	names := make([]string, r.count("trace"))
	for i := range names {
		names[i] = r.str("trace")
	}
	tr.ops = make([]string, r.count("trace"))
	for i := range tr.ops {
		j := r.uvarint("trace")
		if r.err == nil && j >= uint64(len(names)) {
			r.err = fmt.Errorf("fuzztape: replay token invalid trace")
		}
		if r.err != nil {
			return nil
		}
		tr.ops[i] = names[j]
	}
	return tr
}

// encodeReplayTokenFor encodes seed and data into a token, with the
// replayFlagTestName section if testName is not empty and the
// replayFlagTrace section if tr is not nil.
func encodeReplayTokenFor(testName string, seed uint64, data []byte, tr *replayTrace) string {
	var flags byte
	if testName != "" {
		flags |= replayFlagTestName
	}
	if tr != nil {
		flags |= replayFlagTrace
	}
	buf := make([]byte, 0, 64+len(testName)+len(data))
	buf = append(buf, replayTokenVersion, flags)
	buf = binary.BigEndian.AppendUint64(buf, seed)
	if testName != "" {
		buf = binary.AppendUvarint(buf, uint64(len(testName)))
		buf = append(buf, testName...)
	}
	if tr != nil {
		buf = tr.append(buf)
	}
	buf = binary.AppendUvarint(buf, uint64(len(data)))
	buf = append(buf, data...)
	sum := crc32.Checksum(buf, replayTokenCRC)
	buf = binary.BigEndian.AppendUint32(buf, sum)
	return replayTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
}

// EncodeReplayToken returns a replay token for data, an input of m that
// the test named test ran. Passed to go test as -fuzztape.replay, the
// token makes [Machine.Run] or [Machine.Fuzz] in that test run data
// once, with no search and no shrinking. test is a [testing.T.Name]
// path; the subtests fuzztape itself adds, such as caseNNNN, are
// dropped from it. An empty test makes a token that replays in any
// test.
//
// EncodeReplayToken runs data again, as [Machine.Exec] does, and
// records in the token the names of the ops it selected. Replay checks
// that the input selects the same ops again, and fails the test if it
// does not, so that a token cannot pass by replaying some other
// sequence after the machine has changed. A machine that sets
// [Machine.Bubble] must be called inside a synctest bubble, as for
// Exec; outside one, the token records no ops and replays unverified.
func (m Machine[S]) EncodeReplayToken(test string, data []byte) string {
	var tr *replayTrace
	if !m.Bubble || inBubble() {
		tr = newReplayTrace(m.Ops, m.Exec(data).Records)
	}
	return encodeReplayTokenFor(userTestPath(test), 0, data, tr)
}

// DecodeReplayToken returns the test path and the input a replay token
// carries. It reports an error if tok is not a token, is damaged, or
// was made by a newer fuzztape in a format this one does not read.
func DecodeReplayToken(tok string) (test string, data []byte, err error) {
	rt, err := parseReplayToken(tok)
	if err != nil {
		return "", nil, err
	}
	return rt.test, rt.data, nil
}

// parseReplayToken decodes and validates tok.
func parseReplayToken(tok string) (*replayToken, error) {
	rest, ok := strings.CutPrefix(tok, replayTokenPrefix)
	if !ok {
		return nil, fmt.Errorf("fuzztape: replay token missing %q prefix", replayTokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return nil, fmt.Errorf("fuzztape: replay token invalid base64: %w", err)
	}
	// Minimum wire length: version (1) + flags (1) + seed (8) + dataLen (1) + crc (4).
	const minLen = 1 + 1 + 8 + 1 + 4
	if len(raw) < minLen {
		return nil, fmt.Errorf("fuzztape: replay token truncated (%d bytes)", len(raw))
	}
	payload := raw[:len(raw)-4]
	wantCRC := binary.BigEndian.Uint32(raw[len(raw)-4:])
	if gotCRC := crc32.Checksum(payload, replayTokenCRC); gotCRC != wantCRC {
		return nil, fmt.Errorf("fuzztape: replay token checksum mismatch (got %08x, want %08x)", gotCRC, wantCRC)
	}
	if ver := payload[0]; ver != replayTokenVersion {
		return nil, fmt.Errorf("fuzztape: replay token unsupported version %d", ver)
	}
	flags := payload[1]
	if flags&^replayFlagsKnown != 0 {
		return nil, fmt.Errorf("fuzztape: replay token unsupported flags 0x%02x (made by a newer fuzztape?)", flags)
	}
	rt := &replayToken{seed: binary.BigEndian.Uint64(payload[2:10])}
	r := &tokenReader{b: payload[10:]}
	if flags&replayFlagTestName != 0 {
		rt.test = r.str("test name length")
	}
	if flags&replayFlagTrace != 0 {
		rt.trace = r.trace()
	}
	dataLen := r.uvarint("data length")
	if r.err != nil {
		return nil, r.err
	}
	if uint64(len(r.b)) != dataLen {
		return nil, fmt.Errorf("fuzztape: replay token data length mismatch (header %d, body %d)", dataLen, len(r.b))
	}
	rt.data = bytes.Clone(r.b)
	return rt, nil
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
// token carrying the user test identity and tr, or outside a test binary the
// command that reruns this program with FUZZTAPE_REPLAY set.
func rerunReplay(name string, seed uint64, data []byte, tr *replayTrace) string {
	return replayCommand(name, encodeReplayTokenFor(userTestPath(name), seed, data, tr))
}

// replayCommand returns the command that replays tok in the test name.
func replayCommand(name, tok string) string {
	if !testing.Testing() {
		return fmt.Sprintf("FUZZTAPE_REPLAY=%s %s", tok, os.Args[0])
	}
	return formatGoTestCommand(name, "-fuzztape.replay="+tok)
}

// encodeTokenFromRecords returns the replay token rerunReplay puts in
// its command for a run of a machine with ops that selected records:
// seed and data, bound to the user test path of name, with the trace of
// records. Unlike [Machine.EncodeReplayToken], it does not execute data.
func encodeTokenFromRecords[S any](name string, seed uint64, data []byte, ops []Op[S], records []Record) string {
	return encodeReplayTokenFor(userTestPath(name), seed, data, newReplayTrace(ops, records))
}

// runReplayToken decodes tok and replays it against m in t. If tok
// carries a test identity that differs from t's user test path,
// runReplayToken reports an error and does not run m. If a report file
// is set, it appends the replay's verdict, or a "rejected" record for a
// token that gives none.
func (m Machine[S]) runReplayToken(t *testing.T, tok string, w *watchdog) {
	t.Helper()
	rt, err := parseReplayToken(tok)
	if err != nil {
		writeReport(t, newRejectedRecord(t, tok, err))
		t.Fatal(err)
	}
	if err := rt.checkTest(userTestPath(t.Name())); err != nil {
		writeReport(t, newRejectedRecord(t, tok, err))
		t.Error(err)
		return
	}
	res, ran, passed, err := m.replay(t, rt, w)
	// A replay -test.run filtered out, or -failfast skipped, is no
	// verdict, and neither is a subtest that failed without the machine
	// failing.
	switch {
	case !ran || !reportEnabled():
	case err != nil:
		writeReport(t, newRejectedRecord(t, tok, err))
	case res.Failure != nil:
		writeReport(t, newFailureRecord(t, "replay", res.Failure, res.Records, res.states, tok, replayCommand(t.Name(), tok)))
	case passed:
		writeReport(t, newPassRecord(t, "replay", tok))
	}
}

// checkTest reports an error if rt is for a test other than test.
func (rt *replayToken) checkTest(test string) error {
	if rt.test != "" && rt.test != test {
		return fmt.Errorf("fuzztape: replay token is for test %s, not %s", rt.test, test)
	}
	return nil
}

// replay executes rt's input once against m in a subtest of t, with
// zero search and zero shrinking, and then checks the ops it selected
// against the trace rt carries, failing t if they differ. It returns
// the replay's Result, whether the subtest ran (-test.run may filter
// it out), whether it passed, and the trace check's error.
func (m Machine[S]) replay(t *testing.T, rt *replayToken, w *watchdog) (res Result, ran, passed bool, err error) {
	t.Helper()
	t.Logf("fuzztape: replaying token (seed %d, %d bytes)", rt.seed, len(rt.data))
	passed = t.Run("replay", func(t *testing.T) {
		ran = true
		m.runTape(t, rt.data, true, nil, &res, w, nil, &choiceLog{states: true})
	})
	if !ran {
		return res, ran, passed, nil
	}
	if rt.trace == nil {
		t.Logf("fuzztape: replay not verified: the token records no op trace")
		return res, ran, passed, nil
	}
	note, err := checkReplayTrace(rt.trace, m.Ops, res.Records)
	if err != nil {
		t.Error(err)
		return res, ran, passed, err
	}
	if note != "" {
		t.Logf("fuzztape: %s", note)
	}
	t.Logf("fuzztape: replay verified: selected the token's %d ops", len(rt.trace.ops))
	return res, ran, passed, nil
}

// checkReplayTrace reports an error unless records, the ops a replay
// of a machine with ops selected, begin with the ops tr records. A
// replay may select more: once a bug is fixed, the op that failed no
// longer ends the sequence, and the input's remaining bytes, if any,
// decode to more ops.
//
// It also returns a note, empty if ops has the names and weights the
// token was made with, saying how the op table changed. A changed table
// that still selects the token's ops is not an error: an op's own draws
// read the same bytes whichever op table selected it.
func checkReplayTrace[S any](tr *replayTrace, ops []Op[S], records []Record) (note string, err error) {
	if opTableHash(ops) != tr.table {
		note = fmt.Sprintf("the op table changed since the token was made: ops were added, removed, renamed, reordered or reweighted (%d ops then, %d now", tr.tableLen, len(ops))
		have := make(map[string]bool)
		for _, op := range ops {
			have[op.Name] = true
		}
		var gone []string
		for _, name := range tr.ops {
			if !have[name] {
				have[name] = true
				gone = append(gone, strconv.Quote(name))
			}
		}
		if len(gone) > 0 {
			note += "; no op named " + strings.Join(gone, ", ")
		}
		note += ")"
	}
	n := len(tr.ops)
	same := len(records) >= n
	for i := 0; same && i < n; i++ {
		same = records[i].Name == tr.ops[i]
	}
	if same {
		return note, nil
	}
	got := make([]string, len(records))
	for i, r := range records {
		got[i] = r.Name
	}
	why := note
	if why == "" {
		why = "the op table is unchanged, so Init, an op's draws, or a When decodes the input differently now"
	}
	return note, fmt.Errorf("fuzztape: replay token incompatible: replayed a different sequence: the token selected %d ops [%s], this code selected %d [%s]; %s",
		n, strings.Join(tr.ops, " "), len(got), strings.Join(got, " "), why)
}
