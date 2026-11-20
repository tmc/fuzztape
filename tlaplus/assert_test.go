package tlaplus

import (
	"errors"
	"strings"
	"testing"
)

const counterSpec = `---- MODULE Counter ----
EXTENDS Naturals
VARIABLES x, hidden
Init == x = 0 /\ hidden \in {0, 1}
Inc == x' = x + 1 /\ UNCHANGED hidden
Small == x < 2
HiddenZero == hidden = 0
NotBool == x
====
`

func TestTraceAssert(t *testing.T) {
	spec, err := Parse("Counter.tla", []byte(counterSpec))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		incs  int
		inv   string
		want  string // substring of the error; "" for none
		state string // substring of InvariantError.State
	}{
		{"holds", 1, "Small", "", ""},
		{"violated", 2, "Small", "step 2: invariant Small is false", "x = 2"},
		{"unobservedVariable", 0, "HiddenZero", "invariant HiddenZero is false", "hidden = 1"},
		{"notBool", 0, "NotBool", "not a boolean", ""},
		{"unknown", 0, "Missing", "no operator Missing", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tr, err := spec.Start("Init", State{"x": 0})
			if err != nil {
				t.Fatal(err)
			}
			for i := range tt.incs {
				if err := tr.Step(State{"x": i + 1}, "Inc"); err != nil {
					t.Fatal(err)
				}
			}
			err = tr.Assert(tt.inv)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Assert = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Assert = %v, want error containing %q", err, tt.want)
			}
			var ie *InvariantError
			if tt.state != "" && (!errors.As(err, &ie) || !strings.Contains(ie.State, tt.state)) {
				t.Errorf("Assert = %#v, want an InvariantError with %q in its state", err, tt.state)
			}
		})
	}
}
