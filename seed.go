package fuzztape

import (
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// seedFlag is the -fuzztape.seed setting.
var seedFlag = func() *seedValue {
	v := new(seedValue)
	setting("seed", "seed for fuzztape Machine.Run case generation: an integer, \"random\" (the default) for a fresh one per run, or \"name\" to derive it from the test name", v)
	return v
}()

// A seedValue is the -fuzztape.seed flag. Its zero value, the flag
// unset, draws a fresh seed for each Run, as "random" does.
type seedValue struct {
	set    bool // an integer was given
	random bool // "random" was given
	name   bool // "name" was given
	n      int64
}

func (v *seedValue) String() string {
	switch {
	case v.set:
		return strconv.FormatInt(v.n, 10)
	case v.random:
		return "random"
	case v.name:
		return "name"
	}
	return ""
}

func (v *seedValue) Set(s string) error {
	switch s {
	case "random":
		*v = seedValue{random: true}
		return nil
	case "name":
		*v = seedValue{name: true}
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return errors.New("want an integer, \"random\", or \"name\"")
	}
	*v = seedValue{set: true, n: n}
	return nil
}

// seed returns the seed [Machine.Run] uses in the test named name: the
// flag's integer if one was given, the FNV-1a hash of the name if "name"
// was, so that the test draws the same inputs on every run, and
// otherwise a fresh one from the clock.
func (v *seedValue) seed(name string) int64 {
	switch {
	case v.set:
		return v.n
	case v.name:
		h := fnv.New64a()
		h.Write([]byte(name))
		return int64(h.Sum64())
	}
	return time.Now().UnixNano()
}

// rerun returns the go test command line that reruns the top-level test
// of the test named name with seed, or outside a test binary the command
// that reruns this program with it.
func rerun(name string, seed int64) string {
	if !testing.Testing() {
		return fmt.Sprintf("FUZZTAPE_SEED=%d %s", seed, os.Args[0])
	}
	top, _, _ := strings.Cut(name, "/")
	return fmt.Sprintf("go test -run '^%s$' -fuzztape.seed=%d", regexp.QuoteMeta(top), seed)
}

// subtestsFlag is the -fuzztape.subtests setting.
var subtestsFlag = func() *boolSetting {
	b := new(boolSetting)
	setting("subtests", "run each Machine.Run random case in its own caseNNNN subtest", b)
	return b
}()

// replayFlag is the -fuzztape.replay setting.
var replayFlag = func() *stringSetting {
	s := new(stringSetting)
	setting("replay", "replay a single shrunk case from a fuzztape replay token (ft1_...)", s)
	return s
}()
