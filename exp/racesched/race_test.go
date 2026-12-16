//go:build race

package racesched_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/racesched"
)

const childEnv = "RACESCHED_CHILD"

// TestChild runs racy machines; it is meant to fail. The parent tests
// start it in a child process, where its failure and the race
// detector's report count cannot fail them.
func TestChild(t *testing.T) {
	switch os.Getenv(childEnv) {
	case "run":
		t.Chdir(t.TempDir())
		lazyMachine().Run(t, 2000)
	case "repeat":
		// Executing one failing input again and again in one process
		// is what shrinking does. Each run must report the race anew.
		_, data, err := fuzztape.DecodeReplayToken(os.Getenv("RACESCHED_TOKEN"))
		if err != nil {
			t.Fatal(err)
		}
		n := 20
		raced := 0
		for range n {
			r := lazyMachine().Exec(data)
			if r.Failure != nil && strings.Contains(r.Failure.Message, "data race") {
				raced++
			}
		}
		fmt.Printf("repeat: %d/%d\n", raced, n)
	case "drain":
		t.Chdir(t.TempDir())
		drainMachine(false).Run(t, 500)
	case "step":
		t.Chdir(t.TempDir())
		drainMachine(true).Run(t, 500)
	case "steptoken":
		fmt.Printf("token: %s\n", drainMachine(true).EncodeReplayToken("TestChild", stepInput))
	case "nested":
		// One processor makes the two writers run back to back, with
		// nothing else between them that could order them.
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
		for _, withNested := range []bool{false, true} {
			const n = 20
			raced := 0
			for range n {
				r := nestedMachine(withNested).Exec([]byte{0})
				if r.Failure == nil {
					continue
				}
				if !strings.Contains(r.Failure.Message, ".(*nested).first") || !strings.Contains(r.Failure.Message, ".(*nested).second") {
					t.Fatalf("unexpected failure: %v", r.Failure)
				}
				raced++
			}
			fmt.Printf("nested=%v: %d/%d\n", withNested, raced, n)
		}
	case "plain":
		// An ordinary machine, not run by a Scheduler, whose op races
		// with a goroutine it starts.
		r := plainMachine().Exec([]byte{0})
		fmt.Printf("plain: records=%d failure=%v\n", len(r.Records), r.Failure)
	case "fail":
		t.Fatal("failing without a race")
	case "handoff":
		var order string
		r := handoffMachine(&order).Exec(handoffInput)
		raced := r.Failure != nil && strings.Contains(r.Failure.Message, "data race")
		fmt.Printf("handoff: order=%q race=%v\n", order, raced)
	case "drainfmt":
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
		defer racesched.SetStepTimeout(100 * time.Millisecond)()
		ch := make(chan struct{})
		defer close(ch)
		n := runtime.RaceErrors()
		r := fmtBlockedMachine(ch).Exec([]byte{0})
		fmt.Printf("drainfmt: reports=%d\nfailure: %v\n", runtime.RaceErrors()-n, r.Failure)
	}
}

// fmtBlockedMachine starts two goroutines that format with fmt; the
// second then blocks on ch, so the drain times out on it.
func fmtBlockedMachine(ch chan struct{}) fuzztape.Machine[*racesched.Scheduler] {
	return racesched.Wrap(fuzztape.Machine[*racesched.Scheduler]{
		Init: racesched.New,
		Ops: []fuzztape.Op[*racesched.Scheduler]{{Name: "start", Apply: func(_ *fuzztape.T, s *racesched.Scheduler) {
			s.Go("a", func() { _ = fmt.Sprintf("a%d", 1) })
			s.Go("b", func() {
				_ = fmt.Sprintf("b%d", 2)
				<-ch
			})
		}}},
		MaxOps: 1,
	})
}

// stepInput runs write, step, write: the first writer runs in the
// step, the state is formatted after it on replay, and the second
// writer runs in the drain.
var stepInput = []byte{0, 1, 0, 0}

// handoffInput steps first, second, second: first writes x and parks,
// then second parks at its Yield and, released again, writes x.
var handoffInput = []byte{0, 0, 0, 1, 0, 1}

func child(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestChild$", "-test.v"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var tokenRE = regexp.MustCompile(`-fuzztape\.replay=(ft1_[A-Za-z0-9_-]+)`)

var twoWritersRE = regexp.MustCompile(`op sequence \(2 ops\):\n\s+0: write\n\s+1: write\n`)

// TestRaceFailsCase is the GREEN half of TestCoreSchedHidesRace: the
// same lazy initialization, under racesched, fails a case whose report
// names both racing accesses, shrinks it, and replays it from its
// token, in a fresh process each time and repeatedly in one.
func TestRaceFailsCase(t *testing.T) {
	out, err := child(t, []string{childEnv + "=run"})
	if err == nil {
		t.Fatalf("racy machine passed; output:\n%s", out)
	}
	for _, want := range []string{
		"data race(s) between scheduled goroutines",
		"WARNING: DATA RACE",
		"Previous ",
		"racesched_test.(*lazy).get()",
		"programs_test.go:24", // l.cfg = 42, on both stacks
		"shrunk failing input",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if n := strings.Count(out, "racesched_test.(*lazy).get()"); n < 2 {
		t.Errorf("report names (*lazy).get %d times, want both stacks", n)
	}
	if strings.Contains(out, "failed to restore the stack") {
		t.Errorf("a report lost a stack")
	}
	if t.Failed() {
		t.Fatalf("output:\n%s", out)
	}
	m := tokenRE.FindAllStringSubmatch(out, -1)
	if m == nil {
		t.Fatalf("no replay token; output:\n%s", out)
	}
	tok := m[len(m)-1][1]

	const k = 10
	for i := range k {
		out, err := child(t, []string{childEnv + "=run"}, "-fuzztape.replay="+tok)
		if err == nil || !strings.Contains(out, "data race(s) between scheduled goroutines") {
			t.Fatalf("replay %d of %d did not report the race; output:\n%s", i+1, k, out)
		}
	}

	out, _ = child(t, []string{childEnv + "=repeat", "RACESCHED_TOKEN=" + tok})
	if !strings.Contains(out, "repeat: 20/20") {
		t.Fatalf("repeated execution in one process did not report every time; output:\n%s", out)
	}
}

// TestRaceFree runs programs that synchronize correctly through each
// supported primitive, with a Check that reads their state from the op
// goroutine. Any report fails the test.
func TestRaceFree(t *testing.T) {
	t.Chdir(t.TempDir())
	safeMachine().Run(t, 300)
}

// TestRaceAcrossHandoff checks a race that the scheduler's hand-off
// would hide if the race detector saw it: the second goroutine parks
// after the first's write, so the park, not the program, would order
// the two writes.
func TestRaceAcrossHandoff(t *testing.T) {
	out, _ := child(t, []string{childEnv + "=handoff"})
	if !strings.Contains(out, `handoff: order="first second second`) {
		t.Fatalf("input no longer selects the schedule; output:\n%s", out)
	}
	if !strings.Contains(out, "race=true") {
		t.Fatalf("race not reported; output:\n%s", out)
	}
}

// TestRaceNestedGo checks that a goroutine starting another, between
// two racing writes, does not order them. Go must not synchronize in a
// way the race detector sees; formatting the goroutine's label with fmt
// did, through fmt's sync.Pool, and hid most such races.
func TestRaceNestedGo(t *testing.T) {
	out, _ := child(t, []string{childEnv + "=nested"})
	for _, want := range []string{"nested=false: 20/20", "nested=true: 20/20"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q; output:\n%s", want, out)
		}
	}
	t.Log(strings.Join(nestedRE.FindAllString(out, -1), ", "))
}

var nestedRE = regexp.MustCompile(`nested=\w+: \d+/\d+`)

// TestRaceOutsideScheduler checks that Main's configuration leaves
// machines that do not use a Scheduler alone: a race between an op and
// a goroutine it starts, in a machine in the same test binary, is
// reported.
func TestRaceOutsideScheduler(t *testing.T) {
	out, err := child(t, []string{childEnv + "=plain"})
	if !strings.Contains(out, "plain: records=1") {
		t.Fatalf("machine did not run its op; output:\n%s", out)
	}
	if err == nil || !strings.Contains(out, "race detected during execution of test") {
		t.Fatalf("race not reported; output:\n%s", out)
	}
}

// TestDrainTimeoutNoRace checks that a drain timing out reports the
// timeout and nothing else. The op goroutine formats the error outside
// Wrap; formatting it with fmt while the scheduler hides its own
// synchronization would race with the goroutines that last used fmt's
// pool of printers.
func TestDrainTimeoutNoRace(t *testing.T) {
	out, _ := child(t, []string{childEnv + "=drainfmt"})
	if !strings.Contains(out, "b#2 did not reach a scheduling point within 100ms") {
		t.Fatalf("drain did not time out; output:\n%s", out)
	}
	if !strings.Contains(out, "drainfmt: reports=0\n") {
		t.Fatalf("drain timeout reported a race; output:\n%s", out)
	}
}

// newDeep calls New depth calls below its caller.
//
//go:noinline
func newDeep(t *fuzztape.T, depth int) *racesched.Scheduler {
	if depth == 0 {
		return racesched.New(t)
	}
	return newDeep(t, depth-1)
}

// TestNewDeepInInit checks that New finds Wrap's frame however deep in
// helpers Init calls it.
func TestNewDeepInInit(t *testing.T) {
	for _, depth := range []int{0, 40, 200} {
		m := racesched.Wrap(fuzztape.Machine[*racesched.Scheduler]{
			Init: func(t *fuzztape.T) *racesched.Scheduler { return newDeep(t, depth) },
			Ops:  []fuzztape.Op[*racesched.Scheduler]{{Name: "none", Apply: func(*fuzztape.T, *racesched.Scheduler) {}}},
		})
		if r := m.Exec(nil); r.Failure != nil {
			t.Errorf("depth %d: %v", depth, r.Failure.Message)
		}
	}
}

// TestNewNeedsWrap checks that under -race New fails a case whose
// machine is not run through Wrap, where the op goroutine's reads of
// scheduled state would be reported.
func TestNewNeedsWrap(t *testing.T) {
	m := fuzztape.Machine[*drain]{
		Init: func(t *fuzztape.T) *drain { return &drain{s: racesched.New(t)} },
		Ops:  []fuzztape.Op[*drain]{{Name: "none", Apply: func(*fuzztape.T, *drain) {}}},
	}
	r := m.Exec(nil)
	if r.Failure == nil || !strings.Contains(r.Failure.Message, "racesched.Wrap") {
		t.Fatalf("Failure = %v, want Wrap required", r.Failure)
	}
}

// mainChild runs TestChild in mode with Main configuring it afresh, as
// a test binary run by go test would be: with TMPDIR set to tmp and
// GORACE to gorace.
func mainChild(t *testing.T, mode, tmp, gorace string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.v")
	cmd.Env = append(os.Environ(), childEnv+"="+mode, "TMPDIR="+tmp, "GORACE="+gorace,
		"FUZZTAPE_RACESCHED_LOG=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// raceLogs returns the race logs under the directories Main made in
// tmp. It reads the directories rather than globbing, as tmp may hold
// glob metacharacters.
func raceLogs(t *testing.T, tmp string) []string {
	t.Helper()
	dirs, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	for _, d := range dirs {
		if !strings.HasPrefix(d.Name(), "racesched") {
			continue
		}
		files, err := os.ReadDir(filepath.Join(tmp, d.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasPrefix(f.Name(), "race.") {
				logs = append(logs, filepath.Join(tmp, d.Name(), f.Name()))
			}
		}
	}
	return logs
}

// TestMainTempDirName checks that Main keeps and names the race log
// when the temporary directory's path has a space, which GORACE would
// otherwise split, or glob metacharacters.
func TestMainTempDirName(t *testing.T) {
	for _, name := range []string{"space dir", "glob[1]"} {
		t.Run(name, func(t *testing.T) {
			tmp := filepath.Join(t.TempDir(), name)
			if err := os.Mkdir(tmp, 0o777); err != nil {
				t.Fatal(err)
			}
			out, _ := mainChild(t, "handoff", tmp, "")
			if !strings.Contains(out, "race=true") {
				t.Fatalf("race not reported; output:\n%s", out)
			}
			logs := raceLogs(t, tmp)
			if len(logs) != 1 || !strings.Contains(out, "race detector log: "+logs[0]+"\n") {
				t.Fatalf("race logs %q under %s; output:\n%s", logs, tmp, out)
			}
		})
	}
}

// TestMainHaltOnError checks that a user's GORACE=halt_on_error=1 does
// not stop the test binary at the first race, before the case shrinks.
func TestMainHaltOnError(t *testing.T) {
	out, _ := mainChild(t, "drain", t.TempDir(), "halt_on_error=1")
	if !strings.Contains(out, "data race(s) between scheduled goroutines") || !twoWritersRE.MatchString(out) {
		t.Fatalf("race not reported and shrunk; output:\n%s", out)
	}
}

// TestMainRemovesTempDir checks that Main removes its directory when
// the tests fail without a race, as when they pass.
func TestMainRemovesTempDir(t *testing.T) {
	for _, mode := range []string{"fail", ""} {
		tmp := t.TempDir()
		out, err := mainChild(t, mode, tmp, "")
		if (err != nil) != (mode == "fail") {
			t.Fatalf("mode %q: err = %v; output:\n%s", mode, err, out)
		}
		if left, _ := filepath.Glob(filepath.Join(tmp, "racesched*")); len(left) > 0 {
			t.Errorf("mode %q left %v", mode, left)
		}
	}
}

// TestDrainRace checks races first seen when the scheduler drains the
// goroutines left after the last op: the case must fail, shrink to two
// writers, and fail again from its token in a fresh process every time.
func TestDrainRace(t *testing.T) {
	out, err := child(t, []string{childEnv + "=drain"})
	if err == nil || !strings.Contains(out, "data race(s) between scheduled goroutines") {
		t.Fatalf("drain-time race not reported; output:\n%s", out)
	}
	if !twoWritersRE.MatchString(out) {
		t.Fatalf("did not shrink to two writers; output:\n%s", out)
	}
	m := tokenRE.FindAllStringSubmatch(out, -1)
	if m == nil {
		t.Fatalf("no replay token; output:\n%s", out)
	}
	replayRace(t, "drain", m[len(m)-1][1], twoWritersRE)
}

// TestDrainRaceAfterStep replays write, step, write, where the race is
// first seen in the drain. A state snapshot after the step would fall
// between the two writers and hide the race; New turns it off.
func TestDrainRaceAfterStep(t *testing.T) {
	out, _ := child(t, []string{childEnv + "=steptoken"})
	m := regexp.MustCompile(`token: (ft1_[A-Za-z0-9_-]+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no token; output:\n%s", out)
	}
	replayRace(t, "step", m[1], writeStepWriteRE)
}

var writeStepWriteRE = regexp.MustCompile(`op sequence \(3 ops\):\n\s+0: write\n\s+1: step\n\s+2: write\n`)

// replayRace replays tok in the child mode 10 times, each in a fresh
// process, and fails t unless every replay reports the race after
// running ops.
func replayRace(t *testing.T, mode, tok string, ops *regexp.Regexp) {
	t.Helper()
	const k = 10
	raced := 0
	for range k {
		out, err := child(t, []string{childEnv + "=" + mode}, "-fuzztape.replay="+tok)
		if err != nil && strings.Contains(out, "data race(s) between scheduled goroutines") {
			if !ops.MatchString(out) {
				t.Fatalf("replay ran other ops; output:\n%s", out)
			}
			raced++
		}
	}
	if raced != k {
		t.Fatalf("token %s replayed the race %d of %d times", tok, raced, k)
	}
}

// TestBubbleRefused checks that New fails a case run in a synctest
// bubble, where a race would end the whole test before the case could
// shrink.
func TestBubbleRefused(t *testing.T) {
	m := drainMachine(false)
	m.Bubble = true
	var r fuzztape.Result
	synctest.Test(t, func(*testing.T) { r = m.Exec(nil) })
	if r.Failure == nil || !strings.Contains(r.Failure.Message, "do not set Machine.Bubble under -race") {
		t.Fatalf("Failure = %v, want the bubble refused", r.Failure)
	}
}
