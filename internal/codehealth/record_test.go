package codehealth

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// recordHeader opens .amadan/code-health.tsv. The record is always written
// in one form (this header, then the lines sorted), so the gate can insist
// on it and two branches' edits merge line by line.
const recordHeader = `# The code-health ratchet's record (internal/codehealth; the Go code
# health plan, docs/superpowers/plans/2026-11-16-go-code-health.md, Part 2).
#
# Each line is metric, package, function, callee, count, tab-separated, and
# may end with a comment. A site is one offence's place: the package (its
# directory, "_test" added for an external test package), the enclosing
# function (for file-lines, the file) and what it calls. The count is how
# many the site may have: calls, or for func-lines and file-lines code lines
# (blank and comment-only lines not counted). release-importers is one total.
#
# The scan covers this module and launchctx with type information, for
# linux/amd64 and linux/arm64, each with no tags and with the gate's
# (rootrunner and the cutover witnesses'). A site seen in several counts
# once. Functions include function literals: a literal assigned to a
# variable is named by it ("run", "F.helper"), any other by its place
# ("F.func1"). Generated files, testdata and files built only for other
# systems are not scanned; make code-health lists them, with every count and
# the line metrics' physical lengths.
#
# - The gate (make code-health, CI's 60-code-health step) fails when the
#   code has more at a site than its line allows, or an offence at a site
#   with no line. Fewer is fine: the gate prints it, and the record can be
#   lowered.
# - make code-health-record lowers lines to what the code has and drops the
#   sites that are gone. It never adds a line or raises one.
# - A site that moved (a rename, or a move to another package) keeps its
#   allowance with make code-health-record MOVE='<old>:<new>', each side
#   "package function callee"; ";" separates several. The new line says
#   "# moved-from: <old>", and its count plus what is left at the old site
#   can never exceed the old allowance.
# - Anything else that adds or raises a line is a hand edit ending in
#   "# raised: <reason>". CI's 61-code-health-record step compares this file
#   with the merge base's copy and fails on an added or raised line without
#   a new "# raised:" or a valid "# moved-from:".
#
# The metrics:
`

// recordPath is the record, from this package's directory.
const recordPath = "../../.amadan/code-health.tsv"

// A recordLine is one line of the record.
type recordLine struct {
	key     siteKey
	count   int
	comment string // "", "# raised: ..." or "# moved-from: ..."
}

func (l recordLine) raised() bool { return strings.HasPrefix(l.comment, "# raised: ") }

// movedFrom returns the site a "# moved-from:" comment names.
func (l recordLine) movedFrom() (siteKey, bool) {
	rest, ok := strings.CutPrefix(l.comment, "# moved-from: ")
	if !ok {
		return siteKey{}, false
	}
	k, err := parseSite(l.key.metric, rest)
	return k, err == nil
}

// parseSite reads "package function callee".
func parseSite(metric, s string) (siteKey, error) {
	f := strings.Fields(s)
	if len(f) != 3 {
		return siteKey{}, fmt.Errorf("%q is not \"package function callee\"", s)
	}
	return siteKey{metric, f[0], f[1], f[2]}, nil
}

type record map[siteKey]recordLine

func parseRecord(data []byte) (record, error) {
	rec := record{}
	for i, raw := range strings.Split(string(data), "\n") {
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		f := strings.Split(raw, "\t")
		if len(f) < 5 || len(f) > 6 {
			return nil, fmt.Errorf("line %d: want 5 tab-separated fields and an optional comment, got %d", i+1, len(f))
		}
		m, ok := metricNamed(f[0])
		if !ok {
			return nil, fmt.Errorf("line %d: no metric %q", i+1, f[0])
		}
		n, err := strconv.Atoi(f[4])
		if err != nil || n < 1 {
			return nil, fmt.Errorf("line %d: count %q is not a whole number above 0", i+1, f[4])
		}
		l := recordLine{key: siteKey{f[0], f[1], f[2], f[3]}, count: n}
		if len(f) == 6 {
			l.comment = f[5]
			_, moved := l.movedFrom()
			if !(l.raised() && len(strings.TrimSpace(strings.TrimPrefix(l.comment, "# raised: "))) > 0) && !moved {
				return nil, fmt.Errorf("line %d: a comment is \"# raised: <reason>\" or \"# moved-from: <package function callee>\", not %q", i+1, l.comment)
			}
			if moved && m.total {
				return nil, fmt.Errorf("line %d: %s is a total; a total cannot be moved", i+1, m.name)
			}
		}
		if _, dup := rec[l.key]; dup {
			return nil, fmt.Errorf("line %d: %s %s is listed twice", i+1, l.key.metric, l.key)
		}
		rec[l.key] = l
	}
	return rec, nil
}

// metricIndex orders metrics as the metrics table does.
func metricIndex(name string) int {
	return slices.IndexFunc(metrics, func(m metric) bool { return m.name == name })
}

func (rec record) sorted() []recordLine {
	var lines []recordLine
	for _, l := range rec {
		lines = append(lines, l)
	}
	slices.SortFunc(lines, func(a, b recordLine) int {
		return cmp.Or(cmp.Compare(metricIndex(a.key.metric), metricIndex(b.key.metric)),
			cmp.Compare(a.key.pkg, b.key.pkg), cmp.Compare(a.key.fn, b.key.fn), cmp.Compare(a.key.callee, b.key.callee))
	})
	return lines
}

// format writes the record in its one form.
func (rec record) format() []byte {
	var b bytes.Buffer
	b.WriteString(recordHeader)
	for _, m := range metrics {
		fmt.Fprintf(&b, "#   %-17s  %s\n", m.name, m.what)
	}
	b.WriteString("#\n# metric\tpackage\tfunction\tcallee\tcount\n")
	for _, l := range rec.sorted() {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d", l.key.metric, l.key.pkg, l.key.fn, l.key.callee, l.count)
		if l.comment != "" {
			b.WriteString("\t" + l.comment)
		}
		b.WriteString("\n")
	}
	return b.Bytes()
}

// A difference is a site whose count in the code is not its record's.
type difference struct {
	key           siteKey
	code, allowed int
}

func (d difference) String() string {
	return fmt.Sprintf("%s %s: %d in the code, the record allows %d", d.key.metric, d.key, d.code, d.allowed)
}

// compare sets the code's counts against the record: over is every site
// above its line (or with none), under every line above the code.
func compare(rec record, counts map[siteKey]int) (over, under []difference) {
	for k, n := range counts {
		if allowed := rec[k].count; n > allowed {
			over = append(over, difference{k, n, allowed})
		}
	}
	for k, l := range rec {
		if n := counts[k]; n < l.count {
			under = append(under, difference{k, n, l.count})
		}
	}
	order := func(a, b difference) int {
		return cmp.Or(cmp.Compare(metricIndex(a.key.metric), metricIndex(b.key.metric)), cmp.Compare(a.key.String(), b.key.String()))
	}
	slices.SortFunc(over, order)
	slices.SortFunc(under, order)
	return over, under
}

// A move is one MOVE pair.
type move struct{ old, new string }

func parseMoves(s string) ([]move, error) {
	var out []move
	for _, pair := range strings.Split(s, ";") {
		if strings.TrimSpace(pair) == "" {
			continue
		}
		old, new, ok := strings.Cut(pair, ":")
		if !ok || strings.Contains(new, ":") {
			return nil, fmt.Errorf("MOVE pair %q is not <old>:<new>", pair)
		}
		out = append(out, move{strings.TrimSpace(old), strings.TrimSpace(new)})
	}
	return out, nil
}

// lower is make code-health-record: it applies the moves, lowers every
// line to the code's count, and drops sites that are gone. It refuses,
// changing nothing, when the result would still leave the code above the
// record anywhere, since it can never add or raise a line itself.
func lower(rec record, counts map[siteKey]int, moves []move) (record, error) {
	out := record{}
	for k, l := range rec {
		out[k] = l
	}
	// transfers holds each old site's moved lines. Old sites are looked up
	// in the record as it was, so a move cannot start from a line another
	// pair just wrote.
	transfers := map[siteKey][]recordLine{}
	for _, mv := range moves {
		var old recordLine
		found := false
		for k, l := range rec {
			if k.String() == strings.Join(strings.Fields(mv.old), " ") {
				old, found = l, true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("MOVE: the record has no site %q", mv.old)
		}
		newKey, err := parseSite(old.key.metric, mv.new)
		if err != nil {
			return nil, fmt.Errorf("MOVE: %v", err)
		}
		if m, _ := metricNamed(old.key.metric); m.total {
			return nil, fmt.Errorf("MOVE: %s is a total; a total cannot be moved", m.name)
		}
		if _, exists := out[newKey]; exists {
			return nil, fmt.Errorf("MOVE: %s already has a line; a move goes to a site with none", newKey)
		}
		moved := counts[newKey]
		if moved == 0 {
			return nil, fmt.Errorf("MOVE: the code has no %s offence at %s", old.key.metric, newKey)
		}
		out[newKey] = recordLine{key: newKey, count: moved, comment: "# moved-from: " + old.key.String()}
		transfers[old.key] = append(transfers[old.key], out[newKey])
	}
	// Every pair from one site together, with what the old site keeps.
	for _, old := range sortedSites(transfers) {
		if err := conserved(old, rec[old].count, counts[old], transfers[old]); err != nil {
			return nil, fmt.Errorf("MOVE: %v", err)
		}
	}
	for k, l := range out {
		if n := counts[k]; n < l.count {
			if n == 0 {
				delete(out, k)
				continue
			}
			l.count = n
			out[k] = l
		}
	}
	if over, _ := compare(out, counts); len(over) > 0 {
		var b strings.Builder
		b.WriteString("the code is above the record, which this command never raises; nothing was written:\n")
		for _, d := range over {
			fmt.Fprintf(&b, "  %s\n", d)
		}
		var gone []string
		for _, l := range rec.sorted() {
			if counts[l.key] == 0 && !l.key.isTotal() {
				gone = append(gone, fmt.Sprintf("  %s %s (%d)", l.key.metric, l.key, l.count))
			}
		}
		if len(gone) > 0 {
			b.WriteString("sites the record allows that the code no longer has, if one of those moved:\n")
			b.WriteString(strings.Join(gone, "\n") + "\n")
			b.WriteString("  make code-health-record MOVE='<old package function callee>:<new package function callee>'\n")
		}
		b.WriteString("a deliberate raise is a hand edit ending in \"# raised: <reason>\"")
		return nil, fmt.Errorf("%s", b.String())
	}
	return out, nil
}

func (k siteKey) isTotal() bool {
	m, _ := metricNamed(k.metric)
	return m.total
}

// checkAgainstBase is the CI step's rule: every line of head that is new
// or higher than in base needs a new "# raised:" comment or a valid
// "# moved-from:" transfer. A transfer is valid when the site it names has
// a line in base, the moved line is new, and what the old site keeps plus
// every line moved from it in this change is no more than its base
// allowance. It returns what fails, and notes on what was accepted.
func checkAgainstBase(base, head record) (problems, notes []string) {
	transfers := map[siteKey][]recordLine{}
	for _, h := range head.sorted() {
		b, inBase := base[h.key]
		if inBase && h.count <= b.count {
			continue
		}
		what := fmt.Sprintf("%s %s: %d", h.key.metric, h.key, h.count)
		if inBase {
			what += fmt.Sprintf(", up from %d", b.count)
		} else {
			what += ", a new line"
		}
		newComment := !inBase || h.comment != b.comment
		switch old, moved := h.movedFrom(); {
		case h.raised() && newComment:
			notes = append(notes, what+": "+h.comment)
		case moved && !inBase:
			transfers[old] = append(transfers[old], h)
		case h.raised() || moved:
			problems = append(problems, what+": its comment is the merge base's; a raise needs a new \"# raised: <reason>\"")
		default:
			problems = append(problems, what+": needs \"# raised: <reason>\" or a moved-from transfer")
		}
	}
	for _, old := range sortedSites(transfers) {
		lines := transfers[old]
		b, ok := base[old]
		if !ok {
			for _, l := range lines {
				problems = append(problems, fmt.Sprintf("%s %s: moved from %s, which has no line at the merge base", l.key.metric, l.key, old))
			}
			continue
		}
		if err := conserved(old, b.count, head[old].count, lines); err != nil {
			problems = append(problems, err.Error()+" (the merge base's allowance)")
			continue
		}
		notes = append(notes, fmt.Sprintf("%s %s moved to %s (allowed %d at the merge base)", old.metric, old, lineNames(lines), b.count))
	}
	return problems, notes
}

// conserved is the transfer rule, the one place it lives, for both
// make code-health-record and the CI step: what the old site keeps plus
// every line moved from it may not exceed what it was allowed. Pairs are
// judged together, so two moves cannot each spend the same allowance.
func conserved(old siteKey, allowed, kept int, moved []recordLine) error {
	total := kept
	for _, l := range moved {
		total += l.count
	}
	if total > allowed {
		return fmt.Errorf("%s %s: allowed %d, but it keeps %d and %s took %d between them; a move never raises",
			old.metric, old, allowed, kept, lineNames(moved), total-kept)
	}
	return nil
}

func lineNames(lines []recordLine) string {
	var names []string
	for _, l := range lines {
		names = append(names, fmt.Sprintf("%s (%d)", l.key, l.count))
	}
	return strings.Join(names, ", ")
}

func sortedSites(m map[siteKey][]recordLine) []siteKey {
	return slices.SortedFunc(maps.Keys(m), func(a, b siteKey) int { return cmp.Compare(a.String(), b.String()) })
}
