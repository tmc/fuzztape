package fuzztape

import (
	"bytes"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"
)

var (
	suffixBench = flag.Bool("fuzztape.suffixbench", false, "run the equal-wall-time extendSuffix benchmark")
	suffixArm   = flag.String("fuzztape.suffixarm", "both", "extendSuffix arm to run: on, off, or both")
)

func TestExtendSuffix(t *testing.T) {
	m := opMutTestMachine()
	data := slices.Concat(encodeOp(0, 111), encodeOp(1, 222), encodeOp(2, 333))
	log := new(choiceLog)
	m.exec1(data, nil, log)
	ops := opRegions(log, len(data))
	if len(ops) != 3 {
		t.Fatalf("len(ops) = %d, want 3", len(ops))
	}
	rng := rand.New(rand.NewSource(1))
	out, ok := extendSuffix(rng, data, log, 1)
	if !ok {
		t.Fatal("extendSuffix(focusOp=1) returned ok=false")
	}
	cut := ops[1].end
	if !bytes.Equal(out[:cut], data[:cut]) || len(out) <= cut || len(out) > maxMutant {
		t.Fatalf("bad output: len=%d cut=%d prefixOK=%v", len(out), cut, bytes.Equal(out[:cut], data[:cut]))
	}
	if got := decodeTrace(m, out); len(got) < 2 || got[0] != "a(111)" || got[1] != "b(222)" {
		t.Fatalf("decoded trace = %v, want prefix [a(111) b(222)]", got)
	}
	for _, tc := range []struct {
		log *choiceLog
		op  int
	}{{nil, 0}, {log, -1}, {log, 3}} {
		if _, ok := extendSuffix(rng, data, tc.log, tc.op); ok {
			t.Errorf("extendSuffix(log!=nil=%v, op=%d) = ok, want false", tc.log != nil, tc.op)
		}
	}
}

func TestExtendSuffixStatelessGuard(t *testing.T) {
	run := func(noSuffixExt bool) [][]byte {
		s := newSearch(7, 40)
		s.maxOps, s.noSuffixExt = 1, noSuffixExt
		var seq [][]byte
		for range 40 {
			d := s.next()
			seq = append(seq, slices.Clone(d))
			s.observe(d, &choiceLog{}, map[string]float64{"v": 1})
		}
		return seq
	}
	a, b := run(true), run(false)
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			t.Fatalf("MaxOps=1 diverged at case %d", i)
		}
	}
}

type timedBench struct {
	name, group string
	run         func(seed int64, budget time.Duration, noSuffixExt bool) (bool, time.Duration, int)
}

func timedTarget[S any](name, group string, newM func() (Machine[S], func())) timedBench {
	return timedBench{name, group, func(seed int64, budget time.Duration, noSuffixExt bool) (bool, time.Duration, int) {
		m, afterCase := newM()
		s := newSearch(seed, 400)
		s.noSuffixExt = noSuffixExt
		if m.MaxOps > 0 {
			s.maxOps = m.MaxOps
		}
		start, found, cases := time.Now(), false, 0
		hunt(s, 500_000, func(i int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
			cases = i + 1
			log := &choiceLog{swarm: swarmFor(s, m.Ops)}
			r := m.exec1(data, nil, log)
			if afterCase != nil {
				afterCase()
			}
			if r.Failure != nil {
				found = true
				return nil, log, false, false
			}
			if !r.hasApplied() {
				log = nil
			}
			return r.targets, log, true, time.Since(start) < budget
		})
		elapsed := time.Since(start)
		if !found && elapsed < budget {
			elapsed = budget
		}
		return found, elapsed, cases
	}}
}

func reportRare(ft *T, seen map[string]int, caseNum int, keys map[string]bool, steps int, invlen bool) {
	if caseNum < 20 {
		return
	}
	score := 1.0
	if invlen {
		score = 1.0 / float64(max(steps, 1))
	}
	for k := range keys {
		if float64(seen[k])/float64(caseNum) <= 0.5 {
			ft.Target(score, k)
		}
	}
}

type rareState struct {
	a, b, c, steps int
	f1, f2, bug    bool
	keys           map[string]bool
}

func lock8Target(invlen bool) func() (Machine[*rareState], func()) {
	combo := [8]int{3, 0, 5, 2, 1, 4, 3, 2}
	return func() (Machine[*rareState], func()) {
		seen, caseNum := map[string]int{}, 0
		var last *rareState
		m := Machine[*rareState]{
			MaxOps: 24,
			Init:   func(*T) *rareState { last = &rareState{keys: map[string]bool{}}; return last },
			Ops: []Op[*rareState]{{Name: "click", Apply: func(ft *T, s *rareState) {
				b := ft.IntN(6)
				s.steps++
				for _, u := range []string{"u0", "u1", "u2", "u3"} {
					s.keys[u] = true
				}
				if s.a < len(combo) && b == combo[s.a] {
					s.a++
					s.keys[fmt.Sprintf("p%d", s.a)] = true
				} else {
					s.a = 0
					s.keys["reset"] = true
				}
			}}},
			Check: func(ft *T, s *rareState) {
				if s.a == len(combo) {
					ft.Fatalf("unlocked")
				}
				reportRare(ft, seen, caseNum, s.keys, s.steps, invlen)
			},
		}
		return m, func() {
			caseNum++
			for k := range last.keys {
				seen[k]++
			}
		}
	}
}

func tuiWorkflowTarget(invlen bool) func() (Machine[*rareState], func()) {
	return func() (Machine[*rareState], func()) {
		seen, caseNum := map[string]int{}, 0
		var last *rareState
		m := Machine[*rareState]{
			MaxOps: 24,
			Init:   func(*T) *rareState { last = &rareState{keys: map[string]bool{}}; return last },
			Ops: []Op[*rareState]{{Name: "act", Apply: func(ft *T, s *rareState) {
				acts := []string{"d0", "d1", "d2", "d3", "d4", "d5", "d6", "d7", "t0", "t1", "t2", "t3"}
				if s.b == 0 {
					if s.a == 1 {
						acts = append(acts, "m1")
					} else if s.a == 3 {
						acts = append(acts, "m2", "m3")
					}
				} else {
					acts = append(acts, "close", "flt", "s1", "s2")
					if s.b == 2 && s.f1 && s.c == 2 {
						acts = append(acts, "apply")
						if s.f2 {
							acts = append(acts, "confirm")
						}
					}
				}
				s.steps++
				switch act := acts[ft.IntN(len(acts))]; act {
				case "t0", "t1", "t2", "t3":
					s.a, s.b, s.c, s.f1, s.f2 = int(act[1]-'0'), 0, 0, false, false
				case "m1", "m2", "m3":
					s.b = int(act[1] - '0')
				case "close":
					s.b, s.c, s.f1, s.f2 = 0, 0, false, false
				case "flt":
					s.f1 = !s.f1
					s.f2 = s.f2 && s.f1
				case "s1":
					s.c, s.f2 = 1, false
				case "s2":
					s.c = 2
				case "apply":
					s.f2 = s.b == 2 && s.f1 && s.c == 2
				case "confirm":
					s.bug = s.a == 3 && s.b == 2 && s.f1 && s.c == 2 && s.f2
				}
				s.keys[fmt.Sprintf("t%d:m%d:f%v:s%d:a%v", s.a, s.b, s.f1, s.c, s.f2)] = true
			}}},
			Check: func(ft *T, s *rareState) {
				if s.bug {
					ft.Fatalf("tui bug")
				}
				reportRare(ft, seen, caseNum, s.keys, s.steps, invlen)
			},
		}
		return m, func() {
			caseNum++
			for k := range last.keys {
				seen[k]++
			}
		}
	}
}

func protoSessionTarget(invlen bool) func() (Machine[*rareState], func()) {
	return func() (Machine[*rareState], func()) {
		seen, caseNum := map[string]int{}, 0
		var last *rareState
		m := Machine[*rareState]{
			MaxOps: 24,
			Init:   func(*T) *rareState { last = &rareState{keys: map[string]bool{}}; return last },
			Ops: []Op[*rareState]{{Name: "cmd", Apply: func(ft *T, s *rareState) {
				c := ft.IntN(12)
				s.steps++
				if c == s.a && s.a < 6 {
					s.a++
				} else if c < 6 {
					s.a = 0
				}
				s.keys[fmt.Sprintf("s%d", s.a)] = true
			}}},
			Check: func(ft *T, s *rareState) {
				if s.a == 6 {
					ft.Fatalf("proto bug")
				}
				reportRare(ft, seen, caseNum, s.keys, s.steps, invlen)
			},
		}
		return m, func() {
			caseNum++
			for k := range last.keys {
				seen[k]++
			}
		}
	}
}

func parserNonMonoTarget() func() (Machine[*rareState], func()) {
	const wantHdr, wantPay = 777_777, 333_333
	return func() (Machine[*rareState], func()) {
		return Machine[*rareState]{
			MaxOps: 16,
			Init:   func(*T) *rareState { return new(rareState) },
			Ops: []Op[*rareState]{
				NewOp("hdr", IntRange(0, 1<<20), func(_ *T, s *rareState, v int) { s.a = v }),
				NewOp("pay", IntRange(0, 1<<20), func(_ *T, s *rareState, v int) { s.b = v }),
				{Name: "nop", Apply: func(*T, *rareState) {}},
			},
			Check: func(ft *T, s *rareState) {
				ft.Target(-float64(max(s.a-wantHdr, wantHdr-s.a)+max(s.b-wantPay, wantPay-s.b)), "dist")
				if s.a == wantHdr && s.b == wantPay {
					ft.Fatalf("tlv bug")
				}
			},
		}, nil
	}
}

func ledgerNonMonoTarget() func() (Machine[*rareState], func()) {
	const wantLimit = 54_321
	return func() (Machine[*rareState], func()) {
		return Machine[*rareState]{
			MaxOps: 24,
			Init:   func(*T) *rareState { return new(rareState) },
			Ops: []Op[*rareState]{
				NewOp("limit", IntRange(0, 100_000), func(_ *T, s *rareState, v int) { s.a = v }),
				NewOp("deposit", IntRange(1, 5000), func(_ *T, s *rareState, v int) { s.b += v }),
				NewOp("withdraw", IntRange(1, 5000), func(_ *T, s *rareState, v int) { s.b = max(0, s.b-v) }),
				{Name: "audit", Apply: func(_ *T, s *rareState) { s.f1 = true }},
			},
			Check: func(ft *T, s *rareState) {
				ft.Target(-float64(max(s.a-wantLimit, wantLimit-s.a)), "limit")
				ft.Target(float64(min(s.b, 30_000)), "bal")
				if s.a == wantLimit && s.b >= 25_000 && s.f1 {
					ft.Fatalf("ledger bug")
				}
			},
		}, nil
	}
}

func TestSuffixBench(t *testing.T) {
	if !*suffixBench {
		t.Skip("run with -fuzztape.suffixbench")
	}
	const seeds, wall = 30, 120 * time.Millisecond
	benches := []timedBench{
		timedTarget("lock8/const", "smoke", lock8Target(false)),
		timedTarget("lock8/invlen", "smoke", lock8Target(true)),
		timedTarget("S1_tui/const", "stateful", tuiWorkflowTarget(false)),
		timedTarget("S1_tui/invlen", "stateful", tuiWorkflowTarget(true)),
		timedTarget("S2_proto/const", "stateful", protoSessionTarget(false)),
		timedTarget("S2_proto/invlen", "stateful", protoSessionTarget(true)),
		timedTarget("NM1_parser", "nonmono", parserNonMonoTarget()),
		timedTarget("NM2_ledger", "nonmono", ledgerNonMonoTarget()),
		timedTarget("NM3_secret", "nonmono", func() (Machine[*int], func()) { return secretValue(armOn), nil }),
	}
	arms := []bool{true, false}
	if *suffixArm == "off" {
		arms = []bool{true}
	} else if *suffixArm == "on" {
		arms = []bool{false}
	}
	t.Logf("| arm | group | target | found | geomean_ms | median_ms | median_cases |")
	t.Logf("|---|---|---|---|---|---|---|")
	for _, noExt := range arms {
		armName := map[bool]string{true: "off", false: "on"}[noExt]
		for _, tb := range benches {
			found, logSum := 0, 0.0
			times, foundCases := make([]float64, 0, seeds), []int{}
			for seed := int64(1); seed <= seeds; seed++ {
				ok, dur, cases := tb.run(seed, wall, noExt)
				ms := max(float64(dur.Microseconds())/1000.0, 0.001)
				logSum += math.Log(ms)
				times = append(times, ms)
				if ok {
					found++
					foundCases = append(foundCases, cases)
				}
			}
			slices.Sort(times)
			medCases := "-"
			if len(foundCases) > 0 {
				slices.Sort(foundCases)
				medCases = fmt.Sprint(foundCases[len(foundCases)/2])
			}
			t.Logf("| %s | %s | %s | %d/%d | %.3f | %.3f | %s |",
				armName, tb.group, tb.name, found, seeds, math.Exp(logSum/float64(seeds)), times[len(times)/2], medCases)
		}
	}
}
