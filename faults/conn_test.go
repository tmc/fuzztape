package faults_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/faults"
)

func newPipePair(t *testing.T) (*faults.Conn, *faults.Conn) {
	t.Helper()
	c1, c2 := net.Pipe()
	fc1, fc2 := faults.NewConn(c1), faults.NewConn(c2)
	t.Cleanup(func() {
		fc1.Close()
		fc2.Close()
	})
	return fc1, fc2
}

// TestConnConformance verifies basic net.Conn semantics on an unfaulted Conn
// without relying on external packages.
func TestConnConformance(t *testing.T) {
	c1, c2 := newPipePair(t)

	// Addresses are forwarded.
	if c1.LocalAddr() == nil || c1.RemoteAddr() == nil {
		t.Fatal("expected non-nil LocalAddr and RemoteAddr")
	}

	// Bidirectional full-duplex I/O.
	msg1 := []byte("ping-from-c1")
	msg2 := []byte("pong-from-c2")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := c1.Write(msg1); err != nil {
			t.Errorf("c1.Write: %v", err)
		}
		buf := make([]byte, len(msg2))
		if _, err := io.ReadFull(c1, buf); err != nil {
			t.Errorf("c1.ReadFull: %v", err)
		} else if !bytes.Equal(buf, msg2) {
			t.Errorf("c1 read %q, want %q", buf, msg2)
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, len(msg1))
		if _, err := io.ReadFull(c2, buf); err != nil {
			t.Errorf("c2.ReadFull: %v", err)
		} else if !bytes.Equal(buf, msg1) {
			t.Errorf("c2 read %q, want %q", buf, msg1)
		}
		if _, err := c2.Write(msg2); err != nil {
			t.Errorf("c2.Write: %v", err)
		}
	}()
	wg.Wait()

	// Deadlines are forwarded.
	if err := c1.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	var ne net.Error
	if _, err := c1.Read(make([]byte, 1)); !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("expired ReadDeadline err = %v, want timeout net.Error", err)
	}
	if err := c1.SetDeadline(time.Time{}); err != nil {
		t.Fatalf("SetDeadline clear: %v", err)
	}

	// Close unblocks peer with EOF.
	if err := c1.Close(); err != nil {
		t.Fatalf("c1.Close: %v", err)
	}
	if _, err := c2.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("c2.Read after c1.Close = %v, want io.EOF", err)
	}
}

func TestConnTimeoutFaults(t *testing.T) {
	c1, _ := newPipePair(t)

	// Code that handles a real deadline checks one of these two ways.
	isTimeout := func(err error) bool {
		var ne net.Error
		return errors.As(err, &ne) && ne.Timeout() && errors.Is(err, os.ErrDeadlineExceeded)
	}
	c1.TimeoutRead()
	if _, err := c1.Read(make([]byte, 4)); !isTimeout(err) {
		t.Fatalf("TimeoutRead err = %v, want a timeout net.Error matching os.ErrDeadlineExceeded", err)
	}
	c1.TimeoutWrite()
	if _, err := c1.Write([]byte("hi")); !isTimeout(err) {
		t.Fatalf("TimeoutWrite err = %v, want a timeout net.Error matching os.ErrDeadlineExceeded", err)
	}
}

func TestConnHalfCloseAndReset(t *testing.T) {
	c1, c2 := newPipePair(t)

	c1.HalfCloseRead()
	if _, err := c1.Read(make([]byte, 4)); !errors.Is(err, io.EOF) {
		t.Fatalf("HalfCloseRead err = %v, want io.EOF", err)
	}

	// Write still works while read is half-closed.
	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 2)
		n, _ := io.ReadFull(c2, buf)
		done <- string(buf[:n])
	}()
	if _, err := c1.Write([]byte("ok")); err != nil {
		t.Fatalf("Write during HalfCloseRead: %v", err)
	}
	if got := <-done; got != "ok" {
		t.Fatalf("peer read %q, want %q", got, "ok")
	}

	c1.HalfCloseWrite()
	if _, err := c1.Write([]byte("no")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("HalfCloseWrite err = %v, want net.ErrClosed", err)
	}

	// Reset clears half-close and armed faults.
	c1.TimeoutRead()
	c1.Reset()
	go func() {
		c2.Write([]byte("hi"))
	}()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c1, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("after Reset, ReadFull = (%q, %v), want (%q, nil)", buf, err, "hi")
	}
}

func TestConnPartialWriteAndFailReadAfter(t *testing.T) {
	c1, c2 := newPipePair(t)

	c1.ShortWrite(3, errInjected)
	gotCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 3)
		n, _ := io.ReadFull(c2, buf)
		gotCh <- string(buf[:n])
	}()
	n, err := c1.Write([]byte("abcdef"))
	if n != 3 || !errors.Is(err, errInjected) {
		t.Fatalf("ShortWrite = (%d, %v), want (3, %v)", n, err, errInjected)
	}
	if got := <-gotCh; got != "abc" {
		t.Fatalf("peer got %q, want %q", got, "abc")
	}

	c2.FailReadAfter(2, errInjected)
	go func() {
		c1.Write([]byte("wxyz"))
	}()
	buf := make([]byte, 4)
	n, err = c2.Read(buf)
	if err != nil || n != 2 || string(buf[:n]) != "wx" {
		t.Fatalf("first Read = (%d, %q, %v), want (2, %q, nil)", n, buf[:n], err, "wx")
	}
	if _, err := c2.Read(buf); !errors.Is(err, errInjected) {
		t.Fatalf("second Read err = %v, want %v", err, errInjected)
	}
}

func TestConnBubbleWithPipe(t *testing.T) {
	type state struct {
		client *faults.Conn
		server net.Conn
		done   chan struct{}
	}

	var sawFault, sawEcho bool
	m := fuzztape.Machine[*state]{
		Bubble: true,
		Init: func(ft *fuzztape.T) *state {
			c1, c2 := net.Pipe()
			s := &state{
				client: faults.NewConn(c1),
				server: c2,
				done:   make(chan struct{}),
			}
			go func() {
				defer close(s.done)
				buf := make([]byte, 64)
				for {
					n, err := s.server.Read(buf)
					if err != nil {
						return
					}
					if _, err := s.server.Write(buf[:n]); err != nil {
						return
					}
				}
			}()
			ft.Cleanup(func() {
				s.client.Close()
				s.server.Close()
				<-s.done
			})
			return s
		},
		Ops: []fuzztape.Op[*state]{
			faults.ConnOp("conn-fault", func(s *state) *faults.Conn { return s.client }, errInjected),
			{Name: "roundtrip", Apply: func(ft *fuzztape.T, s *state) {
				s.client.SetDeadline(time.Now().Add(50 * time.Millisecond))
				if _, err := s.client.Write([]byte("hello")); err != nil {
					sawFault = true
					return
				}
				buf := make([]byte, 5)
				if _, err := io.ReadFull(s.client, buf); err != nil {
					sawFault = true
					return
				}
				if string(buf) != "hello" {
					ft.Errorf("echo = %q, want %q", buf, "hello")
				}
				sawEcho = true
			}},
			{Name: "reset", Apply: func(_ *fuzztape.T, s *state) {
				s.client.Reset()
			}},
		},
		MaxOps: 8,
	}

	m.Run(t, 40)
	if !sawFault || !sawEcho {
		t.Fatalf("expected both injected fault and clean echo under Bubble; sawFault=%v sawEcho=%v", sawFault, sawEcho)
	}
}

func TestNewNilPanics(t *testing.T) {
	for _, tt := range []struct {
		name string
		f    func()
	}{
		{"NewConn", func() { faults.NewConn(nil) }},
		{"NewFS", func() { faults.NewFS(nil) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("%s(nil) did not panic", tt.name)
				}
			}()
			tt.f()
		})
	}
}
