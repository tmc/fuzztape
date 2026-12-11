package fuzztape

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
)

// This file checks that Machine.Run reaches the true minimum on machines
// where it once stopped short. Each minimum was proven by exhaustive
// search over the machine's ops and arguments (the exhaustive spike), and
// each machine is run as a user runs it, through Run with fixed seeds.
//
//   - bank: the playground spike's account, whose minimum is 4 ops; Run
//     stopped at 9, 14, 7, 14 and 10 ops on seeds 1 to 5.
//   - ledger: fuzztape-examples' transferledger, whose minimum is 2 ops;
//     Run stopped at 3 on seed 3.
//   - notes: the statechart notes API with ids reused after a delete,
//     whose minimum is 3 requests; Run stopped at 4 on seed 1.

// A minTarget is a machine with a known minimal failing op sequence.
type minTarget struct {
	name string
	// want is the rendered minimum (see render), or "" if only its
	// length is pinned because several sequences of that length are
	// minimal.
	want string
	ops  int
	run  func(t *testing.T, onFailure func(*testing.T, []byte, Result))
}

func minTargets() []minTarget {
	return []minTarget{
		{"bank", "deposit(10) deposit(20) deposit(20) withdraw(50)", 4, func(t *testing.T, f func(*testing.T, []byte, Result)) {
			m := bankMachine()
			m.OnFailure = f
			m.Run(t, 5000)
		}},
		// transfer(0, 1, 1) is first in shortlex order, but
		// transfer(0, -1, 1) is as short, and reaching the first from
		// the second means changing a sign and a value together.
		{"ledger", "", 2, func(t *testing.T, f func(*testing.T, []byte, Result)) {
			m := ledgerMachine()
			m.OnFailure = f
			m.Run(t, 5000)
		}},
		{"notes", "", 3, func(t *testing.T, f func(*testing.T, []byte, Result)) {
			m := notesMachine()
			m.OnFailure = f
			m.Run(t, 2000)
		}},
	}
}

// TestShrinkMinimumRun runs each minTarget under Run, in a child process,
// with seeds 1 to 5, and checks that every shrunk failure is the minimum.
func TestShrinkMinimumRun(t *testing.T) {
	useShrinker(t, true)
	if os.Getenv("FUZZTAPE_SHRINKMIN") == "1" {
		for _, tt := range minTargets() {
			for seed := int64(1); seed <= 5; seed++ {
				t.Run(fmt.Sprintf("%s/seed%d", tt.name, seed), func(t *testing.T) {
					t.Chdir(t.TempDir())
					old := *seedFlag
					defer func() { *seedFlag = old }()
					*seedFlag = seedValue{set: true, n: seed}
					tt.run(t, func(t *testing.T, _ []byte, r Result) {
						t.Logf("SHRUNK %s seed=%d ops=%d: %s", tt.name, seed, len(r.Records), render(r))
					})
				})
			}
		}
		return
	}
	if testing.Short() {
		t.Skip("runs Machine.Run 15 times")
	}
	out, _ := runChildEnv(t, "^TestShrinkMinimumRun$", "FUZZTAPE_SHRINKMIN=1")
	re := regexp.MustCompile(`SHRUNK (\w+) seed=(\d+) ops=(\d+): (.*)`)
	got := map[string]int{}
	for _, m := range re.FindAllStringSubmatch(out, -1) {
		tt := minTargets()[slices.IndexFunc(minTargets(), func(tt minTarget) bool { return tt.name == m[1] })]
		got[tt.name]++
		ops, _ := strconv.Atoi(m[3])
		if ops != tt.ops || tt.want != "" && m[4] != tt.want {
			t.Errorf("%s seed %s: shrunk to %d ops, %s; want %d ops, %s", tt.name, m[2], ops, m[4], tt.ops, tt.want)
		}
	}
	for _, tt := range minTargets() {
		if got[tt.name] != 5 {
			t.Errorf("%s: %d shrunk failures in the child's output; want 5", tt.name, got[tt.name])
		}
	}
	if t.Failed() {
		t.Logf("child output:\n%s", out)
	}
}

// bankMachine is the playground spike's account: a withdrawal of 50 or
// more is charged a fee after the balance check, so withdrawing a whole
// balance of at least 50 overdraws.
func bankMachine() Machine[*int] {
	return Machine[*int]{
		Name: "Bank",
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewRecordedOp("deposit", IntRange(1, 20), strconv.Itoa, func(_ *T, bal *int, amt int) { *bal += amt }),
			NewRecordedOp("withdraw", IntRange(1, 100), strconv.Itoa, func(t *T, bal *int, amt int) {
				if amt > *bal {
					t.Rejectf("insufficient funds")
				}
				*bal -= amt
				if amt >= 50 {
					*bal--
				}
			}),
		},
		Check: func(t *T, bal *int) {
			if *bal < 0 {
				t.Fatalf("overdraft: balance %d", *bal)
			}
		},
	}
}

// ledgerMachine is fuzztape-examples' transferledger: at most four
// accounts holding 0 to 9, and a transfer that debits its source before
// it checks its destination, so a transfer to a missing account loses
// money.
func ledgerMachine() Machine[*ledger] {
	const maxAccounts, maxBalance = 4, 9
	type transfer struct{ from, to, amount int }
	account, amount := IntRange(-1, maxAccounts), IntRange(-1, maxBalance+1)
	create := NewRecordedOp("create", amount, strconv.Itoa, func(t *T, l *ledger, bal int) {
		if bal < 0 || bal > maxBalance || len(l.accounts) == maxAccounts {
			return
		}
		l.accounts[len(l.accounts)] = bal
		l.total += bal
	})
	move := NewRecordedOp("transfer", func(t *Tape) transfer {
		return transfer{account(t), account(t), amount(t)}
	}, func(v transfer) string {
		return fmt.Sprintf("%d, %d, %d", v.from, v.to, v.amount)
	}, func(t *T, l *ledger, v transfer) {
		src, ok := l.accounts[v.from]
		if v.amount < 0 || !ok || src < v.amount || v.from == v.to {
			return
		}
		l.accounts[v.from] = src - v.amount // the bug: before the checks below
		dst, ok := l.accounts[v.to]
		if !ok || v.amount > maxBalance-dst {
			return
		}
		l.accounts[v.to] = dst + v.amount
	})
	create.Weight, move.Weight = 1, 4
	return Machine[*ledger]{
		Name:   "Ledger",
		MaxOps: 24,
		Init:   func(*T) *ledger { return &ledger{accounts: map[int]int{}} },
		Ops:    []Op[*ledger]{create, move},
		Check: func(t *T, l *ledger) {
			sum := 0
			for _, b := range l.accounts {
				sum += b
			}
			if sum != l.total {
				t.Fatalf("balance conservation violated: total=%d, want %d", sum, l.total)
			}
		},
	}
}

// A ledger maps account ids to balances, and holds the total of the
// balances accounts were created with.
type ledger struct {
	accounts map[int]int
	total    int
}

// notesMachine is the statechart notes API, as statechart.Machine runs it:
// one op that picks a request from every combination of its parameters,
// in the chart's order, and a check that the server's response and store
// match the chart's. The server numbers a note len(notes)+1, reusing a
// deleted note's id; the chart numbers notes in sequence.
func notesMachine() Machine[*notesPair] {
	var events []noteEvent
	for _, body := range []string{"0", "1", "2", "3", "4"} {
		for _, caller := range []string{"alice", "bob", "anonymous", "mallory"} {
			events = append(events, noteEvent{"create", caller, body, ""})
		}
	}
	for _, name := range []string{"get", "delete"} {
		for _, caller := range []string{"alice", "bob", "anonymous", "mallory"} {
			for _, id := range []string{"1", "2", "99"} {
				events = append(events, noteEvent{name, caller, "", id})
			}
		}
	}
	for _, caller := range []string{"alice", "bob", "anonymous", "mallory"} {
		events = append(events, noteEvent{"list", caller, "", ""})
	}
	return Machine[*notesPair]{
		Name:   "notes",
		MaxOps: 12,
		Init: func(*T) *notesPair {
			return &notesPair{chart: notesStore{notes: map[int]note{}}, sys: notesStore{reuse: true, notes: map[int]note{}}}
		},
		Ops: []Op[*notesPair]{OpOver("event", func(*notesPair) []noteEvent { return events }, func(t *T, p *notesPair, e noteEvent) {
			t.Target(1, "transition "+p.chart.do(e))
			p.sys.do(e)
		})},
		Check: func(t *T, p *notesPair) {
			if p.sys.resp != p.chart.resp {
				t.Fatalf("resp: system %q, chart %q", p.sys.resp, p.chart.resp)
			}
			if s, c := p.sys.store(), p.chart.store(); s != c {
				t.Fatalf("store: system %q, chart %q", s, c)
			}
		},
	}
}

type noteEvent struct{ name, caller, body, id string }

type note struct{ owner, body string }

// A notesPair is the chart's state and the server's.
type notesPair struct{ chart, sys notesStore }

// A notesStore is the notes API's state and its response to the last
// request. reuse numbers a new note len(notes)+1.
type notesStore struct {
	reuse bool
	next  int
	notes map[int]note
	resp  string
}

// do applies e and returns the label of the chart transition it takes.
func (s *notesStore) do(e noteEvent) string {
	if e.caller != "alice" && e.caller != "bob" {
		s.resp = "401:"
		return e.name + "-unauth"
	}
	id, _ := strconv.Atoi(e.id)
	n, owns := s.notes[id]
	owns = owns && n.owner == e.caller
	switch e.name {
	case "create":
		body := map[string]string{"0": "hi", "1": "multi\nline"}[e.body]
		if body == "" {
			s.resp = "400:"
			return "create-badreq"
		}
		s.next++
		id := s.next
		if s.reuse {
			id = len(s.notes) + 1
		}
		s.notes[id] = note{e.caller, body}
		s.resp = fmt.Sprintf("201:id=%d", id)
	case "get":
		if !owns {
			s.resp = "404:"
			return "get-notfound"
		}
		s.resp = "200:body=" + n.body
	case "delete":
		if !owns {
			s.resp = "404:"
			return "delete-notfound"
		}
		delete(s.notes, id)
		s.resp = "204:"
	case "list":
		var ids []string
		for _, id := range slices.Sorted(maps.Keys(s.notes)) {
			if s.notes[id].owner == e.caller {
				ids = append(ids, strconv.Itoa(id))
			}
		}
		s.resp = "200:ids=" + strings.Join(ids, ",")
	}
	return e.name + "-ok"
}

// store renders every note as "id=owner:body", by ascending id.
func (s *notesStore) store() string {
	var out []string
	for _, id := range slices.Sorted(maps.Keys(s.notes)) {
		out = append(out, fmt.Sprintf("%d=%s:%s", id, s.notes[id].owner, s.notes[id].body))
	}
	return strings.Join(out, ";")
}

// TestMachineShrink checks Machine.Shrink: with a nil predicate it
// returns what Run's shrinking does, and with a predicate it keeps
// inputs the predicate accepts whether or not they fail.
func TestMachineShrink(t *testing.T) {
	useShrinker(t, true)
	bank := bankMachine()
	rng := rand.New(rand.NewSource(1))
	for n := 0; n < 5; {
		in := make([]byte, 16+rng.Intn(496))
		rng.Read(in)
		if bank.exec1(in, nil, nil).Failure == nil {
			continue
		}
		n++
		got := bank.Shrink(in, nil)
		want, _ := bank.shrink(t, in, nil, nil)
		if !bytes.Equal(got, want) {
			t.Errorf("Shrink(%x, nil) = %x (%s); Run's shrink gives %x (%s)", in, got, render(bank.Exec(got)), want, render(bank.Exec(want)))
		}
	}

	threeOps := func(r Result) bool { return len(r.Records) >= 3 }
	for _, tt := range []struct {
		name  string
		in    []byte
		fails func(Result) bool
		want  string
	}{
		{"predicate", bytes.Repeat([]byte{0, 2}, 8), threeOps, "deposit(1) deposit(1) deposit(1)"},
		{"predicate rejects input", []byte{0, 2}, threeOps, "deposit(20)"},
		{"input passes", []byte{0, 2}, nil, "deposit(20)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := render(bank.Exec(bank.Shrink(tt.in, tt.fails))); got != tt.want {
				t.Errorf("Shrink(%x) decodes to %q; want %q", tt.in, got, tt.want)
			}
		})
	}

	// A Bubble machine shrinks inside a bubble, and outside one is
	// returned unshrunk, as Exec refuses to run it.
	bubbled := bankMachine()
	bubbled.Bubble = true
	in := bytes.Repeat([]byte{0, 2}, 8)
	if got := bubbled.Shrink(in, threeOps); !bytes.Equal(got, in) {
		t.Errorf("Shrink outside a bubble returned %x; want the input %x", got, in)
	}
	synctest.Test(t, func(t *testing.T) {
		if got := render(bubbled.Exec(bubbled.Shrink(in, threeOps))); got != "deposit(1) deposit(1) deposit(1)" {
			t.Errorf("Shrink inside a bubble decodes to %q; want deposit(1) deposit(1) deposit(1)", got)
		}
	})
}
