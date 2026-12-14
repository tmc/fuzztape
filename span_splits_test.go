package fuzztape_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/splice"
)

func TestSpanSplits(t *testing.T) {
	for _, tt := range []struct {
		name        string
		data        []byte
		init, apply func(*fuzztape.T)
		want        []int
	}{
		{"init", []byte{9, 0, 7, 0, 8}, spanByte, plainByte, []int{1, 3, 5}},
		{"nested", []byte{0, 7, 0, 8}, nil, func(t *fuzztape.T) {
			t.Span("outer", func() { spanByte(t) })
		}, []int{0, 2, 4}},
		{"empty", []byte{0, 7, 0, 8}, nil, func(t *fuzztape.T) {
			t.Byte()
			t.Span("empty", func() {})
		}, []int{0, 2, 4}},
		{"overrun", []byte{0, 7, 0}, nil, spanByte, []int{0, 2}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := spanOps(tt.apply)
			if tt.init != nil {
				m.Init = func(t *fuzztape.T) int { tt.init(t); return 0 }
			}
			if got := m.Exec(tt.data).Splits; !slices.Equal(got, tt.want) {
				t.Errorf("Exec splits = %v, want %v", got, tt.want)
			}
			if got := m.Splits(t, tt.data); !slices.Equal(got, tt.want) {
				t.Errorf("Splits = %v, want %v", got, tt.want)
			}
		})
	}
}

func plainByte(t *fuzztape.T) { t.Byte() }
func spanByte(t *fuzztape.T)  { t.Span("arg", func() { t.Byte() }) }

func spanOps(apply func(*fuzztape.T)) fuzztape.Machine[int] {
	return fuzztape.Machine[int]{
		Init: func(*fuzztape.T) int { return 0 },
		Ops:  []fuzztape.Op[int]{{Name: "x", Apply: func(t *fuzztape.T, _ int) { apply(t) }}},
	}
}

func TestSpanSplice(t *testing.T) {
	m := spanOps(spanByte)
	a, b := []byte{0, 7, 0, 8}, []byte{0, 9, 0, 10}
	r := m.Exec(a)
	if len(r.Records) != 2 || r.Failure != nil {
		t.Fatalf("Exec = %+v", r)
	}
	cuts := []int{0, 2, 4}
	if !slices.Equal(r.Splits, cuts) {
		t.Errorf("splits = %v, want %v", r.Splits, cuts)
	}
	t.Run("Delete", func(t *testing.T) {
		if got := splice.Delete(a, r.Splits, 0, 1); !bytes.Equal(got, []byte{0, 8}) {
			t.Errorf("Delete = %v, want [0 8]", got)
		}
	})
	t.Run("Cross", func(t *testing.T) {
		got := splice.Cross(a, r.Splits, b, m.Exec(b).Splits)
		want := splice.Cross(a, cuts, b, cuts)
		if !slices.EqualFunc(got, want, bytes.Equal) {
			t.Errorf("Cross = %v, want %v", got, want)
		}
	})
}

func TestExecTestSpanSplits(t *testing.T) {
	m := spanOps(func(t *fuzztape.T) {
		t.Span("outer", func() { spanByte(t) })
	})
	data := []byte{0, 7, 0, 8}
	for _, bubble := range []bool{false, true} {
		m.Bubble = bubble
		r := m.ExecTest(t, data)
		if r.Failure != nil || !slices.Equal(r.Splits, []int{0, 2, 4}) {
			t.Fatalf("Bubble=%t: splits %v, failure %v, want [0 2 4], nil", bubble, r.Splits, r.Failure)
		}
		if got := splice.Delete(data, r.Splits, 0, 1); !bytes.Equal(got, []byte{0, 8}) {
			t.Errorf("Bubble=%t: Delete = %v, want [0 8]", bubble, got)
		}
	}
}
