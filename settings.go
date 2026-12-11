package fuzztape

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Every fuzztape setting follows one rule. In a go test binary it is a
// flag, -fuzztape.name. In any other program, such as one that runs its
// tests through testing.Main, it is the environment variable
// FUZZTAPE_NAME instead, and there is no flag, so a program that imports
// the package for Machine.Exec finds no fuzztape flag on its command
// line. A malformed environment value is reported by the first Run, from
// settingErr.

// setting registers v as the flag -fuzztape.name in a test binary, and
// elsewhere sets it from $FUZZTAPE_NAME.
func setting(name, usage string, v flag.Value) {
	if testing.Testing() {
		flag.Var(v, "fuzztape."+name, usage)
		return
	}
	if err := setFromEnv(name, v); err != nil {
		settingErr = errors.Join(settingErr, err)
	}
}

// setFromEnv sets v from $FUZZTAPE_NAME, if that is set.
func setFromEnv(name string, v flag.Value) error {
	env := "FUZZTAPE_" + strings.ToUpper(name)
	s := os.Getenv(env)
	if s == "" {
		return nil
	}
	if err := v.Set(s); err != nil {
		return fmt.Errorf("fuzztape: %s=%s: %w", env, s, err)
	}
	return nil
}

// settingErr holds the malformed environment values setting found.
var settingErr error

// A boolSetting is a boolean setting. As a flag it may be given alone,
// as -fuzztape.name.
type boolSetting bool

func (b *boolSetting) String() string { return strconv.FormatBool(bool(*b)) }

func (b *boolSetting) Set(s string) error {
	v, err := strconv.ParseBool(s)
	if err != nil {
		return errors.New("want true or false")
	}
	*b = boolSetting(v)
	return nil
}

func (b *boolSetting) IsBoolFlag() bool { return true }

// A stringSetting is a setting with any string value.
type stringSetting string

func (s *stringSetting) String() string     { return string(*s) }
func (s *stringSetting) Set(v string) error { *s = stringSetting(v); return nil }
