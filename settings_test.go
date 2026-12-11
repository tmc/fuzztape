package fuzztape

import (
	"flag"
	"testing"
)

func TestSetFromEnv(t *testing.T) {
	for _, tt := range []struct {
		name, env, val string
		v              flag.Value
		want           string
		wantErr        bool
	}{
		{"unset", "FUZZTAPE_SHRINK", "", new(shrinkValue), "choices", false},
		{"shrink", "FUZZTAPE_SHRINK", "bytes", new(shrinkValue), "bytes", false},
		{"shrink bad", "FUZZTAPE_SHRINK", "fast", new(shrinkValue), "choices", true},
		{"failures", "FUZZTAPE_FAILURES", "all", new(failuresValue), "all", false},
		{"subtests", "FUZZTAPE_SUBTESTS", "true", new(boolSetting), "true", false},
		{"subtests bad", "FUZZTAPE_SUBTESTS", "yes", new(boolSetting), "false", true},
		{"replay", "FUZZTAPE_REPLAY", "ft1_x", new(stringSetting), "ft1_x", false},
		{"seed", "FUZZTAPE_SEED", "42", new(seedValue), "42", false},
		{"seed bad", "FUZZTAPE_SEED", "x", new(seedValue), "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.env, tt.val)
			name := tt.env[len("FUZZTAPE_"):]
			err := setFromEnv(name, tt.v)
			if (err != nil) != tt.wantErr {
				t.Fatalf("setFromEnv(%s=%q) error = %v, want error %v", tt.env, tt.val, err, tt.wantErr)
			}
			if !tt.wantErr && tt.v.String() != tt.want {
				t.Errorf("%s=%q: got %q, want %q", tt.env, tt.val, tt.v.String(), tt.want)
			}
		})
	}
}
