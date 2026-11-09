// Package parity reads the CLI and console parity table
// (parity/parity.tsv) and its work packages (parity/packages.tsv), checks
// the table's structural rules and renders docs/parity.md from it.
//
// The table is the stock of what a customer can do from the CLI, from the
// console, or from both. Tests in this package and in package console hold
// it against the code; this package knows only the files.
package parity

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Status says how a row's capability is covered.
type Status string

// Customer statuses count towards parity; the rest are outside it.
const (
	StatusBoth        Status = "both"
	StatusPartial     Status = "partial"
	StatusGap         Status = "gap"
	StatusCLIOnly     Status = "cli-only"
	StatusConsoleOnly Status = "console-only"

	StatusOperator Status = "operator"
	StatusBoxLocal Status = "box-local"
	StatusAuth     Status = "auth"
	StatusDemo     Status = "demo"
	StatusAsset    Status = "asset"
	StatusInternal Status = "internal"
)

// customerStatuses and outsideStatuses fix the order statuses appear in
// on the page and in messages.
var (
	customerStatuses = []Status{StatusBoth, StatusPartial, StatusGap, StatusCLIOnly, StatusConsoleOnly}
	outsideStatuses  = []Status{StatusOperator, StatusBoxLocal, StatusAuth, StatusDemo, StatusAsset, StatusInternal}
)

// Customer reports whether rows of this status count towards parity.
func (s Status) Customer() bool {
	for _, c := range customerStatuses {
		if s == c {
			return true
		}
	}
	return false
}

func (s Status) known() bool {
	if s.Customer() {
		return true
	}
	for _, o := range outsideStatuses {
		if s == o {
			return true
		}
	}
	return false
}

// Member is one CLI command path or console route in a row, with an
// optional qualifier naming the part of it the row is about.
type Member struct{ Text, Qualifier string }

// String returns the member as written in the table.
func (m Member) String() string {
	if m.Qualifier == "" {
		return m.Text
	}
	return m.Text + " [" + m.Qualifier + "]"
}

// Row is one line of parity/parity.tsv.
type Row struct {
	Line               int // 1-based line in the file
	ID, Area           string
	Status             Status
	CLI, Console       []Member
	Package, MCP, Note string
}

// Package is one line of parity/packages.tsv. Discussion is 0 until the
// package's amadan discussion is filed.
type Package struct {
	ID, Title  string
	Discussion int
	Line       int
}

const (
	tableHeader   = "id\tarea\tstatus\tcli\tconsole\tpackage\tmcp\tnote"
	packageHeader = "id\ttitle\tdiscussion"
	// memberSep separates members within the cli and console fields.
	memberSep = " ; "
)

var (
	idRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	areaRE = regexp.MustCompile(`^[a-z][a-z-]*$`)
)

// lines calls fn with every line of r that is not blank or a comment,
// stopping at the first error. The first such line is the header, which
// must equal header exactly.
func lines(r io.Reader, header string, fn func(n int, line string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	n := 0
	seenHeader := false
	for sc.Scan() {
		n++
		line := strings.TrimSuffix(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !seenHeader {
			if line != header {
				return fmt.Errorf("line %d: header must be exactly %q", n, header)
			}
			seenHeader = true
			continue
		}
		if err := fn(n, line); err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !seenHeader {
		return fmt.Errorf("no header line; want %q", header)
	}
	return nil
}

// Parse reads a parity table. It checks syntax only (columns, id and area
// shape, member syntax, an empty mcp column); Check applies the rules.
func Parse(r io.Reader) ([]Row, error) {
	var rows []Row
	err := lines(r, tableHeader, func(n int, line string) error {
		f := strings.Split(line, "\t")
		if len(f) != 8 {
			return fmt.Errorf("want 8 tab-separated columns (%s), got %d", strings.ReplaceAll(tableHeader, "\t", ", "), len(f))
		}
		row := Row{Line: n, ID: f[0], Area: f[1], Status: Status(f[2]), Package: f[5], MCP: f[6], Note: f[7]}
		if !idRE.MatchString(row.ID) {
			return fmt.Errorf("id %q must be lower-case letters, digits and hyphens, starting with a letter or digit", row.ID)
		}
		if !areaRE.MatchString(row.Area) {
			return fmt.Errorf("row %s: area %q must be lower-case letters and hyphens, starting with a letter", row.ID, row.Area)
		}
		if row.MCP != "" {
			return fmt.Errorf("row %s: the mcp column must be empty for now", row.ID)
		}
		var err error
		if row.CLI, err = parseMembers(f[3]); err != nil {
			return fmt.Errorf("row %s: cli: %w", row.ID, err)
		}
		if row.Console, err = parseMembers(f[4]); err != nil {
			return fmt.Errorf("row %s: console: %w", row.ID, err)
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// parseMembers splits a cli or console field into members.
func parseMembers(field string) ([]Member, error) {
	if field == "" {
		return nil, nil
	}
	var out []Member
	for _, s := range strings.Split(field, memberSep) {
		m, err := parseMember(s)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// parseMember reads "text" or "text [qualifier]".
func parseMember(s string) (Member, error) {
	if s == "" {
		return Member{}, fmt.Errorf("empty member; members are separated by %q", memberSep)
	}
	if strings.TrimSpace(s) != s {
		return Member{}, fmt.Errorf("member %q has leading or trailing spaces", s)
	}
	text, qual := s, ""
	if i := strings.Index(s, " ["); i >= 0 {
		if !strings.HasSuffix(s, "]") {
			return Member{}, fmt.Errorf("member %q: a qualifier must end the member, as in \"apps set [--swap]\"", s)
		}
		text, qual = s[:i], s[i+2:len(s)-1]
		if qual == "" {
			return Member{}, fmt.Errorf("member %q has an empty qualifier", s)
		}
		if strings.ContainsAny(qual, "[]") {
			return Member{}, fmt.Errorf("member %q: a member takes one qualifier, without brackets inside it", s)
		}
	}
	if strings.ContainsAny(text, "[]") {
		return Member{}, fmt.Errorf("member %q: write a qualifier after a space, as in \"apps set [--swap]\"", s)
	}
	return Member{Text: text, Qualifier: qual}, nil
}

// Load reads the parity table at path.
func Load(path string) ([]Row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, nil
}

// ParsePackages reads a work-package list. An empty discussion column
// means the package's discussion is not filed yet (Discussion 0).
func ParsePackages(r io.Reader) ([]Package, error) {
	var pkgs []Package
	seen := map[string]int{}
	err := lines(r, packageHeader, func(n int, line string) error {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			return fmt.Errorf("want 3 tab-separated columns (id, title, discussion), got %d", len(f))
		}
		p := Package{ID: f[0], Title: f[1], Line: n}
		if !idRE.MatchString(p.ID) {
			return fmt.Errorf("package id %q must be lower-case letters, digits and hyphens", p.ID)
		}
		if prev, ok := seen[p.ID]; ok {
			return fmt.Errorf("package %s is already listed on line %d", p.ID, prev)
		}
		seen[p.ID] = n
		if strings.TrimSpace(p.Title) == "" {
			return fmt.Errorf("package %s needs a title", p.ID)
		}
		if f[2] != "" {
			d, err := strconv.Atoi(f[2])
			if err != nil || d <= 0 {
				return fmt.Errorf("package %s: discussion %q must be a discussion number or empty", p.ID, f[2])
			}
			p.Discussion = d
		}
		pkgs = append(pkgs, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return pkgs, nil
}

// LoadPackages reads the work-package list at path.
func LoadPackages(path string) ([]Package, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	pkgs, err := ParsePackages(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return pkgs, nil
}
