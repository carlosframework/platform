package parity

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// CLIEntry is one line of parity/cli.tsv, the command tree's projection
// (package main's TestCLIProjection writes it): one runnable command.
// Tool is "" and Flags and Enums are nil where the file has "-".
type CLIEntry struct {
	ID           string
	Audience     string
	Tool         string
	Flags, Enums []string
	Line         int
}

// The audiences a command declares. Customer commands count towards
// parity; the rest are outside it (spec D5).
const (
	AudienceCustomer = "customer"
	AudienceOperator = "operator"
	AudienceBoxLocal = "box-local"
	AudienceInternal = "internal"
)

const cliHeader = "id\taudience\teffect\tscope\ttool\tflags\tenums"

// cliFile is how problems against the projection name it.
const cliFile = "parity/cli.tsv"

// ParseCLI reads a command projection. Flags and enums are
// comma-separated; "-" means none.
func ParseCLI(r io.Reader) ([]CLIEntry, error) {
	var out []CLIEntry
	seen := map[string]int{}
	err := lines(r, cliHeader, func(n int, line string) error {
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			return fmt.Errorf("want 7 tab-separated columns (%s), got %d", strings.ReplaceAll(cliHeader, "\t", ", "), len(f))
		}
		e := CLIEntry{ID: f[0], Audience: f[1], Line: n}
		if msg := checkCLIMember(e.ID); msg != "" {
			return fmt.Errorf("id %q: %s", e.ID, msg)
		}
		if prev, ok := seen[e.ID]; ok {
			return fmt.Errorf("%s is already listed on line %d", e.ID, prev)
		}
		seen[e.ID] = n
		switch e.Audience {
		case AudienceCustomer, AudienceOperator, AudienceBoxLocal, AudienceInternal:
		default:
			return fmt.Errorf("%s: unknown audience %q", e.ID, e.Audience)
		}
		if f[4] != "-" {
			e.Tool = f[4]
		}
		e.Flags, e.Enums = cliList(f[5]), cliList(f[6])
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// cliList splits a flags or enums field; "-" is none.
func cliList(field string) []string {
	if field == "-" || field == "" {
		return nil
	}
	var out []string
	for _, s := range strings.Split(field, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// LoadCLI reads the command projection at path (parity/cli.tsv).
func LoadCLI(path string) ([]CLIEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	es, err := ParseCLI(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return es, nil
}

// entryProblem reports against the projection, not a row: RowID is empty
// and Line is the entry's line in parity/cli.tsv.
func entryProblem(e CLIEntry, format string, args ...any) Problem {
	return Problem{Line: e.Line, Msg: fmt.Sprintf(format, args...)}
}

// CheckCLIPaths is spec D2 and D3. Every non-internal command in entries
// is some row's CLI member; every row's CLI member is a command in
// entries (a __ member an internal one). A qualifier component starting
// with "-" names a flag the command declares, once it declares any.
func CheckCLIPaths(rows []Row, entries []CLIEntry) []Problem {
	var probs []Problem
	byID := map[string]CLIEntry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	named := map[string]bool{}
	for _, r := range rows {
		for _, m := range r.CLI {
			named[m.Text] = true
			e, ok := byID[m.Text]
			switch {
			case !ok && strings.HasPrefix(m.Text, "__"):
				probs = append(probs, rowProblem(r, "CLI member %q is not a plumbing word the binary runs (%s); remove it or fix the spelling", m.String(), cliFile))
				continue
			case !ok:
				probs = append(probs, rowProblem(r, "CLI member %q is not a command the binary runs (%s); name a command as the tree has it, with any mode or argument in a [qualifier]", m.String(), cliFile))
				continue
			case strings.HasPrefix(m.Text, "__") && e.Audience != AudienceInternal:
				probs = append(probs, rowProblem(r, "CLI member %q starts with __ but is not an internal command in %s", m.String(), cliFile))
			}
			for _, flag := range undeclaredFlags(m.Qualifier, e.Flags) {
				probs = append(probs, rowProblem(r, "CLI member %q: %s does not declare the flag %s; name a declared flag or drop it from the qualifier", m.String(), e.ID, flag))
			}
		}
	}
	for _, e := range entries {
		if e.Audience == AudienceInternal || named[e.ID] {
			continue
		}
		probs = append(probs, entryProblem(e, "the binary runs `%s` (%s) but no row in parity/parity.tsv names it: add it to a row, or add a row", e.ID, e.Audience))
	}
	return probs
}

// undeclaredFlags returns the components of qual that look like flags
// (start with "-") and are not in declared. With no declared flags the
// command has no argument model yet and nothing is checked.
func undeclaredFlags(qual string, declared []string) []string {
	if qual == "" || len(declared) == 0 {
		return nil
	}
	have := map[string]bool{}
	for _, f := range declared {
		have[strings.TrimLeft(f, "-")] = true
	}
	var out []string
	for _, c := range strings.Split(qual, ",") {
		c = strings.TrimSpace(c)
		if strings.HasPrefix(c, "-") && !have[strings.TrimLeft(c, "-")] {
			out = append(out, c)
		}
	}
	return out
}

// CheckCLIAudience is spec D5: a customer command is in at least one row
// with a customer status; an operator, box-local or internal command is
// only in rows with outside statuses (which one is the row's call).
func CheckCLIAudience(rows []Row, entries []CLIEntry) []Problem {
	var probs []Problem
	byID := map[string]CLIEntry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	inCustomer := map[string]bool{}
	for _, r := range rows {
		for _, m := range r.CLI {
			e, ok := byID[m.Text]
			if !ok {
				continue // CheckCLIPaths reports it
			}
			if r.Status.Customer() {
				inCustomer[e.ID] = true
				if e.Audience != AudienceCustomer {
					probs = append(probs, rowProblem(r, "CLI member %q has audience %s, so it cannot be in a %s row; move it to a row with an outside status (operator, box-local, internal)", m.String(), e.Audience, r.Status))
				}
			}
		}
	}
	for _, e := range entries {
		if e.Audience == AudienceCustomer && !inCustomer[e.ID] {
			probs = append(probs, entryProblem(e, "`%s` is a customer command but no row with a customer status (both, partial, gap, cli-only) names it", e.ID))
		}
	}
	return probs
}

// MCPColumn returns what row r's mcp column must hold: the tool names of
// its CLI members' commands, in member order, each once, joined by
// commas; "" when none has a tool.
func MCPColumn(r Row, entries []CLIEntry) string {
	tool := map[string]string{}
	for _, e := range entries {
		tool[e.ID] = e.Tool
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range r.CLI {
		if t := tool[m.Text]; t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

// CheckMCPColumn is spec D4: every row's mcp column equals MCPColumn.
func CheckMCPColumn(rows []Row, entries []CLIEntry) []Problem {
	var probs []Problem
	for _, r := range rows {
		if want := MCPColumn(r, entries); r.MCP != want {
			probs = append(probs, rowProblem(r, "mcp column is %q, want %q (the tools of its CLI members in %s)", r.MCP, want, cliFile))
		}
	}
	return probs
}

func rowProblem(r Row, format string, args ...any) Problem {
	return Problem{Line: r.Line, RowID: r.ID, Msg: fmt.Sprintf(format, args...)}
}
