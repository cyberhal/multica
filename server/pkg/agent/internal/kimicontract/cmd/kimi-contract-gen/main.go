package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"

	"github.com/multica-ai/multica/server/pkg/agent/internal/kimicontract"
)

func main() {
	fixturePath := flag.String("fixture", "", "path to the reviewed Kimi contract fixture")
	outputPath := flag.String("output", "", "path to the generated Go file")
	packageName := flag.String("package", "agent", "generated Go package")
	check := flag.Bool("check", false, "fail if output is not in sync instead of writing it")
	flag.Parse()
	if *fixturePath == "" || *outputPath == "" {
		fail("-fixture and -output are required")
	}
	raw, err := os.ReadFile(*fixturePath)
	if err != nil {
		fail("read fixture: %v", err)
	}
	fixture, err := kimicontract.ParseStrict(raw)
	if err != nil {
		fail("validate fixture: %v", err)
	}
	generated, err := kimicontract.RenderGo(fixture, *packageName)
	if err != nil {
		fail("render Go contract: %v", err)
	}
	if *check {
		current, err := os.ReadFile(*outputPath)
		if err != nil {
			fail("read generated output: %v", err)
		}
		if !bytes.Equal(current, generated) {
			fail("generated Kimi contract is stale")
		}
		return
	}
	if err := os.WriteFile(*outputPath, generated, 0o644); err != nil {
		fail("write generated output: %v", err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
