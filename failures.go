package fuzztape

import (
	"errors"
	"flag"
	"testing"
	"time"
)

// failuresFlag is the -fuzztape.failures flag, registered only in a test
// binary as seedFlag is.
var failuresFlag = func() *failuresValue {
	v := new(failuresValue)
	if testing.Testing() {
		flag.Var(v, "fuzztape.failures", "how many failures fuzztape Machine.Run reports: \"first\" (the default) stops at the first, \"all\" keeps searching and reports each distinct one")
	}
	return v
}()

// A failuresValue is the -fuzztape.failures flag. Its zero value is
// "first".
type failuresValue struct{ all bool }

func (v *failuresValue) String() string {
	if v.all {
		return "all"
	}
	return "first"
}

func (v *failuresValue) Set(s string) error {
	switch s {
	case "first":
		v.all = false
	case "all":
		v.all = true
	default:
		return errors.New("want \"first\" or \"all\"")
	}
	return nil
}

// A failures is the distinct failures one [Machine.Run] has found, in the
// order found. Two failures are the same when [Failure.sameAs] says so:
// the identity shrinking preserves.
//
// With -fuzztape.failures=all, Run keeps trying the rest of its cases
// after its first failure, so that a bug masked by a commoner one is
// still reported. Each failure of a new
// kind is reported, shrunk, and saved like the first; a failure of a kind
// already found is counted and not reported again, since its shrunk input
// is already in the log.
type failures struct {
	found []*Failure
	dups  int
	until time.Time // when to stop searching; zero means no limit
}

// add records f and reports whether it is of a new kind. The first call
// also fixes when the search for more stops: halfway from now to t's
// deadline, leaving the rest of the time for the shrinks of what it finds,
// each of which in turn takes at most half of what remains.
func (fs *failures) add(t *testing.T, f *Failure) bool {
	for _, g := range fs.found {
		if g.sameAs(f) {
			fs.dups++
			return false
		}
	}
	if len(fs.found) == 0 {
		if td, ok := t.Deadline(); ok {
			now := time.Now()
			fs.until = now.Add(td.Sub(now) / 2)
		}
	}
	fs.found = append(fs.found, f)
	return true
}

// failFast reports whether go test -failfast is set. Under it
// testing.T.Run starts no subtest once one has failed, so a search for
// more failures, which runs each case as a subtest, would try nothing
// until its deadline.
func failFast() bool {
	f := flag.Lookup("test.failfast")
	return f != nil && f.Value.String() == "true"
}

// more reports whether Run should try another case after its first
// failure.
func (fs *failures) more() bool {
	return fs.until.IsZero() || time.Now().Before(fs.until)
}

// again runs a case after Run's first failure, as the subtest name of t.
// The case runs outside the test, so that a failure of a kind already
// found does not report again; a failure of a new kind is replayed under
// the test, which reports it with its op sequence. It returns the case's
// result, the choices it decoded to, and whether its failure is of a new
// kind. A failure that does not recur on that replay is logged and left
// for Run's shrink, whose replays decide whether it is shrunk or saved as
// found.
//
// Under Bubble the case needs a test to run in, and a failure under a test
// cannot be taken back, so Run does not call again for a Bubble machine:
// it stops at the first failure.
func (m Machine[S]) again(t *testing.T, name string, data []byte, w *watchdog, fs *failures, sw *swarmState, bi *genBias, ru *valueReuse) (r Result, log *choiceLog, novel bool) {
	log = &choiceLog{swarm: sw, bias: bi, reuse: ru}
	t.Run(name, func(t *testing.T) {
		r = m.exec1(data, nil, log)
		w.tick()
		if r.Failure == nil {
			return
		}
		if novel = fs.add(t, r.Failure); !novel {
			t.Logf("fuzztape: fails as an earlier case did (%v); not reported again", r.Failure)
			return
		}
		var replay Result
		m.runTape(t, data, true, nil, &replay, w, nil, nil)
		if replay.Failure == nil {
			t.Logf("fuzztape: failed outside the test (%v) but passed when replayed under it", r.Failure)
		}
	})
	return r, log, novel
}
