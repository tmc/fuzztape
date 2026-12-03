package sched_test

import (
	"maps"
	"testing"

	"github.com/tmc/fuzztape/sched"
)

// A program has at most three workers with at most two accesses each. x and y
// read registers, X and Y write them. Number the accesses in program order
// within each worker so the same instruction has the same ID in every run.
type access struct {
	id    int
	label byte
}

func reg(label byte) int {
	if label == 'X' || label == 'x' {
		return 0
	}
	return 1
}

func writes(label byte) bool { return label == 'X' || label == 'Y' }

func conflict(a, b string) bool {
	return reg(a[0]) == reg(b[0]) && (writes(a[0]) || writes(b[0]))
}

type outcome struct {
	regs [2]int
	read [6]int
	// Each bit names a read that failed the assertion "already written".
	failed uint8
}

// Two linearizations of a program give the same trace precisely when they
// agree on the order of every dependent pair. Each worker's own instructions
// have fixed order. Record the other constraints independently of the search.
func traceKey(log []access) [6]uint8 {
	var before [6]uint8
	for i, b := range log {
		for _, a := range log[:i] {
			if reg(a.label) == reg(b.label) && (writes(a.label) || writes(b.label)) {
				before[b.id] |= 1 << a.id
			}
		}
	}
	return before
}

type exploration struct {
	runs     int
	orders   map[string]bool
	traces   map[[6]uint8]bool
	outcomes map[outcome]bool
}

func exploreProgram(t *testing.T, workers []string, dependent func(string, string) bool) exploration {
	t.Helper()
	e := exploration{
		orders:   make(map[string]bool),
		traces:   make(map[[6]uint8]bool),
		outcomes: make(map[outcome]bool),
	}
	var steps int
	for _, worker := range workers {
		steps += len(worker)
	}
	starts, finishes := 0, 0
	e.runs = sched.Explore(t, dependent, func(t *testing.T, s *sched.Scheduler) func() {
		starts++
		var state outcome
		var log []access
		for worker, code := range workers {
			s.Go(code[:1], func() {
				for pc := range len(code) {
					if pc > 0 {
						s.YieldAt(code[pc : pc+1])
					}
					a := access{2*worker + pc, code[pc]}
					r := reg(a.label)
					if writes(a.label) {
						state.regs[r] = a.id + 1
					} else {
						state.read[a.id] = state.regs[r]
						if state.read[a.id] == 0 {
							state.failed |= 1 << a.id
						}
					}
					log = append(log, a)
				}
			})
		}
		return func() {
			finishes++
			if len(log) != steps {
				t.Errorf("workers %q: finish after %d steps, want %d", workers, len(log), steps)
			}
			var order []byte
			for _, a := range log {
				order = append(order, byte('a'+a.id))
			}
			e.orders[string(order)] = true
			e.traces[traceKey(log)] = true
			e.outcomes[state] = true
		}
	})
	if e.runs != starts || e.runs != finishes {
		t.Fatalf("workers %q: %d runs, %d starts, %d finishes", workers, e.runs, starts, finishes)
	}
	return e
}

func TestDPORGenerated(t *testing.T) {
	// Generate every assignment of reads/writes on two registers to the
	// four instruction slots. The respective counts of all linearizations
	// are 4!/(2!2!) and 4!/2!, irrespective of what the instructions do.
	const labels = "xXyY"
	for _, shape := range []struct {
		workers int
		orders  int
	}{{2, 6}, {3, 12}} {
		var exhaustive, reduced, traces, outcomes int
		for p := range 256 {
			var code [4]byte
			for i := range code {
				code[i] = labels[(p>>(2*i))&3]
			}
			workers := []string{string(code[:2]), string(code[2:])}
			if shape.workers == 3 {
				workers = []string{string(code[:2]), string(code[2:3]), string(code[3:])}
			}

			all := exploreProgram(t, workers, nil)
			if all.runs != shape.orders || len(all.orders) != shape.orders {
				t.Fatalf("workers %q: exhaustive ran %d schedules (%d distinct), want %d", workers, all.runs, len(all.orders), shape.orders)
			}
			dpor := exploreProgram(t, workers, conflict)
			if !maps.Equal(dpor.traces, all.traces) || !maps.Equal(dpor.outcomes, all.outcomes) {
				t.Fatalf("workers %q: DPOR traces %v, want %v; outcomes %v, want %v", workers, dpor.traces, all.traces, dpor.outcomes, all.outcomes)
			}
			exhaustive += all.runs
			reduced += dpor.runs
			traces += len(all.traces)
			outcomes += len(all.outcomes)
		}
		t.Logf("%d workers, 256 programs: exhaustive %d, DPOR %d, trace classes %d, outcomes %d", shape.workers, exhaustive, reduced, traces, outcomes)
		if reduced >= exhaustive {
			t.Errorf("DPOR ran %d schedules, exhaustive ran %d", reduced, exhaustive)
		}
	}
}

// The conflict is hidden behind an independent step of the second worker.
// Selecting only workers that conflict at the root loses the failure x == 1.
func TestDPORDelayedWrite(t *testing.T) {
	for _, test := range []struct {
		name      string
		dependent func(string, string) bool
	}{{"exhaustive", nil}, {"DPOR", conflict}} {
		t.Run(test.name, func(t *testing.T) {
			seen := map[int]bool{}
			n := sched.Explore(t, test.dependent, func(t *testing.T, s *sched.Scheduler) func() {
				x := 0
				s.Go("X", func() { x = 1 })
				s.Go("y", func() {
					s.YieldAt("X")
					x = 2
				})
				return func() { seen[x] = true }
			})
			if !seen[1] || !seen[2] {
				t.Errorf("final x = %v, want both 1 (failure) and 2 (pass)", seen)
			}
			t.Logf("%d schedules", n)
		})
	}
}

// The child with the conflicting write did not exist when the first writer
// ran. Reversing those writes requires backtracking to its parent's step.
// Moving the flag write earlier suppresses the child altogether.
func TestDPORConditionalSpawn(t *testing.T) {
	type result struct {
		x       int
		spawned bool
	}
	want := map[result]bool{{1, false}: true, {1, true}: true, {2, true}: true}
	for _, test := range []struct {
		name      string
		dependent func(string, string) bool
	}{{"exhaustive", nil}, {"DPOR", conflict}} {
		t.Run(test.name, func(t *testing.T) {
			seen := map[result]bool{}
			n := sched.Explore(t, test.dependent, func(t *testing.T, s *sched.Scheduler) func() {
				var r result
				var flag bool
				s.Go("X", func() { r.x = 1 })
				s.Go("y", func() {
					if !flag {
						r.spawned = true
						s.Go("X", func() { r.x = 2 })
					}
				})
				s.Go("Y", func() { flag = true })
				return func() { seen[r] = true }
			})
			if !maps.Equal(seen, want) {
				t.Errorf("conditional spawn reached %v, want %v", seen, want)
			}
			t.Logf("%d schedules", n)
		})
	}
}
