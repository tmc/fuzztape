package fuzztape

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestDeleteAndAdjustShrink checks that deleteAndAdjust escapes local minima
// where deleting an op alone breaks a threshold that raising a remaining
// op's selector or argument restores: Add(1)×3 must shrink to 2 ops.
func TestDeleteAndAdjustShrink(t *testing.T) {
	t.Run("weighted-selector", func(t *testing.T) {
		type shop struct {
			total, promised int
		}
		m := Machine[*shop]{
			MaxOps: 12,
			Init:   func(*T) *shop { return new(shop) },
			Ops: []Op[*shop]{
				{Name: "Add(1)", Weight: 3, Apply: func(_ *T, s *shop) {
					s.total++
					if s.total >= 3 {
						s.total++
					}
					s.promised++
				}},
				{Name: "Add(2)", Weight: 1, Apply: func(_ *T, s *shop) {
					s.total += 2
					if s.total >= 3 {
						s.total++
					}
					s.promised += 2
				}},
			},
			Check: func(t *T, s *shop) {
				if s.total != s.promised {
					t.Fatalf("total=%d != promised=%d", s.total, s.promised)
				}
			},
		}
		// Three Add(1) ops: [0, 0, 0]. Deleting any one op leaves total=2 (passes);
		// only deleting one op and raising another's selector to 3 reaches 2 ops.
		in := []byte{0, 0, 0}
		if res := m.exec1(in, nil, nil); res.Failure == nil || len(res.Records) != 3 {
			t.Fatalf("input %x: failure=%v ops=%d; want 3-op failure", in, res.Failure, len(res.Records))
		}
		out, _ := m.shrink(t, in, nil, nil)
		res := m.exec1(out, nil, nil)
		if res.Failure == nil {
			t.Fatalf("shrunk input %x passed; want failure", out)
		}
		if len(res.Records) != 2 {
			t.Fatalf("shrunk to %d ops (%s); want 2 ops", len(res.Records), render(res))
		}
	})

	t.Run("numeric-arg", func(t *testing.T) {
		m := Machine[*int]{
			MaxOps: 10,
			Init:   func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				NewRecordedOp("add", IntRange(1, 10), func(v int) string { return fmt.Sprint(v) }, func(t *T, s *int, v int) {
					*s += v
					if *s >= 3 {
						t.Fatalf("sum %d >= 3", *s)
					}
				}),
			},
		}
		// Three add(1) ops: each is [op=0, val=0]. Deleting one op leaves sum=2 (passes);
		// delete-and-raise deletes one op and raises a remaining arg, then minimizeChoices
		// lowers it to add(1) add(2) (or add(3) in 1 op via a second round!).
		in := []byte{0, 0, 0, 0, 0, 0}
		if res := m.exec1(in, nil, nil); res.Failure == nil || len(res.Records) != 3 {
			t.Fatalf("input %x: failure=%v ops=%d; want 3-op failure", in, res.Failure, len(res.Records))
		}
		out, _ := m.shrink(t, in, nil, nil)
		res := m.exec1(out, nil, nil)
		if res.Failure == nil {
			t.Fatalf("shrunk input %x passed; want failure", out)
		}
		if len(res.Records) > 2 {
			t.Fatalf("shrunk to %d ops (%s); want <= 2 ops", len(res.Records), render(res))
		}
	})
}

// TestFailureReportOrderAndReplayToken checks that Machine.Run prints the
// shrunk op sequence first (with "shrunk N ops -> M ops" when ops were
// reduced), followed by a working -fuzztape.replay=ft1_... command that
// replays the exact failure in 1 case.
func TestFailureReportOrderAndReplayToken(t *testing.T) {
	type shop struct {
		total, promised int
	}
	var initCalls int
	m := Machine[*shop]{
		Name:   "FuzzReportOrder",
		MaxOps: 12,
		Init: func(*T) *shop {
			initCalls++
			return new(shop)
		},
		Ops: []Op[*shop]{
			{Name: "Add(1)", Weight: 3, Apply: func(_ *T, s *shop) {
				s.total++
				if s.total >= 3 {
					s.total++
				}
				s.promised++
			}},
			{Name: "Add(2)", Weight: 1, Apply: func(_ *T, s *shop) {
				s.total += 2
				if s.total >= 3 {
					s.total++
				}
				s.promised += 2
			}},
		},
		Check: func(t *T, s *shop) {
			if s.total != s.promised {
				t.Fatalf("total=%d != promised=%d", s.total, s.promised)
			}
		},
	}

	if os.Getenv("FUZZTAPE_REPORT_CHILD") == "1" {
		t.Chdir(t.TempDir())
		m.Run(t, 200)
		t.Logf("CHILD_INITS=%d", initCalls)
		return
	}

	// Run 1: seed=1 fails with 3 ops and shrinks to 2 ops.
	report := filepath.Join(t.TempDir(), "report.ndjson")
	cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestFailureReportOrderAndReplayToken$", "-fuzztape.seed=1", "-fuzztape.report="+report)
	cmd.Env = append(os.Environ(), "FUZZTAPE_REPORT_CHILD=1")
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if err == nil {
		t.Fatalf("expected failure on seed=1; output:\n%s", out)
	}

	// Must show "shrunk 3 ops -> 2 ops" and "op sequence (2 ops):" BEFORE
	// "shrunk failing input" and "fuzztape: draws (", with NO unshrunk
	// "op sequence (3 ops):" printed ahead of it.
	if strings.Contains(out, "op sequence (3 ops):") {
		t.Errorf("unshrunk op sequence (3 ops) should not be printed; output:\n%s", out)
	}
	idxShrunkHdr := strings.Index(out, "fuzztape: shrunk 3 ops -> 2 ops")
	idxOpSeq := strings.Index(out, "fuzztape: op sequence (2 ops):")
	idxReplay := strings.Index(out, "fuzztape: replay: ")
	idxBytes := strings.Index(out, "fuzztape: shrunk failing input to ")
	idxDraws := strings.Index(out, "fuzztape: draws (2 ops,")
	if idxShrunkHdr < 0 || idxOpSeq < 0 || idxReplay < 0 || idxBytes < 0 || idxDraws < 0 {
		t.Fatalf("missing expected report lines (hdr=%d opSeq=%d replay=%d bytes=%d draws=%d); output:\n%s",
			idxShrunkHdr, idxOpSeq, idxReplay, idxBytes, idxDraws, out)
	}
	if !(idxShrunkHdr < idxOpSeq && idxOpSeq < idxReplay && idxReplay < idxBytes && idxBytes < idxDraws) {
		t.Errorf("report lines out of order (hdr=%d opSeq=%d replay=%d bytes=%d draws=%d); output:\n%s",
			idxShrunkHdr, idxOpSeq, idxReplay, idxBytes, idxDraws, out)
	}

	// The report records the op count the failure was found with.
	recs := readReport(t, report)
	if len(recs) != 1 {
		t.Fatalf("got %d report records, want 1: %v", len(recs), recs)
	}
	if rec := asFailure(t, recs[0]); rec.ShrunkFrom != 3 || len(rec.Ops) != 2 {
		t.Errorf("report shrunk_from = %d with %d ops, want 3 and 2", rec.ShrunkFrom, len(rec.Ops))
	}

	// Extract the printed -fuzztape.replay=ft1_... token and replay it.
	re := regexp.MustCompile(`-fuzztape\.replay=(ft1_[A-Za-z0-9_-]+)`)
	match := re.FindStringSubmatch(out)
	if len(match) != 2 {
		t.Fatalf("no replay token found in output:\n%s", out)
	}
	tok := match[1]

	// Run 2: replay with the printed token must reproduce the exact failure in 1 case.
	replayCmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestFailureReportOrderAndReplayToken$", "-fuzztape.replay="+tok)
	replayCmd.Env = append(os.Environ(), "FUZZTAPE_REPORT_CHILD=1")
	replayRaw, replayErr := replayCmd.CombinedOutput()
	replayOut := string(replayRaw)
	if replayErr == nil {
		t.Fatalf("replay with token %s passed; want failure; output:\n%s", tok, replayOut)
	}
	wantAll(t, replayOut, "total=4 != promised=3", "op sequence (2 ops):", "CHILD_INITS=1")
	wantNone(t, replayOut, "shrunk failing input", "saved failing input")
}
