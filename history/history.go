// Package history writes the history [fuzztape.Machine.Exec] returns as
// newline-delimited JSON, and reads it back, for trace validation
// against a TLA+ specification.
//
// A history is one JSON object per line. Each record of the
// [fuzztape.Result] becomes an event, numbered from 1 in the order the
// ops were selected:
//
//	{"kind":"event","seq":1,"op":"push","args":"5","outcome":"applied"}
//	{"kind":"event","seq":2,"op":"pop","args":"","outcome":"rejected"}
//
// Args is the value [fuzztape.NewRecordedOp] rendered, or empty. Outcome
// is "applied", "rejected" or "failed"; a rejected op did not change the
// system and a trace spec should treat it as a stutter step. The last
// line is an end marker declaring how many events precede it and how
// many there were of each op:
//
//	{"kind":"end","count":2,"ops":{"pop":1,"push":1}}
//
// The end marker is what makes a missing tail detectable. A trace spec
// that only requires the file it was given to be consumed accepts any
// prefix of a run, including the empty one, so a writer that stopped
// early — a crash, a full disk, a MAX_TRACE cut — validates as if
// nothing happened. [Read] rejects a history without its end marker,
// one whose sequence numbers skip or repeat, and one whose counts
// disagree with the events before it.
//
// A TLA+ TraceSpec that reads the file itself (with ndJsonDeserialize
// from the CommunityModules Json module) should do the same checks
// rather than trust the Go side: ASSUME that the last line has kind
// "end", define the trace as every line before it, ASSUME that the
// trace's length equals the end marker's count and that line i has seq
// i, and require in the property that ends the check (TraceMatched or a
// POSTCONDITION) that the cursor has passed the end of the trace, that
// is, that every declared event was matched. Without the length check a
// truncated file still passes.
//
// [Check] does the same validation in Go, against the subset of TLA+
// that package [tlaplus] evaluates, without running TLC.
package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/tlaplus"
)

// An Event is one selected op in a history.
type Event struct {
	Seq     int    `json:"seq"`
	Op      string `json:"op"`
	Args    string `json:"args"`
	Outcome string `json:"outcome"`
}

// eventLine and endLine are the two line shapes Write emits. Kind comes
// first so a reader scanning the file by eye sees it first.
type eventLine struct {
	Kind string `json:"kind"`
	Event
}

type endLine struct {
	Kind  string         `json:"kind"`
	Count int            `json:"count"`
	Ops   map[string]int `json:"ops"`
}

// strict decodes raw into v, refusing fields v does not have.
func strict(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

var outcomes = map[fuzztape.Outcome]string{
	fuzztape.Applied:  "applied",
	fuzztape.Rejected: "rejected",
	fuzztape.Failed:   "failed",
}

// Write writes the records of r to w as a history, ending with the end
// marker.
func Write(w io.Writer, r fuzztape.Result) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	ops := make(map[string]int)
	for i, rec := range r.Records {
		outcome, ok := outcomes[rec.Outcome]
		if !ok {
			return fmt.Errorf("history: event %d: unknown outcome %d", i+1, rec.Outcome)
		}
		ev := Event{Seq: i + 1, Op: rec.Name, Args: rec.Args, Outcome: outcome}
		if err := enc.Encode(eventLine{"event", ev}); err != nil {
			return fmt.Errorf("history: write event %d: %w", i+1, err)
		}
		ops[rec.Name]++
	}
	if err := enc.Encode(endLine{"end", len(r.Records), ops}); err != nil {
		return fmt.Errorf("history: write end marker: %w", err)
	}
	return nil
}

// Read reads a history written by [Write] and returns its events. It
// returns an error unless the history is complete: sequence numbers
// run 1, 2, 3 without a gap, the end marker is present and last, and
// its count and per-op counts match the events before it.
func Read(r io.Reader) ([]Event, error) {
	dec := json.NewDecoder(r)
	var events []Event
	ops := make(map[string]int)
	for n := 1; ; n++ {
		// Each kind is decoded into its own shape, so a field of the
		// other kind, an event's "count" say, is refused as unknown.
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("history: missing end marker after %d events", len(events))
			}
			return nil, fmt.Errorf("history: line %d: %w", n, err)
		}
		var l struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(raw, &l); err != nil {
			return nil, fmt.Errorf("history: line %d: %w", n, err)
		}
		switch l.Kind {
		case "event":
			var e eventLine
			if err := strict(raw, &e); err != nil {
				return nil, fmt.Errorf("history: line %d: %w", n, err)
			}
			if want := len(events) + 1; e.Seq != want {
				return nil, fmt.Errorf("history: line %d: seq %d, want %d", n, e.Seq, want)
			}
			switch e.Outcome {
			case "applied", "rejected", "failed":
			default:
				return nil, fmt.Errorf("history: line %d: unknown outcome %q", n, e.Outcome)
			}
			events = append(events, e.Event)
			ops[e.Op]++
		case "end":
			var e endLine
			if err := strict(raw, &e); err != nil {
				return nil, fmt.Errorf("history: line %d: %w", n, err)
			}
			if e.Count != len(events) {
				return nil, fmt.Errorf("history: line %d: end marker declares %d events, read %d", n, e.Count, len(events))
			}
			if !maps.Equal(e.Ops, ops) {
				return nil, fmt.Errorf("history: line %d: end marker declares op counts %v, read %v", n, e.Ops, ops)
			}
			// Anything decodable, or anything that fails to decode, is
			// data after the marker; any other error is the reader's.
			var syntax *json.SyntaxError
			switch _, err := dec.Token(); {
			case err == nil, errors.As(err, &syntax):
				return nil, fmt.Errorf("history: line %d: data after end marker", n)
			case !errors.Is(err, io.EOF):
				return nil, fmt.Errorf("history: after end marker: %w", err)
			}
			return events, nil
		default:
			return nil, fmt.Errorf("history: line %d: unknown kind %q", n, l.Kind)
		}
	}
}

// Check reports whether events are a behavior of spec. The behavior
// starts in a state satisfying the predicate init, and each event must
// be a step of the action that action maps it to, called with the
// returned arguments. An error from action, such as Args that do not
// parse, ends the check and is returned wrapped.
//
// No variable is observed: spec computes every one of them from its
// own actions, so Check verifies the order and arguments of the ops,
// not the state the system reported. A machine that can observe its
// state should check it online with [tlaplus.Trace.Step] instead.
//
// A rejected event did not change the system and is skipped as a
// stutter, as is an event that action maps to the empty name. A failed
// event still ran, so it is checked like an applied one. The error for
// a step spec does not allow wraps the [*tlaplus.StepError] and names
// the event's sequence number.
func Check(spec *tlaplus.Spec, init string, events []Event, action func(Event) (name string, args []any, err error)) error {
	tr, err := spec.Start(init, tlaplus.State{})
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	for _, e := range events {
		if e.Outcome == "rejected" {
			continue
		}
		name, args, err := action(e)
		if err != nil {
			return fmt.Errorf("history: event %d (%s): %w", e.Seq, e.Op, err)
		}
		if name == "" {
			continue
		}
		if err := tr.Step(tlaplus.State{}, name, args...); err != nil {
			return fmt.Errorf("history: event %d (%s): %w", e.Seq, e.Op, err)
		}
	}
	return nil
}
