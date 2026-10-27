package console

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// perfRecord is one line of testdata/perf-budgets.txt. Kind is "over", "skip",
// "deferred" or "calls"; Calls is set only for "calls". Line is the 1-based
// line in the file, for messages.
type perfRecord struct {
	Screen, Kind, Reason string
	Calls, Line          int
}

// parsePerfBudgets reads the budgets file: one record per line, blank lines
// ignored, and # starts a comment that runs to the end of the line (so a
// reason cannot contain #). A record is
//
//	<screen> over|skip|deferred: <reason>
//	<screen> calls <n>: <reason>
//
// where <screen> is a registered pattern verbatim, "METHOD /path" with an
// upper-case method or a bare "/path" for a method-less registration. Every
// bad line is reported, in one error, with its line number.
func parsePerfBudgets(r io.Reader) (map[string]perfRecord, error) {
	out := map[string]perfRecord{}
	var errs []error
	bad := func(n int, format string, a ...any) {
		errs = append(errs, fmt.Errorf("line %d: %s", n, fmt.Sprintf(format, a...)))
	}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		screen, rest, ok := perfSplitScreen(line)
		if !ok {
			switch f := strings.Fields(line)[0]; {
			case strings.HasPrefix(f, "/"):
				bad(n, "no kind after the screen %q (want over:, calls <n>:, deferred: or skip:)", f)
			case f != strings.ToUpper(f):
				bad(n, "the method in %q must be upper-case", f)
			default:
				bad(n, "want a screen (METHOD /path or /path), got %q", f)
			}
			continue
		}
		head, reason, found := strings.Cut(rest, ":")
		if !found {
			bad(n, "%s: want over:, calls <n>:, deferred: or skip: and a reason", screen)
			continue
		}
		reason = strings.TrimSpace(reason)
		rec := perfRecord{Screen: screen, Reason: reason, Line: n}
		kind := strings.Fields(head)
		switch {
		case len(kind) == 1 && (kind[0] == "over" || kind[0] == "skip" || kind[0] == "deferred"):
			rec.Kind = kind[0]
		case len(kind) >= 1 && kind[0] == "calls":
			if len(kind) != 2 {
				bad(n, "%s: calls wants a count, as in \"calls 2: reason\"", screen)
				continue
			}
			c, err := strconv.Atoi(kind[1])
			if err != nil || c < 1 {
				bad(n, "%s: calls wants a whole number of at least 1, got %q", screen, kind[1])
				continue
			}
			rec.Kind, rec.Calls = "calls", c
		default:
			bad(n, "%s: unknown kind %q (want over, calls <n>, deferred or skip)", screen, strings.TrimSpace(head))
			continue
		}
		if reason == "" {
			bad(n, "%s: %s needs a reason after the colon", screen, rec.Kind)
			continue
		}
		if prev, dup := out[screen]; dup {
			bad(n, "duplicate screen %q (first on line %d)", screen, prev.Line)
			continue
		}
		out[screen] = rec
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// perfSplitScreen cuts a trimmed line into its screen and the text after it.
// ok is false when the line does not begin with an upper-case method and a
// path, or a bare path, followed by something.
func perfSplitScreen(line string) (screen, rest string, ok bool) {
	f := strings.Fields(line)
	if strings.HasPrefix(f[0], "/") {
		rest = strings.TrimSpace(strings.TrimPrefix(line, f[0]))
		return f[0], rest, rest != ""
	}
	if len(f) < 2 || !strings.HasPrefix(f[1], "/") || f[0] != strings.ToUpper(f[0]) {
		return "", "", false
	}
	rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, f[0])), f[1]))
	return f[0] + " " + f[1], rest, rest != ""
}

// loadPerfBudgets reads testdata/perf-budgets.txt.
func loadPerfBudgets(t testing.TB) map[string]perfRecord {
	t.Helper()
	f, err := os.Open("testdata/perf-budgets.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := parsePerfBudgets(f)
	if err != nil {
		t.Fatalf("testdata/perf-budgets.txt:\n%v", err)
	}
	return recs
}

// perfCLIScreens are the CLI JSON doors the walk requests, with the CLI's
// bearer token: the ones flagship's speed table put among the slowest
// GETs (console-perf-hot-routes). Every other door under /api/ is left out.
var perfCLIScreens = map[string]bool{
	"GET /api/cli/apps/{account}/{app}/instances": true,
	"GET /api/cli/system/status":                  true,
}

// perfInventory is the screens the walk can request: every registered route
// that answers GET (pattern "GET /x" or method-less "/x"), minus the CLI JSON
// doors under /api/ other than perfCLIScreens, and /healthz. Sorted.
func perfInventory(entries []claimEntry) []string {
	var out []string
	for _, e := range entries {
		if e.Kind != "route" || !(strings.HasPrefix(e.Pattern, "GET ") || strings.HasPrefix(e.Pattern, "/")) {
			continue
		}
		path, _ := perfScreenPath(e.Pattern)
		if (path == "/api" || strings.HasPrefix(path, "/api/")) && !perfCLIScreens[e.Pattern] || path == "/healthz" {
			continue
		}
		out = append(out, e.Pattern)
	}
	slices.Sort(out)
	return out
}

// perfScreenPath is a screen's path: the method stripped and a trailing {$}
// removed. hasParams is true when a {wildcard} remains.
func perfScreenPath(screen string) (path string, hasParams bool) {
	path = screen
	if i := strings.Index(path, " "); i >= 0 {
		path = path[i+1:]
	}
	path = strings.TrimSuffix(path, "{$}")
	return path, strings.Contains(path, "{")
}

func TestParsePerfBudgets(t *testing.T) {
	src := `# a comment, then a blank line

GET /a/{sqid}/apps/{app} calls 2: reads the edges file   # trailing comment
GET /slow over: known slow today
GET /part deferred: a deferred-part endpoint
POST /door skip: answers GET with the gate's 404
/fleet/architecture skip: x
`
	got, err := parsePerfBudgets(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]perfRecord{
		"GET /a/{sqid}/apps/{app}": {Screen: "GET /a/{sqid}/apps/{app}", Kind: "calls", Calls: 2, Reason: "reads the edges file", Line: 3},
		"GET /slow":                {Screen: "GET /slow", Kind: "over", Reason: "known slow today", Line: 4},
		"GET /part":                {Screen: "GET /part", Kind: "deferred", Reason: "a deferred-part endpoint", Line: 5},
		"POST /door":               {Screen: "POST /door", Kind: "skip", Reason: "answers GET with the gate's 404", Line: 6},
		"/fleet/architecture":      {Screen: "/fleet/architecture", Kind: "skip", Reason: "x", Line: 7},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d records, want %d: %+v", len(got), len(want), got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %+v, want %+v", k, got[k], w)
		}
	}
}

func TestParsePerfBudgetsRefuses(t *testing.T) {
	src := `# header
GET /a over:
GET /b slow: x
GET /c calls 0: x
GET /d calls two: x
GET /e over: first
GET /e skip: second
get /f over: x
GET /g
/h
GET /i calls: x
GET /j over: # explanation only
GET /k over:#
`
	_, err := parsePerfBudgets(strings.NewReader(src))
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	for _, line := range []string{"line 2", "line 3", "line 4", "line 5", "line 7", "line 8", "line 9", "line 10", "line 11", "line 12", "line 13"} {
		if !strings.Contains(msg, line+":") {
			t.Errorf("error does not name %s:\n%s", line, msg)
		}
	}
	if strings.Contains(msg, "line 6:") {
		t.Errorf("the first of a duplicate pair is not at fault:\n%s", msg)
	}
	for _, frag := range []string{"reason", "unknown kind", "calls", "duplicate", "upper-case"} {
		if !strings.Contains(msg, frag) {
			t.Errorf("error does not mention %q:\n%s", frag, msg)
		}
	}
}

func TestPerfInventoryIncludesMethodlessScreens(t *testing.T) {
	got := perfInventory([]claimEntry{
		{Kind: "route", Pattern: "GET /a"},
		{Kind: "route", Pattern: "/fleet/architecture"},
		{Kind: "route", Pattern: "POST /b"},
		{Kind: "route", Pattern: "/api/economics/bill"},
		{Kind: "route", Pattern: "GET /api/cli/x"},
		{Kind: "route", Pattern: "GET /api/cli/system/status"},
		{Kind: "route", Pattern: "GET /healthz"},
		{Kind: "worker", Pattern: "StartX"},
	})
	want := []string{"/fleet/architecture", "GET /a", "GET /api/cli/system/status"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPerfInventoryOfTheRealConsole(t *testing.T) {
	fx := newConsoleFixture(t)
	inv := perfInventory(fx.srv.claimEntries.snapshot())
	have := map[string]bool{}
	for _, s := range inv {
		have[s] = true
		if strings.HasPrefix(s, "POST ") {
			t.Errorf("inventory holds %q", s)
		}
		if p, _ := perfScreenPath(s); (p == "/api" || strings.HasPrefix(p, "/api/")) && !perfCLIScreens[s] {
			t.Errorf("inventory holds %q", s)
		}
	}
	for _, want := range []string{
		"GET /a/{sqid}/apps/{app}",
		"GET /a/{sqid}/apps/{app}/settings/{section}",
		"/fleet/architecture",
		"GET /fleet/metrics",
		"GET /api/cli/apps/{account}/{app}/instances",
		"GET /api/cli/system/status",
	} {
		if !have[want] {
			t.Errorf("inventory lacks %q", want)
		}
	}
	if have["GET /healthz"] {
		t.Error("inventory holds GET /healthz")
	}
}

func TestPerfScreenPath(t *testing.T) {
	for _, c := range []struct {
		screen, path string
		params       bool
	}{
		{"GET /{$}", "/", false},
		{"GET /a/{sqid}/{$}", "/a/{sqid}/", true},
		{"/fleet/architecture", "/fleet/architecture", false},
	} {
		path, params := perfScreenPath(c.screen)
		if path != c.path || params != c.params {
			t.Errorf("%s: got %q, %v; want %q, %v", c.screen, path, params, c.path, c.params)
		}
	}
}

func TestPerfBudgetsFileParses(t *testing.T) {
	loadPerfBudgets(t)
}
