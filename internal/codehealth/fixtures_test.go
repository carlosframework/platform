package codehealth

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func scanFixture(t *testing.T, dir string, lim limits) *scanResult {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("testdata", dir))
	if err != nil {
		t.Fatal(err)
	}
	res, err := scanTree(tree{root: root, modules: []string{"."}, limits: lim})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// sameCounts fails with every difference between the scan and want.
func sameCounts(t *testing.T, got, want map[siteKey]int) {
	t.Helper()
	var diffs []string
	for k, n := range want {
		if got[k] != n {
			diffs = append(diffs, fmt.Sprintf("%s %s: got %d, want %d", k.metric, k, got[k], n))
		}
	}
	for k, n := range got {
		if _, ok := want[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s %s: got %d, want none", k.metric, k, n))
		}
	}
	slices.Sort(diffs)
	if len(diffs) > 0 {
		t.Errorf("the scan differs from the fixture's expectations:\n  %s", strings.Join(diffs, "\n  "))
	}
}

// TestScanFixture runs the scanner over testdata/fixture, which holds what
// each call metric counts and what it ignores; the comments there say
// which is which. Everything the scan finds must be listed here.
func TestScanFixture(t *testing.T) {
	res := scanFixture(t, "fixture", treeLimits)
	k := func(metric, pkg, fn, callee string) siteKey { return siteKey{metric, pkg, fn, callee} }
	want := map[siteKey]int{
		// Root-package production code only; an alias, a Logger method and
		// a seam's reference count; a string, a comment, another type's
		// Fatal, a test file, a generated file, a darwin file and another
		// package do not.
		k("fatal", ".", "package-level", "os.Exit"):      1,
		k("fatal", ".", "main", "log.Fatal"):             1,
		k("fatal", ".", "main", "log.Fatalf"):            1,
		k("fatal", ".", "main", "(*log.Logger).Fatalln"): 1,
		k("fatal", ".", "main", "os.Exit"):               1,
		k("fatal", ".", "run", "log.Fatal"):              2,
		// Files built only for one Linux architecture count on any machine:
		// both linux/amd64 and linux/arm64 are scanned (R1 P2 4).
		k("fatal", ".", "amd64Only", "log.Fatal"): 1,
		k("fatal", ".", "arm64Only", "log.Fatal"): 1,

		// Test files only, an alias included, an external test package
		// under its own name; production sleeps and a local sleep do not.
		k("sleep", ".", "TestSleeps", "time.Sleep"):        2,
		k("sleep", "._test", "TestExternal", "time.Sleep"): 1,

		// internal/host and below, production files, the !rootrunner file
		// and the rootrunner one both, host.go once though both
		// configurations read it; not internal/hostops, not tests.
		k("host-context", "internal/host", "Run", "context.Background"):     1,
		k("host-context", "internal/host", "todo", "context.TODO"):          1,
		k("host-context", "internal/host", "queue", "context.Background"):   1,
		k("host-context", "internal/host", "queue", "context.TODO"):         1,
		k("host-context", "internal/host/sub", "Run", "context.Background"): 1,
		// linux && arm64 && rootrunner: only one of the four configurations.
		k("host-context", "internal/host", "armProbe", "context.TODO"): 1,

		// The database classifier: database/sql's DB, Tx and Stmt, a
		// promoted *sql.DB method, console's sqlQueryer.QueryRow and
		// sqlHandle.Begin shapes, an interface{} spelling; none of the
		// context-taking calls, Ping, or another type's Exec and Query.
		k("db-no-context", "store", "Calls", "(*sql.DB).Query"):        1,
		k("db-no-context", "store", "Calls", "(*sql.DB).QueryRow"):     1,
		k("db-no-context", "store", "Calls", "(*sql.DB).Exec"):         2,
		k("db-no-context", "store", "Calls", "(*sql.DB).Prepare"):      1,
		k("db-no-context", "store", "Calls", "(*sql.DB).Begin"):        1,
		k("db-no-context", "store", "Calls", "(*sql.Tx).Exec"):         1,
		k("db-no-context", "store", "Calls", "(*sql.Tx).Prepare"):      1,
		k("db-no-context", "store", "Calls", "(*sql.Stmt).Exec"):       1,
		k("db-no-context", "store", "Calls", "(*sql.Stmt).QueryRow"):   1,
		k("db-no-context", "store", "Calls", "store.Queryer.QueryRow"): 1,
		k("db-no-context", "store", "Calls", "store.handle.Begin"):     1,
		k("db-no-context", "store", "Calls", "store.oldStyle.Exec"):    1,
		// An alias behind a pointer (*Row for *sql.Row) is the same
		// signature (R1 P2 2).
		k("db-no-context", "store", "Aliased", "store.aliasQueryer.QueryRow"): 1,
		// The same calls after a move to another package still count, the
		// alias from the old package included.
		k("db-no-context", "consoledb", "Get", "(*sql.DB).QueryRow"):            1,
		k("db-no-context", "consoledb", "Get", "consoledb.sqlQueryer.QueryRow"): 1,
		k("db-no-context", "consoledb", "Get", "store.Queryer.QueryRow"):        1,
		k("db-no-context", "consoledb", "Get", "consoledb.rowQueryer.QueryRow"): 1,

		// imp/a, imp/b (aliased, two files) and release's own subpackage;
		// not imp/c, which imports it only in a test.
		k("release-importers", "internal/release", "-", "-"): 3,
	}
	sameCounts(t, res.counts, want)
	if got := strings.Join(res.importers, " "); got != "imp/a imp/b internal/release/sub" {
		t.Errorf("importers %q", got)
	}
	// Exactly these are not scanned; every file some configuration builds
	// (queue_default.go, queue_rootrunner.go, main_amd64.go, main_arm64.go,
	// probe_arm64.go) is.
	want2 := map[string]string{
		"gen.go":         "generated",
		"main_darwin.go": "built only for other systems or tags",
	}
	if fmt.Sprint(res.skipped) != fmt.Sprint(want2) {
		t.Errorf("not scanned: %v, want %v", res.skipped, want2)
	}
}

// TestScanLines runs the line metrics over testdata/lines with a function
// limit of 5 code lines and a file limit of 25.
func TestScanLines(t *testing.T) {
	res := scanFixture(t, "lines", limits{fn: 5, file: 25})
	want := map[siteKey]int{
		{"func-lines", ".", "long", "-"}:      7,
		{"func-lines", ".", "raw", "-"}:       6,
		{"func-lines", ".", "(*T).Long", "-"}: 6,
		{"func-lines", ".", "G.Long", "-"}:    6,
		{"func-lines", ".", "TestLong", "-"}:  6,
		// Function literals are measured too (R1 P2 3): a package-level
		// function value by its variable, one inside a package-level
		// initializer and an unnamed callback by their ordinal, an assigned
		// one by its variable. short, 5 code lines among comments, is not.
		{"func-lines", ".", "run", "-"}:              6,
		{"func-lines", ".", "callbacks", "-"}:        15,
		{"func-lines", ".", "callbacks.func1", "-"}:  6,
		{"func-lines", ".", "callbacks.helper", "-"}: 6,
		{"func-lines", ".", "table.func1", "-"}:      6,
		// lines.go has 68 code lines; lines_test.go is short.
		{"file-lines", ".", "lines.go", "-"}: 68,
	}
	sameCounts(t, res.counts, want)
	// Physical length is reported beside code lines, never compared.
	for name, p := range map[string]int{"long": 7, "run": 8} {
		if got := res.physical[siteKey{"func-lines", ".", name, "-"}]; got != p {
			t.Errorf("%s's physical length %d, want %d", name, got, p)
		}
	}
	if p := res.physical[siteKey{"file-lines", ".", "lines.go", "-"}]; p <= 68 {
		t.Errorf("lines.go's physical length %d, want more than its 68 code lines", p)
	}
}

func TestCodeLines(t *testing.T) {
	src := "package p\n\n// c\nvar x = 1 // c\n/* a\nb */ var y = `r\ns`\n/* only */\n"
	got := codeLines([]byte(src))
	var lines []int
	for l := range got {
		lines = append(lines, l)
	}
	slices.Sort(lines)
	if fmt.Sprint(lines) != "[1 4 6 7]" {
		t.Errorf("code lines %v, want [1 4 6 7]", lines)
	}
}
