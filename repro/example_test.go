package repro_test

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/tmc/fuzztape/repro"
)

// Source formats a failing input and its decoded op trace as a
// standalone regression test.
func ExampleSource() {
	src, err := repro.Source(repro.Test{
		Name:    "TestQueueRepro",
		Machine: "queueMachine",
		Data:    []byte{0x00, 0x01},
		Ops:     []string{"push", "pop"},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(src)
	// Output:
	// func TestQueueRepro(t *testing.T) {
	// 	// 2 bytes, decoding to 2 ops:
	// 	//	push
	// 	//	pop
	// 	data := []byte("\x00\x01")
	// 	queueMachine.Replay(t, data)
	// }
}

// WriteFile writes a complete, gofmt'd regression test file to disk.
func ExampleWriteFile() {
	dir, err := os.MkdirTemp("", "fuzztape-repro-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "repro_test.go")
	if err := repro.WriteFile(path, repro.Test{
		Package: "queue_test",
		Name:    "TestQueueRepro",
		Machine: "queueMachine",
		Data:    []byte{0x00},
		Ops:     []string{"push"},
	}); err != nil {
		log.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(data) > 0)
	// Output:
	// true
}
