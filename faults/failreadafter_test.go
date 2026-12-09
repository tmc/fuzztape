package faults_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/faults"
)

func TestFailReadAfter(t *testing.T) {
	const data = "HTTP/1.1 101\r\n\r\nWELCOME"
	tests := []struct {
		name string
		n    int
		buf  int    // size of each Read's buffer
		want string // delivered before the error
	}{
		{"zero is FailRead", 0, 64, ""},
		{"within one read", 5, 64, "HTTP/"},
		{"cut at the preamble", 16, 64, "HTTP/1.1 101\r\n\r\n"},
		{"across reads", 16, 3, "HTTP/1.1 101\r\n\r\n"},
		{"last byte", len(data) - 1, 64, data[:len(data)-1]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &faults.ReadWriter{RW: bytes.NewBufferString(data)}
			f.FailReadAfter(tt.n, errInjected)
			var got []byte
			p := make([]byte, tt.buf)
			var err error
			for range 100 {
				var n int
				n, err = f.Read(p)
				got = append(got, p[:n]...)
				if err != nil {
					break
				}
			}
			if string(got) != tt.want || !errors.Is(err, errInjected) {
				t.Fatalf("delivered %q, then %v; want %q, then injected", got, err, tt.want)
			}
			// The fault is sticky, as a reset is, until Reset; then the
			// rest of the stream follows.
			if n, err := f.Read(p); n != 0 || !errors.Is(err, errInjected) {
				t.Fatalf("Read after the fault = %d, %v; want 0, injected", n, err)
			}
			f.Reset()
			rest, err := io.ReadAll(f)
			if err != nil || string(rest) != data[len(tt.want):] {
				t.Fatalf("after Reset, read %q, %v; want %q", rest, err, data[len(tt.want):])
			}
		})
	}
}

// TestFailReadAfterArmed checks how FailReadAfter interacts with the
// other read controls: it stays armed across an underlying EOF, FailRead
// fires first, and nil and Reset disarm it; firing does not.
func TestFailReadAfterArmed(t *testing.T) {
	var buf bytes.Buffer
	f := &faults.ReadWriter{RW: &buf}
	buf.WriteString("ab")
	f.FailReadAfter(3, errInjected)
	if got, err := io.ReadAll(f); string(got) != "ab" || err != nil {
		t.Fatalf("ReadAll short of n = %q, %v; want %q, nil", got, err, "ab")
	}
	buf.WriteString("cd")
	p := make([]byte, 4)
	if n, err := f.Read(p); n != 1 || err != nil {
		t.Fatalf("Read reaching n = %d, %v; want 1, nil", n, err)
	}
	if _, err := f.Read(p); !errors.Is(err, errInjected) {
		t.Fatalf("Read at n = %v, want injected", err)
	}

	other := errors.New("other")
	buf.Reset()
	buf.WriteString("xyz")
	f.FailReadAfter(0, errInjected)
	f.FailRead(other)
	if _, err := f.Read(p); !errors.Is(err, other) {
		t.Fatalf("first Read = %v, want FailRead's error first", err)
	}
	if _, err := f.Read(p); !errors.Is(err, errInjected) {
		t.Fatalf("second Read = %v, want FailReadAfter's error", err)
	}

	for _, disarm := range []func(){
		func() { f.FailReadAfter(0, nil) },
		f.Reset,
	} {
		buf.Reset()
		buf.WriteString("xyz")
		f.FailReadAfter(0, errInjected)
		disarm()
		if n, err := f.Read(p); n != 3 || err != nil {
			t.Fatalf("Read after disarming = %d, %v; want 3, nil", n, err)
		}
	}
}

func TestFailReadAfterOp(t *testing.T) {
	s := &sut{rw: newRW()}
	get := func(s *sut) *faults.ReadWriter { return s.rw }
	op := faults.FailReadAfterOp("after", get, 8, errInjected)
	if op.Name != "after" {
		t.Errorf("Name = %q", op.Name)
	}
	// Selector 2 forces IntN's n-1 boundary: all 8 bytes.
	op.Apply(fuzztape.NewT(t, []byte{2}), s)
	s.rw.RW.(*buffer).WriteString("0123456789")
	got, err := io.ReadAll(s.rw)
	if string(got) != "01234567" || !errors.Is(err, errInjected) {
		t.Fatalf("ReadAll = %q, %v; want %q, injected", got, err, "01234567")
	}

	for _, max := range []int{-1, math.MinInt, math.MaxInt} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("FailReadAfterOp with max=%d did not panic", max)
				}
			}()
			faults.FailReadAfterOp("after", get, max, errInjected)
		}()
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("FailReadAfterOp with no errors did not panic")
			}
		}()
		faults.FailReadAfterOp("after", get, 8)
	}()
}

// TestFailReadAfterFindsLostReply drives a client whose server commits
// a request before replying: it rotates the client's token, and a client
// that misses the reply retries with a token that no longer works. The
// client reads a preamble before it sends the request, as a websocket
// client reads the upgrade response, so FailRead only ever fails the
// preamble. FailReadAfter can fail the reply.
func TestFailReadAfterFindsLostReply(t *testing.T) {
	const preamble = "UPGRADED"
	type state struct {
		wire        bytes.Buffer
		f           *faults.ReadWriter
		client, srv byte // tokens
	}
	get := func(s *state) *faults.ReadWriter { return s.f }
	request := fuzztape.Op[*state]{Name: "request", Apply: func(ft *fuzztape.T, s *state) {
		s.wire.Reset() // a new connection
		s.wire.WriteString(preamble)
		if _, err := io.ReadFull(s.f, make([]byte, len(preamble))); err != nil {
			return // the request was never sent
		}
		if s.client != s.srv {
			ft.Fatalf("token %d rejected; the server rotated to %d", s.client, s.srv)
		}
		s.srv++
		s.wire.WriteByte(s.srv)
		var reply [1]byte
		if _, err := io.ReadFull(s.f, reply[:]); err != nil {
			return // the client keeps its old token and retries later
		}
		s.client = reply[0]
	}}
	machine := func(fault fuzztape.Op[*state]) fuzztape.Machine[*state] {
		return fuzztape.Machine[*state]{
			MaxOps: 6,
			Init: func(*fuzztape.T) *state {
				s := &state{}
				s.f = &faults.ReadWriter{RW: &s.wire}
				return s
			},
			Ops: []fuzztape.Op[*state]{request, fault},
		}
	}
	// found reports whether m fails on any of a fixed sweep of tapes,
	// so the test cannot flake in either direction.
	found := func(m fuzztape.Machine[*state]) bool {
		rng := rand.New(rand.NewPCG(1, 2))
		tape := make([]byte, 64)
		for range 2000 {
			for i := range tape {
				tape[i] = byte(rng.UintN(256))
			}
			if m.Exec(tape).Failure != nil {
				return true
			}
		}
		return false
	}
	// A max of len(preamble) puts the cut that loses the reply on IntN's
	// n-1 boundary, which random tapes reach often.
	if !found(machine(faults.FailReadAfterOp("after", get, len(preamble), errInjected))) {
		t.Error("FailReadAfterOp did not lose a reply")
	}
	if found(machine(faults.FailReadOp("fail", get, errInjected))) {
		t.Error("FailReadOp lost a reply; the control is no longer a control")
	}
}

// gatedReader delivers its bytes one Read at a time, telling entered
// when a Read has started and waiting on release before returning.
type gatedReader struct {
	entered, release chan struct{}
	n                int // the count each Read reports
}

func (g *gatedReader) Read(p []byte) (int, error) {
	g.entered <- struct{}{}
	<-g.release
	n := min(g.n, len(p))
	for i := range max(n, 0) {
		p[i] = 'x'
	}
	return n, nil
}

func (g *gatedReader) Write(p []byte) (int, error) { return len(p), nil }

// TestFailReadAfterRearm checks that a Read in flight when the fault is
// reset and re-armed does not count its bytes against the new arming,
// which must still deliver all n of its bytes before its error.
func TestFailReadAfterRearm(t *testing.T) {
	g := &gatedReader{entered: make(chan struct{}), release: make(chan struct{}), n: 3}
	f := &faults.ReadWriter{RW: g}
	f.FailReadAfter(10, errors.New("old"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Read(make([]byte, 8))
	}()
	<-g.entered
	f.Reset()
	f.FailReadAfter(5, errInjected)
	close(g.release)
	<-done

	g.entered = make(chan struct{}, 100)
	got := 0
	for range 10 {
		n, err := f.Read(make([]byte, 8))
		got += n
		if err != nil {
			if !errors.Is(err, errInjected) {
				t.Fatalf("Read error = %v, want the new arming's", err)
			}
			break
		}
	}
	if got != 5 {
		t.Errorf("re-armed FailReadAfter(5) delivered %d bytes before its error, want 5", got)
	}
}

// TestFailReadAfterNegativeCount checks that an RW reporting a negative
// count, which breaks the io.Reader contract, does not extend the bytes
// an armed FailReadAfter lets through.
func TestFailReadAfterNegativeCount(t *testing.T) {
	g := &gatedReader{entered: make(chan struct{}, 100), release: make(chan struct{}), n: -4}
	close(g.release)
	f := &faults.ReadWriter{RW: g}
	f.FailReadAfter(2, errInjected)
	f.Read(make([]byte, 8))
	g.n = 1
	got := 0
	for range 10 {
		n, err := f.Read(make([]byte, 8))
		got += n
		if err != nil {
			break
		}
	}
	if got != 2 {
		t.Errorf("FailReadAfter(2) delivered %d bytes after a negative count, want 2", got)
	}
}

// TestFailReadAfterSticky checks that a fired FailReadAfter keeps failing.
// A one-shot error hung bufio.Reader.ReadLine, which drops an error that
// comes with part of a line and then reads the still-open stream again,
// as net/http's response parser does.
func TestFailReadAfterSticky(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte("HTTP/1.1 200")) // the peer stays connected
	f := &faults.ReadWriter{RW: struct {
		io.Reader
		io.Writer
	}{pr, io.Discard}}
	f.FailReadAfter(12, errInjected)
	br := bufio.NewReader(f)
	done := make(chan error, 1)
	go func() {
		line, _, err := br.ReadLine()
		if string(line) != "HTTP/1.1 200" || err != nil {
			done <- fmt.Errorf("first ReadLine = %q, %v; want the partial line, nil", line, err)
			return
		}
		_, _, err = br.ReadLine()
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errInjected) {
			t.Fatalf("second ReadLine error = %v, want %v", err, errInjected)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second ReadLine hung: the fault fired once and the reader went back to the open stream")
	}
	if _, err := f.Read(make([]byte, 1)); !errors.Is(err, errInjected) {
		t.Errorf("Read after the fault = %v, want %v", err, errInjected)
	}
	f.Reset()
	go pw.Write([]byte("!"))
	if n, err := f.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Errorf("Read after Reset = %d, %v; want 1, nil", n, err)
	}
}
