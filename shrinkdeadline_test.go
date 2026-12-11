package fuzztape

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestShrinkDeadline runs a machine whose every execution takes real
// time under a short -test.timeout. Shrinking it to the end would take
// far longer than the timeout; the shrink must stop at its deadline and
// still report and save the failing input, rather than be killed by the
// timeout with nothing reported.
func TestShrinkDeadline(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		if os.Getenv("FUZZTAPE_SLOW_SHRINK") != "1" {
			t.Skip("child only")
		}
		t.Chdir(t.TempDir())
		m := Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{{Name: "slow", Apply: func(t *T, n *int) {
				time.Sleep(50 * time.Millisecond)
				*n += 1 + t.IntN(4)
			}}},
			Check: func(t *T, n *int) {
				if *n >= 40 {
					t.Fatalf("n = %d", *n)
				}
			},
		}
		m.Run(t, 10)
		return
	}
	if testing.Short() {
		t.Skip("runs a child for several seconds")
	}
	start := time.Now()
	// Each failing execution applies about 16 ops of 50ms, so the
	// hundreds of attempts a full shrink makes take minutes, while the
	// deadline stops it about halfway to the 20s timeout. The other half
	// is headroom for -race on a loaded machine, where the replays that
	// confirm the failure can use up the shrink's share before it makes
	// a single edit; the input is then reported unshrunk, which is
	// still a report.
	cmd := exec.Command(os.Args[0], "-test.run", "^TestShrinkDeadline$", "-test.v", "-test.timeout", "20s", "-fuzztape.seed", "1")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_SLOW_SHRINK=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("child passed; want the planted failure. output:\n%s", out)
	}
	if strings.Contains(out, "test timed out") {
		t.Fatalf("child was killed by -test.timeout while shrinking. output:\n%s", out)
	}
	wantAll(t, out, "shrinking stopped at its deadline", "saved failing input to", "n = ")
	if !strings.Contains(out, "shrunk failing input to") && !strings.Contains(out, "failing input, not shrunk") {
		t.Errorf("child did not report the failing input; output:\n%s", out)
	}
	t.Logf("child ran %v", time.Since(start).Round(time.Millisecond))
}

// TestShrinkReplaysDeadline runs a machine whose every execution takes
// 800ms under a 3s -test.timeout. The case that finds the failure and one
// replay take half the time, and shrinking may not then start a replay or
// the draws report that cannot finish before the deadline: the failing
// input must be saved and the test must fail rather than time out.
func TestShrinkReplaysDeadline(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		if os.Getenv("FUZZTAPE_SLOW_REPLAY") != "1" {
			t.Skip("child only")
		}
		t.Chdir(t.TempDir())
		m := Machine[*int]{
			Name: "FuzzSlowReplay",
			Init: func(*T) *int { time.Sleep(800 * time.Millisecond); return new(int) },
			Ops: []Op[*int]{{Name: "fail", Apply: func(t *T, _ *int) {
				t.Fatalf("planted")
			}}},
		}
		m.Run(t, 1)
		return
	}
	if testing.Short() {
		t.Skip("runs a child for several seconds")
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestShrinkReplaysDeadline$", "-test.v", "-test.timeout", "3s")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_SLOW_REPLAY=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("child passed; want the planted failure. output:\n%s", out)
	}
	if strings.Contains(out, "test timed out") {
		t.Fatalf("child was killed by -test.timeout. output:\n%s", out)
	}
	wantAll(t, out, "planted", "saved failing input")
}

func TestShrinkDeadlineHalf(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		td   time.Duration // from now; 0 means no deadline
		want time.Duration // from now
	}{
		{"no deadline", 0, shrinkFor},
		{"far deadline", time.Hour, shrinkFor},
		{"half way", 4 * time.Second, 2 * time.Second},
		{"past", -4 * time.Second, -2 * time.Second},
	}
	for _, tt := range tests {
		got := shrinkDeadline(now, now.Add(tt.td), tt.td != 0)
		if want := now.Add(tt.want); !got.Equal(want) {
			t.Errorf("%s: shrinkDeadline = now%+v, want now%+v", tt.name, got.Sub(now), tt.want)
		}
	}
}

func TestShrinkLate(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		deadline time.Duration // from now
		want     time.Duration // from now
	}{
		{"shrinkFor", shrinkFor, 200 * time.Second},
		{"short", 3 * time.Second, 2 * time.Second},
		{"now", 0, 0},
		{"past", -3 * time.Second, -2 * time.Second},
	}
	for _, tt := range tests {
		got := shrinkLate(now, now.Add(tt.deadline))
		if want := now.Add(tt.want); !got.Equal(want) {
			t.Errorf("%s: shrinkLate = now%+v, want now%+v", tt.name, got.Sub(now), tt.want)
		}
	}
}

func TestFits(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		deadline time.Duration
		has      bool
		need     time.Duration
		want     bool
	}{
		{0, false, time.Hour, true},
		{2 * time.Second, true, time.Second, true},
		{2 * time.Second, true, 2 * time.Second, false},
		{-time.Second, true, 0, false},
	}
	for _, tt := range tests {
		if got := fits(now, now.Add(tt.deadline), tt.has, tt.need); got != tt.want {
			t.Errorf("fits(deadline now%+v, %v, need %v) = %v, want %v", tt.deadline, tt.has, tt.need, got, tt.want)
		}
	}
}
