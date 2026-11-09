package parity

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Problem is one broken rule, reported against the row to fix.
type Problem struct {
	Line       int
	RowID, Msg string
}

// String names the file, line and row, then says what to fix. A problem
// with no row is against the command projection, parity/cli.tsv.
func (p Problem) String() string {
	if p.RowID == "" {
		return fmt.Sprintf("%s:%d: %s", cliFile, p.Line, p.Msg)
	}
	return fmt.Sprintf("parity/parity.tsv:%d: row %s: %s", p.Line, p.RowID, p.Msg)
}

var (
	cliWordRE     = regexp.MustCompile(`^(__)?[a-z0-9][a-z0-9-]*$`)
	consoleMethod = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}
)

// Check applies the table's structural rules (spec C1 to C4): unique ids,
// no member twice in a row, member shapes, what each status requires,
// shared members qualified, and gap packages that exist in pkgs. It
// returns the problems in line order; none means the table is sound.
func Check(rows []Row, pkgs []Package) []Problem {
	var probs []Problem
	add := func(r Row, format string, args ...any) {
		probs = append(probs, Problem{Line: r.Line, RowID: r.ID, Msg: fmt.Sprintf(format, args...)})
	}

	known := map[string]bool{}
	for _, p := range pkgs {
		known[p.ID] = true
	}

	firstID := map[string]int{}
	for _, r := range rows {
		if prev, ok := firstID[r.ID]; ok {
			add(r, "duplicate row id; line %d already uses it, so give this row its own id", prev)
		} else {
			firstID[r.ID] = r.Line
		}
		checkMembers(r, "CLI", r.CLI, checkCLIMember, add)
		checkMembers(r, "console", r.Console, checkConsoleMember, add)
		checkStatus(r, known, add)
	}

	checkShared(rows, "CLI", func(r Row) []Member { return r.CLI }, false, add)
	checkShared(rows, "console", func(r Row) []Member { return r.Console }, true, add)

	sort.SliceStable(probs, func(i, j int) bool { return probs[i].Line < probs[j].Line })
	return probs
}

// checkMembers reports members listed twice in one row and members whose
// text has the wrong shape for its side.
func checkMembers(r Row, side string, ms []Member, shape func(string) string, add func(Row, string, ...any)) {
	seen := map[string]bool{}
	for _, m := range ms {
		s := m.String()
		if seen[s] {
			add(r, "lists %s member %q twice; remove one", side, s)
		}
		seen[s] = true
		if msg := shape(m.Text); msg != "" {
			add(r, "%s member %q: %s", side, s, msg)
		}
	}
}

// checkCLIMember returns what is wrong with a CLI member's text, or "".
func checkCLIMember(text string) string {
	for _, w := range strings.Split(text, " ") {
		if !cliWordRE.MatchString(w) {
			return fmt.Sprintf("word %q is not a command word; write the command path as typed, lower-case words and hyphens separated by single spaces, flags in a [qualifier]", w)
		}
	}
	return ""
}

// checkConsoleMember returns what is wrong with a console member's text,
// or "". The text is a route pattern as registered: "/path" or
// "METHOD /path".
func checkConsoleMember(text string) string {
	path := text
	if method, rest, ok := strings.Cut(text, " "); ok {
		if !consoleMethod[method] {
			return fmt.Sprintf("method %q is not one of GET, HEAD, POST, PUT, PATCH, DELETE; write the pattern as registered, \"METHOD /path\" or \"/path\"", method)
		}
		path = rest
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t") {
		return "write the pattern as registered, \"METHOD /path\" or \"/path\""
	}
	return ""
}

// checkStatus applies what the row's status requires of its sides,
// package and note.
func checkStatus(r Row, known map[string]bool, add func(Row, string, ...any)) {
	cli, console := len(r.CLI) > 0, len(r.Console) > 0
	if !cli && !console {
		add(r, "row has no CLI or console members; add at least one")
	}
	if !r.Status.known() {
		var all []string
		for _, s := range append(append([]Status{}, customerStatuses...), outsideStatuses...) {
			all = append(all, string(s))
		}
		add(r, "unknown status %q; use one of %s", r.Status, strings.Join(all, ", "))
		return
	}
	if r.Status != StatusGap && r.Package != "" {
		add(r, "package %q is set but status is %s; only gap rows name a work package, so clear the package column", r.Package, r.Status)
	}
	needNote := func(what string) {
		if strings.TrimSpace(r.Note) == "" {
			add(r, "status %s needs a note saying %s", r.Status, what)
		}
	}
	switch r.Status {
	case StatusBoth, StatusPartial:
		if !cli {
			add(r, "status %s needs at least one CLI member", r.Status)
		}
		if !console {
			add(r, "status %s needs at least one console member", r.Status)
		}
		if r.Status == StatusPartial {
			needNote("what is missing")
		}
	case StatusGap:
		if cli == console {
			add(r, "status gap lists members on exactly one side, the side that has the capability")
		}
		switch {
		case r.Package == "":
			add(r, "status gap needs the work package that closes it in the package column")
		case !known[r.Package]:
			add(r, "package %q is not in parity/packages.tsv; use a listed package id or add the package", r.Package)
		}
	case StatusCLIOnly:
		if console {
			add(r, "status cli-only cannot list a console member; use both, partial or gap instead")
		}
		needNote("why the console does not offer it")
	case StatusConsoleOnly:
		if cli {
			add(r, "status console-only cannot list a CLI member; use both, partial or gap instead")
		}
		needNote("why the CLI does not offer it")
	default:
		needNote("why it is outside customer parity")
	}
}

// checkShared applies spec C2 to one side: a member text used more than
// once carries a qualifier every time, and its qualifiers are pairwise
// distinct. With unqualifiedOK (console routes), unqualified sharing is
// allowed and only equal qualifiers are reported.
func checkShared(rows []Row, side string, members func(Row) []Member, unqualifiedOK bool, add func(Row, string, ...any)) {
	type use struct {
		row  Row
		qual string
	}
	uses := map[string][]use{}
	var order []string
	for _, r := range rows {
		for _, m := range members(r) {
			if _, ok := uses[m.Text]; !ok {
				order = append(order, m.Text)
			}
			uses[m.Text] = append(uses[m.Text], use{r, m.Qualifier})
		}
	}
	for _, text := range order {
		us := uses[text]
		if len(us) < 2 {
			continue
		}
		// other returns a use of text in a different row from u, if any.
		other := func(u use) (use, bool) {
			for _, o := range us {
				if o.row.Line != u.row.Line {
					return o, true
				}
			}
			return use{}, false
		}
		firstQual := map[string]int{}
		for i, u := range us {
			if u.qual == "" {
				if o, ok := other(u); ok && !unqualifiedOK {
					add(u.row, "%s member %q is also listed in row %s (line %d); a member in more than one row needs a [qualifier] in every row naming the part this row covers", side, text, o.row.ID, o.row.Line)
				}
				continue
			}
			if j, ok := firstQual[u.qual]; ok {
				if us[j].row.Line == u.row.Line {
					continue // reported as a duplicate member in the row
				}
				add(u.row, "%s member %q repeats the qualifier of row %s (line %d); make the qualifiers of one member distinct", side, Member{text, u.qual}.String(), us[j].row.ID, us[j].row.Line)
				continue
			}
			firstQual[u.qual] = i
		}
	}
}
