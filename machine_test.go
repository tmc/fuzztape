package fuzztape

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCorpusEntries checks that only a missing corpus directory counts as an
// empty corpus. A regular file where the directory belongs used to be
// indistinguishable from absence, so Run replayed nothing and still passed.
func TestCorpusEntries(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	if entries, err := corpusEntries(missing); err != nil || entries != nil {
		t.Errorf("corpusEntries(missing) = %v, %v; want nil, nil", entries, err)
	}

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("go test fuzz v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := corpusEntries(file); err == nil {
		t.Error("corpusEntries(regular file) = nil error; want the read to fail")
	}

	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "seed"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := corpusEntries(real)
	if err != nil || len(entries) != 1 {
		t.Errorf("corpusEntries(dir) = %d entries, %v; want 1, nil", len(entries), err)
	}
}

func TestWithWeight(t *testing.T) {
	op := Op[int]{Name: "a", Weight: 1, Apply: func(*T, int) {}}
	w := op.WithWeight(5)
	if w.Weight != 5 || w.Name != "a" || w.Apply == nil {
		t.Errorf("WithWeight(5) = %+v, want op with Weight 5", w)
	}
	if op.Weight != 1 {
		t.Errorf("WithWeight changed the original: Weight = %d, want 1", op.Weight)
	}
}

func TestPickT(t *testing.T) {
	var got string
	m := Machine[int]{
		Init: func(*T) int { return 0 },
		Ops: []Op[int]{{Name: "pick", Apply: func(t *T, _ int) {
			got = Pick(t, []string{"x", "y", "z"})
		}}},
	}
	if res := m.Exec([]byte{0, 2}); res.Failure != nil {
		t.Fatalf("Exec: %v", res.Failure)
	}
	if want := Pick(New([]byte{2}), []string{"x", "y", "z"}); got != want {
		t.Errorf("Pick(t, ...) = %q, want %q, as Pick(t.Tape, ...) gives", got, want)
	}
}
