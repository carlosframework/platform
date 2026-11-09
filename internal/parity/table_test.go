package parity

import (
	"reflect"
	"strings"
	"testing"
)

const header = "id\tarea\tstatus\tcli\tconsole\tpackage\tmcp\tnote"

// tsv joins rows of fields with tabs and lines with newlines, after the header.
func tsv(lines ...string) string {
	return header + "\n" + strings.Join(lines, "\n") + "\n"
}

func row(fields ...string) string { return strings.Join(fields, "\t") }

func mustParse(t *testing.T, src string) []Row {
	t.Helper()
	rows, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return rows
}

func parseErr(t *testing.T, src, want string) {
	t.Helper()
	_, err := Parse(strings.NewReader(src))
	if err == nil {
		t.Fatalf("Parse succeeded, want error containing %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err, want)
	}
}

func TestParseHeaderMismatch(t *testing.T) {
	parseErr(t, "# comment\n\nid\tarea\tstatus\tcli\tconsole\tpackage\tnote\n", "line 3:")
}

func TestParseMissingHeader(t *testing.T) {
	parseErr(t, "# only comments\n", "no header")
}

func TestParseColumnCount(t *testing.T) {
	parseErr(t, tsv(row("a", "apps", "both", "apps", "/x", "", "")), "line 2:")
}

func TestParseMembers(t *testing.T) {
	rows := mustParse(t, tsv(row("apps-set-swap", "apps", "both",
		"apps set [--swap,--swap-concurrency] ; apps show",
		"POST /a/{sqid}/apps/{app}/swap ; /fleet/architecture",
		"", "", "a note")))
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	r := rows[0]
	wantCLI := []Member{{"apps set", "--swap,--swap-concurrency"}, {"apps show", ""}}
	if !reflect.DeepEqual(r.CLI, wantCLI) {
		t.Fatalf("CLI = %#v, want %#v", r.CLI, wantCLI)
	}
	wantConsole := []Member{{"POST /a/{sqid}/apps/{app}/swap", ""}, {"/fleet/architecture", ""}}
	if !reflect.DeepEqual(r.Console, wantConsole) {
		t.Fatalf("Console = %#v, want %#v", r.Console, wantConsole)
	}
	if r.ID != "apps-set-swap" || r.Area != "apps" || r.Status != StatusBoth || r.Note != "a note" || r.Line != 2 {
		t.Fatalf("row = %#v", r)
	}
	if got := r.CLI[0].String(); got != "apps set [--swap,--swap-concurrency]" {
		t.Fatalf("String = %q", got)
	}
	if got := r.CLI[1].String(); got != "apps show" {
		t.Fatalf("String = %q", got)
	}
}

func TestParseEmptyMemberFields(t *testing.T) {
	rows := mustParse(t, tsv(row("x", "apps", "cli-only", "apps", "", "", "", "why")))
	if len(rows[0].Console) != 0 {
		t.Fatalf("Console = %#v, want none", rows[0].Console)
	}
}

func TestParseBadMembers(t *testing.T) {
	for _, m := range []string{
		"apps set[--x]",
		"apps set []",
		"apps set [a] b",
		" apps set",
		"apps set ",
		"apps set [a] [b]",
		"apps set ; ",
		"apps ]set",
	} {
		t.Run(m, func(t *testing.T) {
			parseErr(t, tsv(row("x", "apps", "cli-only", m, "", "", "", "why")), "line 2:")
		})
	}
}

func TestParseKeepsMCP(t *testing.T) {
	rows := mustParse(t, tsv(row("x", "apps", "cli-only", "apps", "", "", "apps_list", "why")))
	if rows[0].MCP != "apps_list" {
		t.Fatalf("MCP = %q, want apps_list", rows[0].MCP)
	}
}

func TestParseBadIDAndArea(t *testing.T) {
	parseErr(t, tsv(row("Apps", "apps", "cli-only", "apps", "", "", "", "why")), "id")
	parseErr(t, tsv(row("-a", "apps", "cli-only", "apps", "", "", "", "why")), "id")
	parseErr(t, tsv(row("a", "1apps", "cli-only", "apps", "", "", "", "why")), "area")
	parseErr(t, tsv(row("a", "Apps", "cli-only", "apps", "", "", "", "why")), "area")
}

func TestParseCommentsAndBlankLinesKeepLineNumbers(t *testing.T) {
	src := "# a comment\n\n" + header + "\n# another\n\n" +
		row("a", "apps", "cli-only", "apps", "", "", "", "why") + "\n\n" +
		row("b", "apps", "cli-only", "deploy", "", "", "", "why") + "\n"
	rows := mustParse(t, src)
	if len(rows) != 2 || rows[0].Line != 6 || rows[1].Line != 8 {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestParsePackages(t *testing.T) {
	src := "# packages\nid\ttitle\tdiscussion\nwp-instances\tInstances\t\nwp-settings\tSmall settings forms\t812\n"
	pkgs, err := ParsePackages(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []Package{
		{ID: "wp-instances", Title: "Instances", Discussion: 0, Line: 3},
		{ID: "wp-settings", Title: "Small settings forms", Discussion: 812, Line: 4},
	}
	if !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("got %#v, want %#v", pkgs, want)
	}
}

func TestParsePackagesErrors(t *testing.T) {
	for name, src := range map[string]string{
		"header":     "id\ttitle\n",
		"columns":    "id\ttitle\tdiscussion\nwp-a\tA\n",
		"discussion": "id\ttitle\tdiscussion\nwp-a\tA\tabc\n",
		"zero":       "id\ttitle\tdiscussion\nwp-a\tA\t0\n",
		"title":      "id\ttitle\tdiscussion\nwp-a\t\t\n",
		"id":         "id\ttitle\tdiscussion\nWP\tA\t\n",
		"duplicate":  "id\ttitle\tdiscussion\nwp-a\tA\t\nwp-a\tB\t\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParsePackages(strings.NewReader(src))
			if err == nil || !strings.Contains(err.Error(), "line ") {
				t.Fatalf("err = %v, want a line-numbered error", err)
			}
		})
	}
}

func TestStatusCustomer(t *testing.T) {
	customer := map[Status]bool{
		StatusBoth: true, StatusPartial: true, StatusGap: true, StatusCLIOnly: true, StatusConsoleOnly: true,
		StatusOperator: false, StatusBoxLocal: false, StatusAuth: false, StatusDemo: false, StatusAsset: false, StatusInternal: false,
	}
	if len(customer) != 11 {
		t.Fatalf("want eleven statuses, got %d", len(customer))
	}
	for s, want := range customer {
		if s.Customer() != want {
			t.Errorf("%s.Customer() = %v, want %v", s, s.Customer(), want)
		}
	}
	if Status("nope").Customer() {
		t.Error("unknown status counted as customer")
	}
}
