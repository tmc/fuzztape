// Command covgen generates a Go coverage table for foreign counters.
// It is experimental and may change or be removed.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tmc/fuzztape/exp/extcoverage"
)

func main() {
	if err := runCovgen(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "covgen:", err)
		os.Exit(1)
	}
}

func runCovgen(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("covgen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	n := fs.Int("n", -1, "number of foreign counters (or maximum capacity for runtime layouts)")
	digest := fs.String("digest", "", "digest identifying the foreign build (optional; omit for runtime digests)")
	digestFile := fs.String("digest-file", "", "compute the digest as the SHA-256 of this file")
	tags := fs.String("tags", "", "build constraint expression for a //go:build line")
	pkg := fs.String("pkg", os.Getenv("GOPACKAGE"), "package name of the generated file")
	out := fs.String("o", "", "output file (default zname.go)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: covgen -n counters [-digest d | -digest-file f] [-tags expr] [-pkg p] [-o file] name")
	}
	name := fs.Arg(0)
	switch {
	case *n < 0:
		return errors.New("-n is required")
	case *pkg == "":
		return errors.New("-pkg is required outside go generate")
	case *digest != "" && *digestFile != "":
		return errors.New("-digest and -digest-file are exclusive")
	}
	if *digestFile != "" {
		b, err := os.ReadFile(*digestFile)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		*digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	if *out == "" {
		*out = "z" + strings.ToLower(name) + ".go"
	}
	var buf bytes.Buffer
	l := extcoverage.Layout{Counters: *n, Digest: *digest}
	opts := &extcoverage.GenerateOptions{
		BuildTags: *tags,
		Command:   append([]string{"covgen"}, args...),
	}
	if err := extcoverage.Generate(&buf, *pkg, name, l, opts); err != nil {
		return err
	}
	return os.WriteFile(*out, buf.Bytes(), 0o666)
}
