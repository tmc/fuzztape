package fuzztape

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestRecord(t *testing.T) {
	m := Machine[*[]int]{
		Init: func(t *T) *[]int {
			t.RecordArgs("ignored in Init")
			return new([]int)
		},
		Ops: []Op[*[]int]{
			OpOver("pick", func(s *[]int) []int { return []int{10, 20, 30} }, func(t *T, s *[]int, v int) {
				t.RecordArgs("first")
				t.RecordArgs(fmt.Sprint(v))
				*s = append(*s, v)
			}),
			{Name: "plain", Apply: func(t *T, s *[]int) {}},
		},
		Check: func(t *T, s *[]int) { t.RecordArgs("ignored in Check") },
	}
	tests := []struct {
		name string
		data []byte
		want []string
	}{
		{"op with Record", []byte{0, 2}, []string{"pick 30"}},
		{"op without Record", []byte{1}, []string{"plain"}},
		{"both", []byte{0, 1, 1}, []string{"pick 20", "plain"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := m.Exec(tt.data)
			var got []string
			for _, rec := range r.Records {
				got = append(got, strings.TrimSpace(rec.Name+" "+rec.Args))
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("records = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOnFailure(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		calls := 0
		m := Machine[*int]{
			Init: func(t *T) *int { return new(int) },
			Ops: []Op[*int]{
				OpOver("add", func(*int) []int { return []int{1, 2, 3} }, func(t *T, s *int, v int) {
					t.RecordArgs(fmt.Sprint(v))
					*s += v
				}),
			},
			Check: func(t *T, s *int) {
				if *s >= 5 {
					t.Fatalf("sum %d", *s)
				}
			},
			OnFailure: func(t *testing.T, data []byte, r Result) {
				calls++
				var ops []string
				for _, rec := range r.Records {
					ops = append(ops, rec.Name+" "+rec.Args)
				}
				t.Logf("onfailure %d: %d bytes, failure=%v, ops=%s", calls, len(data), r.Failure != nil, strings.Join(ops, ","))
			},
		}
		m.Run(t, 200)
		return
	}
	out, err := runChild(t, "^TestOnFailure$")
	if err == nil {
		t.Fatalf("child passed:\n%s", out)
	}
	wantAll(t, out, "onfailure 1:", "failure=true", "saved failing input")
	if !regexp.MustCompile(`ops=add [123](,add [123])*\n`).MatchString(out) {
		t.Errorf("OnFailure did not get recorded op args:\n%s", out)
	}
	wantNone(t, out, "onfailure 2:")
	if i, j := strings.Index(out, "saved failing input"), strings.Index(out, "onfailure 1:"); i > j {
		t.Errorf("OnFailure ran before the input was saved:\n%s", out)
	}
}
