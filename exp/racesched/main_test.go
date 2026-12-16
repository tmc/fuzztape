package racesched_test

import (
	"os"
	"testing"

	"github.com/tmc/fuzztape/exp/racesched"
)

func TestMain(m *testing.M) { os.Exit(racesched.Main(m)) }
