package fuzztape

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplayTokenRoundTrip(t *testing.T) {
	large := make([]byte, 300)
	for i := range large {
		large[i] = byte(i*31 + 7)
	}
	tests := []struct {
		name string
		seed uint64
		data []byte
	}{
		{"empty_zero_seed", 0, nil},
		{"empty_nonzero_seed", 42, []byte{}},
		{"small_data", 123456789, []byte{0x00, 0x01, 0x02, 0xff}},
		{"max_seed", math.MaxUint64, []byte("hello fuzztape")},
		{"large_data_multibyte_uvarint", 0x0123456789abcdef, large},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok := encodeReplayToken(tt.seed, tt.data)
			if !strings.HasPrefix(tok, replayTokenPrefix) {
				t.Fatalf("token %q missing prefix %q", tok, replayTokenPrefix)
			}
			if strings.ContainsAny(tok, "+/=") {
				t.Fatalf("token %q is not unpadded base64url", tok)
			}
			gotSeed, gotData, err := decodeReplayToken(tok)
			if err != nil {
				t.Fatalf("decodeReplayToken(%q): %v", tok, err)
			}
			if gotSeed != tt.seed {
				t.Errorf("seed = %d, want %d", gotSeed, tt.seed)
			}
			if !bytes.Equal(gotData, tt.data) {
				t.Errorf("data = %x, want %x", gotData, tt.data)
			}
			if got := formatReplayFlag(tt.seed, tt.data); got != "-fuzztape.replay="+tok {
				t.Errorf("formatReplayFlag = %q, want %q", got, "-fuzztape.replay="+tok)
			}
		})
	}
	got := rerunReplay("TestFoo/sub", 7, []byte{1}, nil)
	wantTok := encodeReplayTokenFor("TestFoo/sub", 7, []byte{1}, nil)
	if !strings.Contains(got, "-run '^TestFoo$/^sub$'") || !strings.Contains(got, "-fuzztape.replay="+wantTok) {
		t.Errorf("rerunReplay = %q, want -run '^TestFoo$/^sub$' and -fuzztape.replay=%s", got, wantTok)
	}
}

// buildRawToken constructs a token with arbitrary header/body and a valid CRC-32C,
// so tests can exercise version, flag, and length checks past the checksum.
func buildRawToken(version, flags byte, seed uint64, dataLen uint64, body []byte) string {
	var buf []byte
	buf = append(buf, version, flags)
	buf = binary.BigEndian.AppendUint64(buf, seed)
	buf = binary.AppendUvarint(buf, dataLen)
	buf = append(buf, body...)
	sum := crc32.Checksum(buf, replayTokenCRC)
	buf = binary.BigEndian.AppendUint32(buf, sum)
	return replayTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
}

func TestReplayTokenCorruption(t *testing.T) {
	valid := encodeReplayToken(0xdeadbeefcafebabe, []byte{0x10, 0x20, 0x30, 0x40})
	rawValid, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(valid, replayTokenPrefix))
	if err != nil {
		t.Fatal(err)
	}
	flipByte := func(idx int) string {
		b := append([]byte(nil), rawValid...)
		b[idx] ^= 0x01
		return replayTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	}

	tests := []struct {
		name    string
		tok     string
		wantSub string
	}{
		{"empty", "", "prefix"},
		{"wrong_prefix", "ft2_" + strings.TrimPrefix(valid, replayTokenPrefix), "prefix"},
		{"bad_base64", "ft1_!!!not-base64!!!", "base64"},
		{"padded_base64", valid + "=", "base64"},
		{"truncated_empty_body", "ft1_", "truncated"},
		{"truncated_short", "ft1_" + base64.RawURLEncoding.EncodeToString(rawValid[:10]), "truncated"},
		{"flipped_payload_version", flipByte(0), "checksum"},
		{"flipped_payload_seed", flipByte(5), "checksum"},
		{"flipped_payload_data", flipByte(len(rawValid) - 5), "checksum"},
		{"flipped_crc", flipByte(len(rawValid) - 1), "checksum"},
		{"unsupported_version_2", buildRawToken(2, 0, 1, 2, []byte{1, 2}), "version"},
		{"unsupported_version_0", buildRawToken(0, 0, 1, 2, []byte{1, 2}), "version"},
		{"truncated_test_name_flag", buildRawToken(1, replayFlagTestName, 1, 99, []byte{1, 2}), "test name length"},
		{"unknown_flag_bit", buildRawToken(1, 0x80, 1, 2, []byte{1, 2}), "flags"},
		{"data_len_too_large", buildRawToken(1, 0, 1, 5, []byte{1, 2}), "length mismatch"},
		{"data_len_trailing_bytes", buildRawToken(1, 0, 1, 1, []byte{1, 2, 3}), "length mismatch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := decodeReplayToken(tt.tok)
			if err == nil {
				t.Fatalf("decodeReplayToken(%q) succeeded, want error containing %q", tt.tok, tt.wantSub)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("decodeReplayToken(%q) error = %q, want substring %q", tt.tok, err.Error(), tt.wantSub)
			}
		})
	}
}

// replayCounterMachine is a small deterministic machine whose Init increments
// *executions once per case and whose Check fails when sum >= 4 (unless fixed).
func replayCounterMachine(executions *int, fixed bool) Machine[*int] {
	return Machine[*int]{
		Init: func(*T) *int {
			*executions++
			n := 0
			return &n
		},
		Ops: []Op[*int]{
			NewRecordedOp("add", IntRange(1, 3), func(v int) string { return fmt.Sprintf("%d", v) }, func(_ *T, s *int, v int) {
				*s += v
			}),
		},
		Check: func(t *T, s *int) {
			if !fixed && *s >= 4 {
				t.Fatalf("sum reached %d", *s)
			}
		},
		Health: Health{MinCases: 20},
	}
}

func TestReplayTokenSingleCase(t *testing.T) {
	if mode := os.Getenv("FUZZTAPE_REPLAY_CHILD"); mode != "" {
		dir := t.TempDir()
		t.Chdir(dir)
		var executions int
		defer func() {
			t.Logf("EXECUTIONS=%d", executions)
			if _, err := os.Stat(filepath.Join(dir, "testdata")); err == nil {
				t.Errorf("unexpected testdata directory created during replay")
			}
		}()
		fixed := mode == "fixed"
		replayCounterMachine(&executions, fixed).Run(t, 500)
		return
	}

	// Build a minimal failing corpus input directly using Exec so we know the exact bytes.
	// Each op consumes 1 byte for op selection (0x00) + 1 byte for IntRange(1, 3) (0x02 => 3),
	// twice => add(3), add(3) => sum=6 >= 4.
	var probeExecs int
	data := []byte{0x00, 0x02, 0x00, 0x02}
	res := replayCounterMachine(&probeExecs, false).Exec(data)
	if res.Failure == nil || !strings.Contains(res.Failure.Message, "sum reached 6") {
		t.Fatalf("probe Exec(%x) failure = %v, want 'sum reached 6'", data, res.Failure)
	}
	tok := encodeReplayToken(0x123456789abcdef0, data)

	runChild := func(mode, flagVal string) (string, error) {
		t.Helper()
		cmd := exec.Command(os.Args[0],
			"-test.run", "^TestReplayTokenSingleCase$",
			"-test.v",
			"-fuzztape.replay="+flagVal,
		)
		cmd.Env = append(os.Environ(), "FUZZTAPE_REPLAY_CHILD="+mode)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	t.Run("failing_machine_runs_exactly_one_case", func(t *testing.T) {
		out, err := runChild("failing", tok)
		if err == nil {
			t.Fatalf("expected failing replay to fail, but it passed:\n%s", out)
		}
		if !strings.Contains(out, "sum reached 6") {
			t.Errorf("output missing exact failure 'sum reached 6':\n%s", out)
		}
		if !strings.Contains(out, "EXECUTIONS=1") {
			t.Errorf("expected exactly 1 execution (zero search, zero shrink), got:\n%s", out)
		}
		if strings.Contains(out, "shrunk failing input") || strings.Contains(out, "saved failing input") {
			t.Errorf("replay must not shrink or save corpus files:\n%s", out)
		}
	})

	t.Run("fixed_machine_runs_exactly_one_case_and_passes", func(t *testing.T) {
		out, err := runChild("fixed", tok)
		if err != nil {
			t.Fatalf("expected fixed replay to pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "EXECUTIONS=1") {
			t.Errorf("expected exactly 1 execution, got:\n%s", out)
		}
	})

	t.Run("corrupted_token_fails_with_zero_cases", func(t *testing.T) {
		out, err := runChild("failing", tok[:len(tok)-2]+"AA")
		if err == nil {
			t.Fatalf("expected corrupted token to fail, but it passed:\n%s", out)
		}
		if !strings.Contains(out, "checksum") {
			t.Errorf("expected checksum error, got:\n%s", out)
		}
		if !strings.Contains(out, "EXECUTIONS=0") {
			t.Errorf("expected 0 executions on invalid token, got:\n%s", out)
		}
	})
}

// goldenMacReplayToken was generated on macOS arm64 from:
//
//	encodeReplayToken(0x0123456789abcdef, []byte{0x00, 0x02, 0x00, 0x02})
//
// It must decode and replay identically on macOS and Linux.
const goldenMacReplayToken = "ft1_AQABI0VniavN7wQAAgAC9kq1RA"

func TestReplayTokenCrossPlatform(t *testing.T) {
	if os.Getenv("FUZZTAPE_REPLAY_GOLDEN_CHILD") == "1" {
		t.Chdir(t.TempDir())
		var executions int
		defer func() {
			t.Logf("EXECUTIONS=%d", executions)
		}()
		replayCounterMachine(&executions, false).Run(t, 500)
		return
	}

	const wantSeed = uint64(0x0123456789abcdef)
	wantData := []byte{0x00, 0x02, 0x00, 0x02}
	if got := encodeReplayToken(wantSeed, wantData); got != goldenMacReplayToken {
		t.Fatalf("encodeReplayToken(%#x, %x) = %q, want %q", wantSeed, wantData, got, goldenMacReplayToken)
	}
	seed, data, err := decodeReplayToken(goldenMacReplayToken)
	if err != nil {
		t.Fatalf("decodeReplayToken(golden): %v", err)
	}
	if seed != wantSeed || !bytes.Equal(data, wantData) {
		t.Fatalf("decoded (%#x, %x), want (%#x, %x)", seed, data, wantSeed, wantData)
	}

	cmd := exec.Command(os.Args[0],
		"-test.run", "^TestReplayTokenCrossPlatform$",
		"-test.v",
		"-fuzztape.replay="+goldenMacReplayToken,
	)
	cmd.Env = append(os.Environ(), "FUZZTAPE_REPLAY_GOLDEN_CHILD=1")
	out, err := cmd.CombinedOutput()
	s := string(out)
	if err == nil {
		t.Fatalf("expected golden replay to fail, but it passed:\n%s", s)
	}
	for _, want := range []string{"sum reached 6", "add(3)", "EXECUTIONS=1"} {
		if !strings.Contains(s, want) {
			t.Errorf("golden replay output missing %q:\n%s", want, s)
		}
	}
}
