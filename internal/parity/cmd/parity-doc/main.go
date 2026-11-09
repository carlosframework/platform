// Command parity-doc writes docs/parity.md from parity/parity.tsv and
// parity/packages.tsv. It refuses to write while the table breaks a rule,
// so the page never shows a table the tests would reject.
//
// Usage: parity-doc [-root dir]   (make parity-doc)
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/parity"
)

func main() {
	root := flag.String("root", ".", "repository root holding parity/ and docs/")
	flag.Parse()
	if err := run(*root); err != nil {
		fmt.Fprintln(os.Stderr, "parity-doc:", err)
		os.Exit(1)
	}
}

func run(root string) error {
	rows, err := parity.Load(filepath.Join(root, "parity", "parity.tsv"))
	if err != nil {
		return err
	}
	pkgs, err := parity.LoadPackages(filepath.Join(root, "parity", "packages.tsv"))
	if err != nil {
		return err
	}
	if probs := parity.Check(rows, pkgs); len(probs) > 0 {
		for _, p := range probs {
			fmt.Fprintln(os.Stderr, p)
		}
		return fmt.Errorf("%d problem(s) in the table; docs/parity.md not written", len(probs))
	}
	return os.WriteFile(filepath.Join(root, "docs", "parity.md"), parity.Render(rows, pkgs), 0o644)
}
