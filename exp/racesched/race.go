//go:build race

package racesched

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"unsafe"

	"github.com/tmc/fuzztape"
)

// The technique — hide the scheduler's own synchronization from the
// race detector with runtime.RaceDisable, and add back by hand the
// edges of the primitives whose hand-off goes through the scheduler —
// follows go-dst-kit's race detection under simulation
// (github.com/prince776/go-dst-kit, internal/sched).

// raceOff and raceOn bracket a region whose synchronization the race
// detector does not see. They nest. Memory accesses in the region are
// still checked; only acquires and releases are dropped.
func raceOff() { runtime.RaceDisable() }
func raceOn()  { runtime.RaceEnable() }

func raceAcquire(p unsafe.Pointer)      { runtime.RaceAcquire(p) }
func raceRelease(p unsafe.Pointer)      { runtime.RaceRelease(p) }
func raceReleaseMerge(p unsafe.Pointer) { runtime.RaceReleaseMerge(p) }

// logEnv names the race log prefix [Main] configured. Its presence
// tells a child process that it is the configured one.
const logEnv = "FUZZTAPE_RACESCHED_LOG"

// opSideName is the symbol name of opSide.
var opSideName = runtime.FuncForPC(reflect.ValueOf(opSide).Pointer()).Name()

// suppressions keeps the race detector from reporting, or counting,
// races that have an access on the op goroutine of a machine run
// through Wrap. The op goroutine never acquires a scheduled goroutine's
// history (that would order every goroutine it later starts after all
// of them), so an op or Check reading state a scheduled goroutine wrote
// is unordered with it. Under the scheduler the two never run at once,
// so such a report is never a race in the program. Every such access
// has an opSide frame on its stack. A scheduled goroutine's has none,
// and neither does an access in a machine not run through Wrap, unless
// they run from inside a wrapped callback: see Wrap.
var suppressions = "race:" + opSideName + "\n"

// Main runs the tests in m with the race detector configured for
// [Scheduler], and returns the exit code. Call it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(racesched.Main(m)) }
//
// The race detector reads its options once, at process start, so under
// -race Main runs the test binary again as a child with GORACE set:
// reports go to a log file the scheduler reads after each step,
// suppress_equal_stacks=0 so a race found again while shrinking is
// reported again, and a suppression file drops accesses made on the op
// goroutine of a machine run through [Wrap]. Machines not run through
// Wrap, and other tests in the binary, are checked as usual, unless
// run from inside a wrapped callback.
// The log is removed if the tests pass; otherwise Main prints its path.
// Without -race Main just runs m.
func Main(m *testing.M) int {
	if os.Getenv(logEnv) != "" {
		return m.Run()
	}
	code, err := runChild()
	if err != nil {
		fmt.Fprintf(os.Stderr, "racesched: %v\n", err)
		return 1
	}
	return code
}

func runChild() (int, error) {
	dir, err := os.MkdirTemp("", "racesched")
	if err != nil {
		return 0, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(dir)
		}
	}()
	supp := filepath.Join(dir, "suppressions")
	if err := os.WriteFile(supp, []byte(suppressions), 0o666); err != nil {
		return 0, err
	}
	logPrefix := filepath.Join(dir, "race")
	qlog, err := goraceQuote(logPrefix)
	if err != nil {
		return 0, err
	}
	qsupp, err := goraceQuote(supp)
	if err != nil {
		return 0, err
	}
	// Later options override earlier ones, so these follow the user's.
	gorace := strings.TrimSpace(os.Getenv("GORACE") +
		" log_path=" + qlog +
		" suppressions=" + qsupp +
		" suppress_equal_stacks=0 suppress_equal_addresses=0 halt_on_error=0")
	cmd := exec.Command(os.Args[0], os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "GORACE="+gorace, logEnv+"="+logPrefix)
	err = cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return 0, fmt.Errorf("run test binary: %w", err)
		}
		code = ee.ExitCode()
	}
	if code != 0 {
		if logs := raceLogs(dir); len(logs) > 0 {
			keep = true
			fmt.Fprintf(os.Stderr, "racesched: race detector log: %s\n", strings.Join(logs, " "))
		}
	}
	return code, nil
}

// raceLogs returns the race detector's logs in dir, named for the log
// prefix and a process ID. It reads dir rather than globbing, as dir's
// path may hold glob metacharacters.
func raceLogs(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var logs []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "race.") {
			logs = append(logs, filepath.Join(dir, e.Name()))
		}
	}
	return logs
}

// goraceQuote quotes s as a GORACE option value. The race detector
// splits options at spaces, commas and colons, outside quotes, and
// has no escapes.
func goraceQuote(s string) (string, error) {
	switch {
	case !strings.Contains(s, `"`):
		return `"` + s + `"`, nil
	case !strings.Contains(s, "'"):
		return "'" + s + "'", nil
	}
	return "", fmt.Errorf("cannot quote %q for GORACE", s)
}

// A detector finds the races reported since the last check, by the
// race detector's report count, and reads their text from the log.
type detector struct {
	path     string // this process's log file
	off      int64  // bytes of the log already read
	seen     int    // runtime.RaceErrors at the last check
	reported bool   // the case has already failed with a race
}

// start records the current log position and report count. It fails t
// if the process was not configured by Main, or if the machine runs in
// a synctest bubble: there, testing/synctest.Test fails the whole test
// with FailNow when the race detector reports anything, so the first
// race would end Machine.Run before it could shrink the case.
func (d *detector) start(t *fuzztape.T) {
	prefix := os.Getenv(logEnv)
	if prefix == "" {
		t.Fatalf("racesched: under -race the test binary must be started by racesched.Main; add\n\tfunc TestMain(m *testing.M) { os.Exit(racesched.Main(m)) }")
	}
	if !underWrap() {
		t.Fatalf("racesched: under -race the machine must be run through racesched.Wrap")
	}
	if inBubble() {
		t.Fatalf("racesched: do not set Machine.Bubble under -race; a race inside a synctest bubble ends the whole test, so the case could not be shrunk")
	}
	d.path = prefix + "." + strconv.Itoa(os.Getpid())
	if fi, err := os.Stat(d.path); err == nil {
		d.off = fi.Size()
	}
	d.seen = runtime.RaceErrors()
}

// underWrap reports whether New's caller runs under Wrap. It looks at
// the whole stack, however deep in helpers Init calls New.
func underWrap() bool {
	for pc := make([]uintptr, 64); ; pc = make([]uintptr, 2*len(pc)) {
		n := runtime.Callers(3, pc)
		frames := runtime.CallersFrames(pc[:n])
		for {
			f, more := frames.Next()
			if f.Function == opSideName {
				return true
			}
			if !more {
				break
			}
		}
		if n < len(pc) {
			return false
		}
	}
}

// inBubble reports whether the caller is in a synctest bubble, where
// Wait returns rather than panicking.
func inBubble() (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	synctest.Wait()
	return true
}

// check fails the case with fail if the race detector reported a race
// since the last check. Only the first such check in a case fails it;
// later ones, such as the drain's after a failed Step, only consume the
// log.
func (s *Scheduler) check(fail func(format string, args ...any)) {
	d := &s.det
	n := runtime.RaceErrors()
	if n <= d.seen {
		return
	}
	k := n - d.seen
	d.seen = n
	text, err := d.read()
	if d.reported {
		return
	}
	d.reported = true
	if err != nil {
		text = fmt.Sprintf("(reading race log: %v)", err)
	}
	fail("racesched: %d data race(s) between scheduled goroutines\nschedule: %s\n%s", k, s, text)
}

// read returns the log text written since the last read.
func (d *detector) read() (string, error) {
	f, err := os.Open(d.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Seek(d.off, io.SeekStart); err != nil {
		return "", err
	}
	b, err := io.ReadAll(f)
	d.off += int64(len(b))
	return string(bytes.TrimSpace(b)), err
}
