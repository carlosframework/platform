package main

import (
	"bytes"
	"flag"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/clireg"
)

// updateProjection rewrites parity/cli.tsv: make parity-doc passes it.
var updateProjection = flag.Bool("update", false, "rewrite parity/cli.tsv from the command tree")

const projectionFile = "parity/cli.tsv"

// renderCLIProjection is parity/cli.tsv (spec D1): one line per runnable
// command, internal ones included, sorted by ID. internal/parity and
// internal/docsite read it; neither can import package main.
func renderCLIProjection(root *clireg.Node) []byte {
	var lines []string
	for _, e := range clireg.Runnable(root) {
		// effect, scope, tool, flags and enums come with the argument
		// model (later steps); until then each is "-".
		lines = append(lines, strings.Join([]string{e.ID, string(e.Node.Audience), "-", "-", "-", "-", "-"}, "\t"))
	}
	sort.Strings(lines)
	var b bytes.Buffer
	b.WriteString("# Every command the carlos binary runs, from its command tree (commands.go).\n")
	b.WriteString("# Generated: make parity-doc. Do not edit by hand.\n")
	b.WriteString("id\taudience\teffect\tscope\ttool\tflags\tenums\n")
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	return b.Bytes()
}

// TestCLIProjection fails when parity/cli.tsv is not what the tree
// projects; -update rewrites it.
func TestCLIProjection(t *testing.T) {
	want := renderCLIProjection(commandRoot())
	if *updateProjection {
		if err := os.WriteFile(projectionFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(projectionFile)
	if err != nil {
		t.Fatalf("%v: run make parity-doc", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is stale: run make parity-doc", projectionFile)
	}
}
