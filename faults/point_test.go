package faults_test

import (
	"errors"
	"math"
	"sync"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/faults"
)

func TestPoint(t *testing.T) {
	for _, tt := range []struct {
		name   string
		wait   int
		sticky bool
		calls  int
		want   string // per call: . passes, x fails
	}{
		{"next", 0, false, 4, "x..."},
		{"third", 2, false, 5, "..x.."},
		{"stickyNext", 0, true, 4, "xxxx"},
		{"stickyLater", 1, true, 4, ".xxx"},
		{"negativeWait", -3, false, 2, "x."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var p faults.Point
			p.Fail(tt.wait, errInjected, tt.sticky)
			got := ""
			for range tt.calls {
				if err := p.Check(); err == nil {
					got += "."
				} else if errors.Is(err, errInjected) {
					got += "x"
				} else {
					t.Fatalf("Check = %v", err)
				}
			}
			if got != tt.want {
				t.Errorf("calls = %s, want %s", got, tt.want)
			}
			if p.Calls() != tt.calls {
				t.Errorf("Calls = %d, want %d", p.Calls(), tt.calls)
			}
		})
	}
}

func TestPointDisarmed(t *testing.T) {
	var p faults.Point
	if p.Check() != nil || p.Calls() != 1 {
		t.Fatal("zero Point did not let the first call pass")
	}
	p.Fail(0, errInjected, true)
	if p.Check() != errInjected {
		t.Fatal("sticky fault did not fire")
	}
	p.Fail(1, nil, true)
	if p.Check() != nil || p.Check() != nil || p.Calls() != 4 {
		t.Fatal("Fail with nil error did not disarm and preserve the call count")
	}
}

func TestPointConcurrentUpdates(t *testing.T) {
	var p faults.Point
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { p.Fail(0, errInjected, true) })
		wg.Go(p.Disarm)
		wg.Go(func() { p.Check() })
	}
	wg.Wait()
	if got := p.Calls(); got != 16 {
		t.Fatalf("Calls = %d, want 16", got)
	}
}

func TestPointConcurrent(t *testing.T) {
	var p faults.Point
	p.Fail(2, errInjected, false)
	results := make(chan error)
	for range 8 {
		go func() { results <- p.Check() }()
	}
	failed := 0
	for range 8 {
		if <-results != nil {
			failed++
		}
	}
	if failed != 1 || p.Calls() != 8 {
		t.Errorf("got %d failures in %d calls, want 1 in 8", failed, p.Calls())
	}
}

func TestPointDisarm(t *testing.T) {
	var p faults.Point
	p.Fail(0, errInjected, true)
	p.Check()
	p.Disarm()
	if err := p.Check(); err != nil {
		t.Fatalf("Check after Disarm = %v", err)
	}
	// Rearming replaces a fired sticky fault.
	p.Fail(0, errInjected, true)
	p.Check()
	p.Fail(1, errInjected, false)
	if err := p.Check(); err != nil {
		t.Fatalf("Check after rearming with wait 1 = %v, want nil", err)
	}
}

func TestFailOp(t *testing.T) {
	errOther := errors.New("other")
	for _, tt := range []struct {
		name string
		tape []byte
		want string
	}{
		// Pick selector, wait selector, sticky byte.
		{"zero", nil, "x...."},
		{"secondErrSticky", []byte{1, 0, 1}, "yyyyy"},
		{"waitMaxSticky", []byte{0, 2, 1}, "...xx"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := new(faults.Point)
			op := faults.FailOp("fail", func(s *faults.Point) *faults.Point { return s }, 3, errInjected, errOther)
			op.Apply(fuzztape.NewT(t, tt.tape), p)
			got := ""
			for range 5 {
				switch err := p.Check(); {
				case err == nil:
					got += "."
				case errors.Is(err, errInjected):
					got += "x"
				case errors.Is(err, errOther):
					got += "y"
				}
			}
			if got != tt.want {
				t.Errorf("calls = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestFailOpNoWait(t *testing.T) {
	var p faults.Point
	op := faults.FailOp("fail", func(p *faults.Point) *faults.Point { return p }, 0, errInjected)
	op.Apply(fuzztape.NewT(t, []byte{255, 255, 255}), &p)
	if got := p.Check(); got != errInjected {
		t.Fatalf("first Check = %v, want %v", got, errInjected)
	}
}

func TestFailOpPanics(t *testing.T) {
	for name, f := range map[string]func(){
		"noErrs":       func() { faults.FailOp[int]("x", nil, 1) },
		"negativeWait": func() { faults.FailOp[int]("x", nil, -1, errInjected) },
		"maxIntWait":   func() { faults.FailOp[int]("x", nil, math.MaxInt, errInjected) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()
			f()
		})
	}
}
