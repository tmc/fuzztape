package racesched_test

import (
	"fmt"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/racesched"
)

// A Mutex may be held across a Yield; its waiters park in the
// scheduler. The machine runs through racesched.Wrap; under -race,
// the test binary's TestMain calls racesched.Main, and a race between
// scheduled goroutines fails the case.
func Example() {
	type counter struct {
		s  *racesched.Scheduler
		mu *racesched.Mutex
		n  int
	}
	var final int
	m := racesched.Wrap(fuzztape.Machine[*counter]{
		Init: func(t *fuzztape.T) *counter {
			c := &counter{}
			// Registered before New, so it runs after the drain.
			t.Cleanup(func() { final = c.n })
			c.s = racesched.New(t)
			c.mu = racesched.NewMutex(c.s)
			return c
		},
		Ops: []fuzztape.Op[*counter]{
			{Name: "inc", Apply: func(_ *fuzztape.T, c *counter) {
				c.s.Go("inc", func() {
					c.mu.Lock()
					v := c.n
					c.s.Yield()
					c.n = v + 1
					c.mu.Unlock()
				})
			}},
			racesched.StepOp("step", func(c *counter) *racesched.Scheduler { return c.s }),
			racesched.SettleOp("settle", func(c *counter) *racesched.Scheduler { return c.s }),
		},
	})
	r := m.Exec([]byte{0, 0, 2})
	for _, op := range r.Records {
		fmt.Println(op.Name)
	}
	fmt.Println("failed:", r.Failure != nil, "n:", final)
	// Output:
	// inc
	// inc
	// settle
	// failed: false n: 2
}
