package fuzztape

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// reportFile is the -fuzztape.report setting: a file to which Run appends
// one JSON object per line for each failure it reports, each replay token
// it runs, and each health check it makes, so that a tool need not parse
// the test log. See the package documentation for the record format.
//
// Unlike the other settings, FUZZTAPE_REPORT is honored in a test
// binary too, as the flag's default, so that go test ./... can report
// from every package even when some do not import fuzztape and so
// reject the flag.
var reportFile = func() *stringSetting {
	s := new(stringSetting)
	if testing.Testing() {
		if err := setFromEnv("report", s); err != nil {
			settingErr = errors.Join(settingErr, err)
		}
	}
	setting("report", "append a JSON line for each failure, replay and health check of fuzztape Machine.Run to this file", s)
	return s
}()

// reportVersion is the v field of every record. It changes only when an
// existing field changes meaning; new fields may be added without it.
const reportVersion = 1

// startDir is the working directory when the package was initialized. A
// relative report file and every site are resolved against it, not
// against whatever directory a test has changed to by the time it fails.
var startDir, _ = os.Getwd()

// A failureRecord is a "failure" line of the report file.
type failureRecord struct {
	V       int    `json:"v"`
	Kind    string `json:"kind"` // "failure"
	Package string `json:"package,omitempty"`
	Test    string `json:"test"`
	// Source is where the failing input came from: "search" (Run's
	// random cases), "seed" (a saved corpus file), or "replay" (a
	// -fuzztape.replay token).
	Source  string `json:"source"`
	Phase   Phase  `json:"phase"`
	Op      int    `json:"op"`
	Message string `json:"message"`
	// Format is the unexpanded format string of the call that failed,
	// which, with Site, identifies the failure without its values.
	Format     string     `json:"format,omitempty"`
	Site       string     `json:"site,omitempty"`
	Panic      string     `json:"panic,omitempty"`
	Ops        []reportOp `json:"ops"`
	ShrunkFrom int        `json:"shrunk_from,omitempty"`
	Token      string     `json:"token"`
	Replay     string     `json:"replay"`
	Corpus     string     `json:"corpus,omitempty"`
}

// A reportOp is one op of a failureRecord.
type reportOp struct {
	Name    string `json:"name"`
	Args    string `json:"args,omitempty"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	State   string `json:"state,omitempty"`
}

// A passRecord is a "pass" line: a replay token that ran without failing.
type passRecord struct {
	V       int    `json:"v"`
	Kind    string `json:"kind"` // "pass"
	Package string `json:"package,omitempty"`
	Test    string `json:"test"`
	Source  string `json:"source"` // "replay"
	Token   string `json:"token"`
}

// A rejectedRecord is a "rejected" line: a replay token that was not
// run, or whose replay selected different ops than the token records,
// so that it gives no verdict on the input it carries.
type rejectedRecord struct {
	V       int    `json:"v"`
	Kind    string `json:"kind"` // "rejected"
	Package string `json:"package,omitempty"`
	Test    string `json:"test"`
	Source  string `json:"source"` // "replay"
	Token   string `json:"token"`
	Reason  string `json:"reason"`
}

// A healthRecord is a "health" line: the census Run takes after its
// random cases pass, and the checks it failed.
type healthRecord struct {
	V        int          `json:"v"`
	Kind     string       `json:"kind"` // "health"
	Package  string       `json:"package,omitempty"`
	Test     string       `json:"test"`
	Summary  string       `json:"summary"`
	Counts   healthCounts `json:"counts"`
	Ops      []healthOp   `json:"ops"`
	Notes    []string     `json:"notes,omitempty"`
	Failures []string     `json:"failures,omitempty"`
	Failed   bool         `json:"failed"`
}

// healthCounts is a health record's census: the numbers in its summary.
type healthCounts struct {
	Cases       int `json:"cases"`
	Valid       int `json:"valid"`
	Rejected    int `json:"rejected"`
	NoOpEnabled int `json:"no_op_enabled"`
	Overrun     int `json:"overrun"`
	OpsSelected int `json:"ops_selected"`
	OpsRejected int `json:"ops_rejected"`
}

// healthOp is one op's counts in a health record, summed over cases.
type healthOp struct {
	Name     string `json:"name"`
	Enabled  int    `json:"enabled"`
	Selected int    `json:"selected"`
	Applied  int    `json:"applied"`
	Rejected int    `json:"rejected"`
}

// reportEnabled reports whether a report file is set, so that callers
// can skip building records no one will read.
func reportEnabled() bool { return *reportFile != "" }

func newFailureRecord(t *testing.T, source string, f *Failure, records []Record, tok, replay string) *failureRecord {
	rec := &failureRecord{
		V:       reportVersion,
		Kind:    "failure",
		Package: currentTestBuild().pkg,
		Test:    userTestPath(t.Name()),
		Source:  source,
		Ops:     make([]reportOp, len(records)),
		Token:   tok,
		Replay:  replay,
	}
	if f != nil {
		rec.Phase, rec.Op, rec.Message, rec.Format = f.Phase, f.Op, f.Message, f.format
		rec.Site, rec.Panic = relSite(f.site), f.panicType
	}
	for i, r := range records {
		rec.Ops[i] = reportOp{Name: r.Name, Args: r.Args, Outcome: r.Outcome.String(), Reason: r.Reason, State: r.State}
	}
	return rec
}

func newPassRecord(t *testing.T, source, tok string) *passRecord {
	return &passRecord{V: reportVersion, Kind: "pass", Package: currentTestBuild().pkg, Test: userTestPath(t.Name()), Source: source, Token: tok}
}

func newRejectedRecord(t *testing.T, tok string, err error) *rejectedRecord {
	return &rejectedRecord{V: reportVersion, Kind: "rejected", Package: currentTestBuild().pkg, Test: userTestPath(t.Name()), Source: "replay", Token: tok, Reason: err.Error()}
}

func newHealthRecord(t *testing.T, h *health) *healthRecord {
	counts := h.counts()
	rec := &healthRecord{
		V:       reportVersion,
		Kind:    "health",
		Package: currentTestBuild().pkg,
		Test:    userTestPath(t.Name()),
		Summary: counts.summary(),
		Counts:  counts,
	}
	if !reportEnabled() {
		return rec
	}
	rec.Ops = make([]healthOp, len(h.names))
	for i, name := range h.names {
		rec.Ops[i] = healthOp{
			Name: name, Enabled: h.enabled[i], Selected: h.selected[i],
			Applied: h.applied[i], Rejected: h.rejected[i],
		}
	}
	return rec
}

// reportMu serializes this process's appends to the report file.
var reportMu sync.Mutex

// writeReport appends rec to the report file as one line, if a report
// file is set, and logs on t any error doing so. Each line is written
// with a single write to a file opened O_APPEND, so that the test
// binaries of several packages, which go test runs in parallel, can
// append to one file without interleaving their lines.
func writeReport(t *testing.T, rec any) {
	if !reportEnabled() {
		return
	}
	if err := appendReport(string(*reportFile), rec); err != nil {
		t.Logf("fuzztape: write report: %v", err)
	}
}

func appendReport(name string, rec any) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if !filepath.IsAbs(name) {
		name = filepath.Join(startDir, name)
	}
	reportMu.Lock()
	defer reportMu.Unlock()
	f, err := os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// moduleRoot is the directory holding the go.mod of the module in which
// the test runs, found by walking up from startDir, or "" if there is
// none.
var moduleRoot = sync.OnceValue(func() string {
	for dir := startDir; dir != ""; {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
})

// relSite rewrites a failure site, an absolute file:line, so that it
// does not depend on where the module is checked out: a file in the
// test's module is relative to the module root ("stack/stack.go:21"), a
// file in the module cache starts at its module path and version
// ("example.com/m@v1.2.0/x.go:5"), a file in GOROOT starts at
// "$GOROOT/", and any other file is its base name. A site that is not
// an absolute path, such as one built with -trimpath, is returned as is.
func relSite(site string) string {
	return relSiteIn(site, runtime.GOROOT())
}

func relSiteIn(site, goroot string) string {
	file, line := site, ""
	if i := strings.LastIndexByte(site, ':'); i >= 0 {
		file, line = site[:i], site[i:]
	}
	if !filepath.IsAbs(file) {
		return site
	}
	if root := moduleRoot(); root != "" {
		if rel, err := filepath.Rel(root, file); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel) + line
		}
	}
	// A downloaded toolchain lives inside the module cache.
	if goroot != "" {
		if rel, err := filepath.Rel(goroot, file); err == nil && filepath.IsLocal(rel) {
			return fmt.Sprintf("$GOROOT/%s%s", filepath.ToSlash(rel), line)
		}
	}
	slash := filepath.ToSlash(file)
	if _, after, ok := strings.Cut(slash, "/pkg/mod/"); ok {
		return after + line
	}
	return filepath.Base(file) + line
}
