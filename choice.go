package fuzztape

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/tmc/fuzztape/internal/tapecodec"
)

// A choiceKind names the tape read that made a choice. Each kind has
// one decoding, in tape.go, and one encoding, in encodeChoice.
type choiceKind uint8

const (
	byteChoice     choiceKind = iota // Tape.Byte: one byte
	boolChoice                       // Tape.Bool: one byte, low bit
	intNChoice                       // Tape.IntN: a selector byte, then 8 bytes if it is 4 or more
	uint64Choice                     // Tape.Uint64: 8 bytes, little-endian
	bytesChoice                      // Tape.Bytes: an IntN length, then that many bytes
	rawBytesChoice                   // Tape.Advance: raw bytes consumed from Remaining
)

var choiceKindNames = [...]string{
	byteChoice:     "byte",
	boolChoice:     "bool",
	intNChoice:     "intN",
	uint64Choice:   "uint64",
	bytesChoice:    "bytes",
	rawBytesChoice: "advance",
}

func (k choiceKind) String() string {
	if int(k) < len(choiceKindNames) {
		return choiceKindNames[k]
	}
	return fmt.Sprintf("choiceKind(%d)", k)
}

// A choice is one decision decoded from a tape: one call of an
// exported Tape read, however many bytes it took. Reads a generator
// makes are choices of the read's kind; the generator itself is a span.
//
// This is the unit Hypothesis calls a choice and Hegel a draw: a value
// that can be edited and re-encoded in place, rather than a byte whose
// meaning depends on its neighbors.
type choice struct {
	kind  choiceKind
	off   int    // offset in the input where this choice's bytes start
	n     int    // bytes consumed from the input (0 if fully past the end)
	bound uint64 // for intN: n; for bytes: max; else 0
	value uint64 // decoded value (bytes: length)
	over  bool   // part or all served from zero fill
}

// A span groups the choices one op or one generator made. Spans nest;
// a span's choices include those of the spans inside it.
type span struct {
	label      string // op name, generator name, or "" for anonymous
	start, end int    // half-open range of choice indices
	depth      int
}

// A choiceLog records the choices and spans of one decoding. A tape
// records only when one is attached, and decoding is byte-for-byte the
// same either way: recording reads the tape's position, never moves it.
//
// The choices partition the consumed input: each one's bytes start
// where the previous one's ended, and the last ends at [Tape.Pos].
type choiceLog struct {
	choices []choice
	spans   []span
	open    []int // indices into spans of the spans not yet ended

	// sites, when non-nil, holds for each choice the source position of
	// the call that made it outside this package's own code, or the zero
	// site. It is for a failure report, which is rendered once, and costs
	// a stack walk per choice, so the shrinker's logs leave it off.
	sites []site

	// notes, when non-nil, collects the lines the sequence logged with
	// T.Logf, which an execution outside a test otherwise discards. Like
	// sites, it is for the failure report.
	notes *[]string

	// states, when set, fills in each Record's State: the system's
	// state after the op, formatted with %v. It is for a reported
	// failure, and false during search, Exec, Fuzz, and shrinking.
	states bool

	// targetOps records, per T.Target label, the 0-based op index at which
	// the label's highest score was last achieved during execution (-1 if
	// in Init). Populated by Machine.exec when a choiceLog is attached.
	targetOps map[string]int

	// swarm, when non-nil during fresh random case generation in Machine.Run,
	// biases op-selector bytes in-place toward a per-case op subset. Always
	// nil during Exec, Fuzz, Replay, and shrinking.
	swarm *swarmState

	// bias, when non-nil during fresh random case generation in Machine.Run,
	// biases value bytes in-place using standard Tape encodings. Always nil
	// during Exec, Fuzz, Replay, and shrinking.
	bias *genBias

	// reuse, when non-nil during fresh random case generation in
	// Machine.Run, copies earlier values over later ones in place.
	// Always nil during Exec, Fuzz, Replay, and shrinking.
	reuse *valueReuse

	// feats, when non-nil during Machine.Run's search, collects the
	// features the input reports with T.Feature. Always nil during Exec,
	// Fuzz, Replay, and shrinking.
	feats *featureLog
}

// prealloc sizes the choice-log slices before Machine.Init runs so that
// bookkeeping growth does not land inside a budget.Alloc window.
func (l *choiceLog) prealloc(inputLen, maxOps int) {
	wantChoices := max(inputLen, 64)
	if cap(l.choices) < wantChoices {
		l.choices = make([]choice, 0, wantChoices)
	}
	wantSpans := max(inputLen+32, maxOps*2+32)
	if cap(l.spans) < wantSpans {
		l.spans = make([]span, 0, wantSpans)
	}
	if cap(l.open) < 16 {
		l.open = make([]int, 0, 16)
	}
}

// reset clears l for reuse on the next case while keeping its backing arrays.
func (l *choiceLog) reset(sw *swarmState, bi *genBias, ru *valueReuse) {
	l.choices = l.choices[:0]
	l.spans = l.spans[:0]
	l.open = l.open[:0]
	l.sites = nil
	l.notes = nil
	l.states = false
	l.targetOps = nil
	l.swarm = sw
	l.bias = bi
	l.reuse = ru
}

// clone returns a compact copy of l safe to retain past the current case.
func (l *choiceLog) clone() *choiceLog {
	if l == nil {
		return nil
	}
	return &choiceLog{
		choices:   slices.Clone(l.choices),
		spans:     slices.Clone(l.spans),
		targetOps: l.targetOps,
	}
}

// begin starts recording a choice. It returns the choice's offset and
// the overrun state before it, and clears that state so that end can
// tell whether this choice is the one that ran off the input.
func (t *Tape) begin() (off int, was bool) {
	off, was = t.pos, t.over
	t.over = false
	return off, was
}

// end records the choice begun at off and restores the overrun state,
// which is sticky: once any read has run off the input, the tape has.
func (t *Tape) end(off int, was bool, kind choiceKind, bound, value uint64) {
	l := t.log
	l.choices = append(l.choices, choice{
		kind:  kind,
		off:   off,
		n:     t.pos - off,
		bound: bound,
		value: value,
		over:  t.over,
	})
	if l.sites != nil {
		l.sites = append(l.sites, drawSite())
	}
	t.over = t.over || was
}

// startSpan opens a span labelled label at the next choice. It does
// nothing unless a log is attached.
func (t *Tape) startSpan(label string) {
	if t.log == nil {
		return
	}
	t.log.openAt(label, len(t.log.choices))
}

// startSpanAt opens a span labelled label whose first choice is the
// one numbered start, as returned by mark.
func (t *Tape) startSpanAt(label string, start int) {
	if t.log == nil {
		return
	}
	t.log.openAt(label, start)
}

// endSpan ends the innermost open span. It does nothing unless a log is
// attached.
func (t *Tape) endSpan() {
	if t.log == nil || len(t.log.open) == 0 {
		return
	}
	t.log.closeTo(len(t.log.open) - 1)
}

// mark returns the index the next choice will have, for a span whose
// label is known only after its first choice: an op's, whose first
// choice selects it.
func (t *Tape) mark() int {
	if t.log == nil {
		return 0
	}
	return len(t.log.choices)
}

// depth returns the number of open spans, for closeSpans.
func (t *Tape) depth() int {
	if t.log == nil {
		return 0
	}
	return len(t.log.open)
}

// closeSpans ends every span opened at depth d or deeper. A span is
// left open when its op or generator unwinds — through [T.Rejectf], a
// panic, or a Goexit from [T.Fatalf] — and the caller that opened the
// enclosing span closes it on the way out.
func (t *Tape) closeSpans(d int) {
	if t.log == nil {
		return
	}
	t.log.closeTo(d)
}

func (l *choiceLog) openAt(label string, start int) {
	l.open = append(l.open, len(l.spans))
	l.spans = append(l.spans, span{label: label, start: start, end: -1, depth: len(l.open) - 1})
}

func (l *choiceLog) closeTo(d int) {
	for len(l.open) > d {
		i := l.open[len(l.open)-1]
		l.open = l.open[:len(l.open)-1]
		l.spans[i].end = len(l.choices)
	}
}

// A site is a source position, or the zero site for none.
type site struct {
	file string
	line int
}

// drawSite returns the position of the call that made the choice being
// recorded: the first frame outside this package's non-test code. A draw
// made inside the package on an op's behalf — by a [Gen] passed to
// [NewOp], say — has no such frame before the op loop, and yields the
// zero site.
func drawSite() site {
	var pcs [32]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, pkgPrefix) || strings.HasSuffix(f.File, "_test.go") {
			if strings.HasPrefix(f.Function, "runtime.") || strings.HasPrefix(f.Function, "testing.") {
				return site{}
			}
			return site{f.File, f.Line}
		}
		if runsOps(f.Function) || !more {
			return site{}
		}
	}
}

// runsOps reports whether name is the op loop or the call that applies
// one op, past which a stack walk finds only the caller of the machine.
func runsOps(name string) bool {
	rest := strings.TrimPrefix(name, pkgPrefix)
	return strings.HasPrefix(rest, "apply[") ||
		strings.HasPrefix(rest, "Machine[") && strings.HasSuffix(rest, ".exec")
}

// encodeChoice returns the bytes that decode, as a choice of c's kind
// and bound, to v, and whether there are any. It is the inverse of the
// tape's decoding: a shrinker edits a choice's value and writes the
// result over input[c.off:c.off+c.n].
//
// The encoding is the shortest one, which need not be the length of the
// original: an IntN of a boundary value takes one byte where an
// arbitrary one takes nine, so writing it back shifts every later
// choice. For a bytes choice the encoding is the length followed by v
// zero bytes; a caller keeping the original contents copies them over
// the zeros, which start at len(enc)-v.
func encodeChoice(c choice, v uint64) ([]byte, bool) {
	switch c.kind {
	case byteChoice:
		if v > 0xff {
			return nil, false
		}
		return []byte{byte(v)}, true
	case boolChoice:
		if v > 1 {
			return nil, false
		}
		return []byte{byte(v)}, true
	case uint64Choice:
		return binary.LittleEndian.AppendUint64(nil, v), true
	case intNChoice:
		return encodeIntN(nil, c.bound, v)
	case bytesChoice:
		if v > c.bound || c.bound >= 1<<63-1 {
			return nil, false
		}
		enc, ok := encodeIntN(nil, c.bound+1, v)
		if !ok {
			return nil, false
		}
		return append(enc, make([]byte, v)...), true
	case rawBytesChoice:
		if v > uint64(c.n) {
			return nil, false
		}
		return make([]byte, v), true
	}
	return nil, false
}

// encodeIntN appends the shortest encoding of v as Tape.IntN(n) decodes
// it. A selector byte below 4 stands for a boundary value; any other
// selector is followed by 8 bytes reduced modulo n, so v itself always
// has a 9-byte encoding.
func encodeIntN(b []byte, n, v uint64) ([]byte, bool) {
	return tapecodec.EncodeIntN(b, n, v)
}

// drawReport renders the choices log recorded while executing an input
// with result res, grouped by the op that made them: each choice's
// offset, kind and value, and the line that drew it where there is one.
// It is the draw-by-draw account of a failing input that the op
// sequence alone does not give, after the fashion of the draws
// Hypothesis prints for a falsifying example.
func drawReport(data []byte, log *choiceLog, res Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "fuzztape: draws (%d ops, %d choices, %d bytes):", len(res.Records), len(log.choices), len(data))
	source := sourceLines{}
	var ends []int // ends of the enclosing spans being printed
	next, op := 0, 0
	for i, c := range log.choices {
		for len(ends) > 0 && ends[len(ends)-1] <= i {
			ends = ends[:len(ends)-1]
		}
		for ; next < len(log.spans) && log.spans[next].start <= i; next++ {
			s := log.spans[next]
			switch {
			case next == 0 && s.label == "Init":
				if s.start == s.end {
					continue
				}
				b.WriteString("\n\tInit")
			case s.depth == 0:
				fmt.Fprintf(&b, "\n\top %d %s", op, s.label)
				if op < len(res.Records) {
					r := res.Records[op]
					if r.Args != "" {
						fmt.Fprintf(&b, "(%s)", r.Args)
					}
					switch r.Outcome {
					case Rejected:
						fmt.Fprintf(&b, " (rejected: %s)", r.Reason)
					case Failed:
						b.WriteString(" (failed)")
					}
				}
				op++
			case s.start < s.end:
				fmt.Fprintf(&b, "\n\t%s%s", strings.Repeat("  ", len(ends)), s.label)
			default:
				continue
			}
			ends = append(ends, s.end)
		}
		fmt.Fprintf(&b, "\n\t%s@%-4d %s", strings.Repeat("  ", len(ends)), c.off, formatChoice(data, c))
		if c.over {
			b.WriteString(" (past end)")
		}
		if log.sites != nil && log.sites[i].file != "" {
			s := log.sites[i]
			fmt.Fprintf(&b, "  %s:%d", filepath.Base(s.file), s.line)
			if src := source.line(s); src != "" {
				fmt.Fprintf(&b, "  | %s", src)
			}
		}
	}
	if log.notes != nil && len(*log.notes) > 0 {
		b.WriteString("\n\tnotes:")
		for _, line := range *log.notes {
			fmt.Fprintf(&b, "\n\t  %s", line)
		}
	}
	if f := res.Failure; f != nil {
		msg, _, _ := strings.Cut(f.Message, "\n")
		fmt.Fprintf(&b, "\n\tfailure: %s: %s", f.Phase, msg)
	}
	return b.String()
}

// formatChoice renders c's kind, bound and value.
func formatChoice(data []byte, c choice) string {
	switch c.kind {
	case byteChoice:
		return fmt.Sprintf("byte = %#02x", c.value)
	case boolChoice:
		return fmt.Sprintf("bool = %v", c.value == 1)
	case intNChoice:
		return fmt.Sprintf("intN(%d) = %d", c.bound, c.value)
	case uint64Choice:
		return fmt.Sprintf("uint64 = %d", c.value)
	case bytesChoice:
		content := New(data[c.off : c.off+c.n]).Bytes(int(c.bound))
		return fmt.Sprintf("bytes(max %d) = %q", c.bound, content)
	case rawBytesChoice:
		return fmt.Sprintf("advance(%d) = %q", c.value, data[c.off:c.off+c.n])
	}
	return fmt.Sprintf("%v = %d", c.kind, c.value)
}

// consumed returns the number of input bytes the logged choices read:
// the end of the last one that read any. Bytes past it were never read.
func (l *choiceLog) consumed() int {
	end := 0
	for _, c := range l.choices {
		end = max(end, c.off+c.n)
	}
	return end
}

// sourceLines reads source files for a draws report, each at most once.
type sourceLines map[string][]string

// line returns the trimmed text of the source line at s, or "" if the
// file cannot be read, as when the binary was built with -trimpath.
func (src sourceLines) line(s site) string {
	lines, ok := src[s.file]
	if !ok {
		if b, err := os.ReadFile(s.file); err == nil {
			lines = strings.Split(string(b), "\n")
		}
		src[s.file] = lines
	}
	if s.line < 1 || s.line > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[s.line-1])
}
