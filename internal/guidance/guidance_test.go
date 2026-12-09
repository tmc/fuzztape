package guidance

import "testing"

func TestSupported(t *testing.T) {
	tests := []struct {
		goversion string
		want      bool
	}{
		{"go1.25.9", false},
		{"go1.26.0", true},
		{"go1.26rc1", true},
		{"go1.27.0", true},
		{"go1.27.4 X:nodwarf5", true},
		{"go1.28-devel_7b27665111 Mon Nov 2 14:49:05 2026 -0800", false},
		{"devel go1.28-7b27665111", false},
		{"go1.28.0", false},
		{"go1.2", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := Supported(tt.goversion); got != tt.want {
			t.Errorf("Supported(%q) = %t, want %t", tt.goversion, got, tt.want)
		}
	}
}
