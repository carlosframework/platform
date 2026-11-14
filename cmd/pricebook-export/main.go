// Command pricebook-export writes the public price export (schema 3) a
// pricing page renders from: a plan catalog and the price book that prices
// it, joined and byte-stable. The schema is
// docs/superpowers/specs/2026-10-25-public-price-export-schema-3.md. Since
// catalog 2026-11-14-v1 every plan is flat (no team block) and carries the
// name people see it called (Teams for the key community).
//
//	pricebook-export -catalog <file> -book <file> [-o <file>]
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/carlosframework/platform/internal/plans"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "pricebook-export:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("pricebook-export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	catalogPath := fs.String("catalog", "", "plan catalog file")
	bookPath := fs.String("book", "", "price book file")
	outPath := fs.String("o", "", "write the export here instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *catalogPath == "" {
		return errors.New("-catalog is required")
	}
	if *bookPath == "" {
		return errors.New("-book is required")
	}
	cat, err := plans.LoadCatalog(*catalogPath)
	if err != nil {
		return err
	}
	book, err := plans.LoadPriceBook(*bookPath, cat)
	if err != nil {
		return err
	}
	out, err := plans.PublicExport(cat, book)
	if err != nil {
		return err
	}
	if *outPath == "" {
		_, err = stdout.Write(out)
		return err
	}
	return os.WriteFile(*outPath, out, 0o644)
}
