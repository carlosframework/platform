package transcript

import (
	"os/exec"
	"strings"
	"testing"
)

// There are two transcript parsers in this repo and they never merge.
// carbon's record struct has no field for content and cannot acquire one;
// this package's line struct reads content on purpose. The reason is not
// tidiness: carbon's inability to see a prompt is a PROOF that a public
// carbon row cannot carry one, and that proof survives only while the struct
// has nowhere to put one. A shared "transcript reader" — even one imported in
// only one direction, for only a constant — would begin deleting it.
//
// So the separation is enforced mechanically, over the real build graph,
// rather than asserted in a comment that a future refactor will not read.
const (
	modPath        = "github.com/carlosframework/platform"
	transcriptPkg  = modPath + "/internal/ledger/prompts/transcript"
	carbonPkg      = modPath + "/internal/ledger/carbon"
	separationHint = "the two transcript parsers must stay separate — see this package's doc comment"
)

// deps lists a package's transitive build dependencies. withTests adds the
// test files' own imports, because a shared reader would arrive in a test
// fixture just as easily as in production code — and a fixture that reached
// across would be the first step to a helper that did.
//
// `go list -deps -test` annotates some rows with the test binary they belong
// to ("pkg [pkg.test]"), so only the first field of each line is the package
// path.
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

func TestTranscriptAndCarbonDoNotImportEachOther(t *testing.T) {
	for _, dir := range []struct{ pkg, forbidden string }{
		{transcriptPkg, carbonPkg},
		{carbonPkg, transcriptPkg},
	} {
		for _, withTests := range []bool{false, true} {
			got := deps(t, dir.pkg, withTests)
			var self bool
			for _, d := range got {
				if d == dir.pkg {
					self = true
				}
				if d == dir.forbidden {
					t.Fatalf("%s depends on %s (tests included: %v) — %s", dir.pkg, dir.forbidden, withTests, separationHint)
				}
			}
			// Without this the test would pass just as happily against a
			// typo'd package path that `go list` resolved to nothing useful.
			if !self {
				t.Fatalf("go list -deps %s did not list the package itself: %q", dir.pkg, got)
			}
		}
	}
}
