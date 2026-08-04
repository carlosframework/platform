package leakscan

import (
	"os/exec"
	"strings"
	"testing"
)

// The verifier's whole value is being DIFFERENT from the redactor. Eleven's
// verifier reused its redactor's RULES table and its own comments record what
// followed: a personal string leaked three times, because a verifier built from
// the rule cannot catch what the rule missed.
//
// So the independence is enforced over the real build graph rather than
// asserted in a comment a future refactor will not read. Tests are included in
// the graph too: a shared rules table would arrive in a test helper just as
// easily as in production code, and a fixture that reached across is the first
// step to a helper that did.
const (
	modPath          = "github.com/carlosframework/platform"
	leakscanPkg      = modPath + "/internal/ledger/prompts/leakscan"
	redactPkg        = modPath + "/internal/ledger/prompts/redact"
	independenceHint = "leakscan may not import redact — a verifier built from the redactor's rules cannot catch what the rules miss; see this package's doc comment"
)

// deps lists a package's transitive build dependencies. `go list -deps -test`
// annotates some rows with the test binary they belong to ("pkg [pkg.test]"),
// so only the first field of each line is the package path.
func deps(t *testing.T, pkg string, withTests bool) []string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain on PATH; the import-graph proof cannot run here")
	}
	args := []string{"list", "-deps"}
	if withTests {
		args = append(args, "-test")
	}
	out, err := exec.Command("go", append(args, pkg)...).CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(append(args, pkg), " "), err, out)
	}
	var pkgs []string
	for _, ln := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(ln); len(f) > 0 {
			pkgs = append(pkgs, f[0])
		}
	}
	return pkgs
}

func TestLeakscanDoesNotImportRedact(t *testing.T) {
	// Without this, a renamed or typo'd redactPkg would make the whole test
	// vacuously green — the most likely way this proof gets defanged.
	if out, err := exec.Command("go", "list", redactPkg).CombinedOutput(); err != nil {
		t.Fatalf("go list %s: %v\n%s — the forbidden package must exist for this test to mean anything", redactPkg, err, out)
	}

	for _, withTests := range []bool{false, true} {
		got := deps(t, leakscanPkg, withTests)
		var self bool
		for _, d := range got {
			if d == leakscanPkg {
				self = true
			}
			if d == redactPkg {
				t.Fatalf("%s depends on %s (tests included: %v) — %s", leakscanPkg, redactPkg, withTests, independenceHint)
			}
		}
		if !self {
			t.Fatalf("go list -deps %s did not list the package itself: %q", leakscanPkg, got)
		}
	}
}

// The scanner must also stay free of the OTHER prompts packages that could
// smuggle the redactor in transitively. It is a leaf on purpose: config comes
// in as plain strings, so nothing about how the corpus was produced can reach
// the thing that judges it.
func TestLeakscanImportsNothingFromTheBuildSide(t *testing.T) {
	forbidden := []string{
		modPath + "/internal/ledger/prompts",
		modPath + "/internal/ledger/prompts/control",
		modPath + "/internal/ledger/prompts/store",
		modPath + "/internal/ledger/prompts/summarise",
	}
	got := deps(t, leakscanPkg, true)
	for _, d := range got {
		for _, f := range forbidden {
			if d == f {
				t.Fatalf("%s depends on %s — %s", leakscanPkg, f, independenceHint)
			}
		}
	}
}
