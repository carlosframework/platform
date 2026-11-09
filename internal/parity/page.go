package parity

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// Render returns docs/parity.md for rows and pkgs. The output depends only
// on its inputs: areas sorted, rows in file order, packages in file order.
func Render(rows []Row, pkgs []Package) []byte {
	var b bytes.Buffer
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	p("# CLI and console parity\n\n")
	p("This page is generated from `parity/parity.tsv` and `parity/packages.tsv` by `make parity-doc`. Edit those files, then run `make parity-doc`.\n\n")

	// Counts, customer rows only.
	counts := map[Status]int{}
	total := 0
	for _, r := range rows {
		if r.Status.Customer() {
			counts[r.Status]++
			total++
		}
	}
	p("## Counts\n\n")
	p("Only customer rows are counted. Rows outside customer parity appear at the end.\n\n")
	p("Only top-level CLI commands are checked against main.go. Subcommand rows stay hand-maintained until slice 4's registry.\n\n")
	p("| Status | Rows |\n|---|---:|\n")
	for _, s := range customerStatuses {
		p("| %s | %d |\n", s, counts[s])
	}
	p("| Total | %d |\n", total)

	// Customer rows by area.
	byArea := map[string][]Row{}
	var areas []string
	for _, r := range rows {
		if !r.Status.Customer() {
			continue
		}
		if _, ok := byArea[r.Area]; !ok {
			areas = append(areas, r.Area)
		}
		byArea[r.Area] = append(byArea[r.Area], r)
	}
	sort.Strings(areas)
	for _, a := range areas {
		p("\n## %s\n\n", a)
		p("| Row | Status | CLI | Console | Package | Note |\n|---|---|---|---|---|---|\n")
		for _, r := range byArea[a] {
			pkg := ""
			if r.Package != "" {
				pkg = fmt.Sprintf("[%s](#%s)", cell(r.Package), r.Package)
			}
			p("| %s | %s | %s | %s | %s | %s |\n", cell(r.ID), cell(string(r.Status)), members(r.CLI), members(r.Console), pkg, cell(r.Note))
		}
	}

	// Work packages and the gap rows each closes.
	p("\n## Work packages\n")
	for _, pk := range pkgs {
		p("\n<a id=\"%s\"></a>\n\n### %s: %s\n\n", pk.ID, pk.ID, oneLine(pk.Title))
		if pk.Discussion > 0 {
			p("Discussion #%d.\n\n", pk.Discussion)
		} else {
			p("No discussion filed yet.\n\n")
		}
		var gaps []Row
		for _, r := range rows {
			if r.Status == StatusGap && r.Package == pk.ID {
				gaps = append(gaps, r)
			}
		}
		if len(gaps) == 0 {
			p("No gap rows are assigned to this package.\n")
			continue
		}
		for _, r := range gaps {
			side, ms := "CLI", r.CLI
			if len(r.CLI) == 0 {
				side, ms = "console", r.Console
			}
			p("- `%s` (%s), %s has %s\n", r.ID, r.Area, side, plainMembers(ms))
		}
	}

	// Rows outside customer parity, grouped by status.
	byStatus := map[Status][]Row{}
	var extra []Status
	for _, r := range rows {
		if r.Status.Customer() {
			continue
		}
		if !r.Status.known() {
			if _, ok := byStatus[r.Status]; !ok {
				extra = append(extra, r.Status)
			}
		}
		byStatus[r.Status] = append(byStatus[r.Status], r)
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i] < extra[j] })
	p("\n## Outside customer parity\n")
	for _, s := range append(append([]Status{}, outsideStatuses...), extra...) {
		rs := byStatus[s]
		if len(rs) == 0 {
			continue
		}
		p("\n### %s\n\n", cell(string(s)))
		p("| Row | Area | CLI | Console | Note |\n|---|---|---|---|---|\n")
		for _, r := range rs {
			p("| %s | %s | %s | %s | %s |\n", cell(r.ID), cell(r.Area), members(r.CLI), members(r.Console), cell(r.Note))
		}
	}
	return b.Bytes()
}

// cell escapes text for a Markdown table cell.
func cell(s string) string {
	return strings.ReplaceAll(oneLine(s), "|", `\|`)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// members renders members as code spans for a table cell, one per line.
func members(ms []Member) string {
	var parts []string
	for _, m := range ms {
		parts = append(parts, "`"+cell(m.String())+"`")
	}
	return strings.Join(parts, "<br>")
}

// plainMembers renders members as code spans for running text.
func plainMembers(ms []Member) string {
	var parts []string
	for _, m := range ms {
		parts = append(parts, "`"+m.String()+"`")
	}
	return strings.Join(parts, ", ")
}
