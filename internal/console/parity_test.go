package console

import (
	"testing"

	"github.com/carlosframework/platform/internal/parity"
)

// TestParityTableCoversConsoleRoutes holds parity/parity.tsv against
// routeDecls (spec C1): every route the console declares, other than the
// /api/cli/ doors and the link doors (kindLink), is a console member of at
// least one row, and every console member is a route the console declares
// and not one of those doors.
func TestParityTableCoversConsoleRoutes(t *testing.T) {
	rows, err := parity.Load("../../parity/parity.tsv")
	if err != nil {
		t.Fatal(err)
	}

	kinds := map[string]routeKind{}
	nonCLI := 0
	for _, d := range routeDecls {
		kinds[d.Pattern] = d.Kind
		if d.Kind.parityMember() {
			nonCLI++
		}
	}
	// Non-vacuity: a declaration list that shrank to nothing, or a scan
	// that read the wrong thing, must not pass as full coverage.
	if nonCLI < 150 {
		t.Fatalf("saw %d non-cli route declarations, want at least 150; is routeDecls being read?", nonCLI)
	}

	covered := map[string]bool{}
	for _, r := range rows {
		for _, m := range r.Console {
			kind, ok := kinds[m.Text]
			switch {
			case !ok:
				t.Errorf("parity/parity.tsv:%d: row %s: console member `%s` is not a route the console declares; fix the pattern or remove it", r.Line, r.ID, m.Text)
			case !kind.parityMember():
				t.Errorf("parity/parity.tsv:%d: row %s: `%s` is an /api/cli or link door, outside parity", r.Line, r.ID, m.Text)
			default:
				covered[m.Text] = true
			}
		}
	}
	for _, d := range routeDecls {
		if d.Kind.parityMember() && !covered[d.Pattern] {
			t.Errorf("console declares `%s` but no row covers it: add a row to parity/parity.tsv with console member `%s`", d.Pattern, d.Pattern)
		}
	}
}
