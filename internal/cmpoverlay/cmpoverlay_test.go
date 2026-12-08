package cmpoverlay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGoroot returns a GOROOT under parent whose trace.go is src.
func fakeGoroot(t *testing.T, parent string, src []byte) string {
	t.Helper()
	goroot := filepath.Join(parent, "go")
	dir := filepath.Join(goroot, "src", "internal", "fuzz")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trace.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	return goroot
}

func TestWrite(t *testing.T) {
	orig, err := os.ReadFile(filepath.Join(runtime.GOROOT(), "src", "internal", "fuzz", "trace.go"))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	tests := []struct {
		name    string
		goroot  string
		wantErr string // "" for success
	}{
		{"known", fakeGoroot(t, t.TempDir(), orig), ""},
		{"unknown", fakeGoroot(t, t.TempDir(), append(orig, '\n')), "has unknown content"},
		{"modcache", fakeGoroot(t, filepath.Join(cache, "golang.org", "toolchain@v0.0.1-go1.27.0.darwin-arm64"), orig), "is in the module cache"},
		{"beside modcache", fakeGoroot(t, cache+"-sibling", orig), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, err := Write(t.TempDir(), tt.goroot, cache)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Write: %v, want error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Write: %v", err)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var spec struct{ Replace map[string]string }
			if err := json.Unmarshal(b, &spec); err != nil {
				t.Fatal(err)
			}
			repl := spec.Replace[filepath.Join(tt.goroot, "src", "internal", "fuzz", "trace.go")]
			if src, err := os.ReadFile(repl); err != nil || !strings.Contains(string(src), "fuzztapeIntHook") {
				t.Fatalf("overlay %s replaces trace.go with %q (%v); want the hooked file", b, repl, err)
			}
		})
	}
}
