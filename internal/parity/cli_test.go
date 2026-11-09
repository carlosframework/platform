package parity

import (
	"strings"
	"testing"
)

// entry is one line of a cli.tsv fixture: id, audience, tool, flags, with
// "-" for none as in the real file.
func entry(id, audience, tool, flags string) string {
	return strings.Join([]string{id, audience, "-", "-", tool, flags, "-"}, "\t")
}

func mustParseCLI(t *testing.T, lines ...string) []CLIEntry {
	t.Helper()
	es, err := ParseCLI(strings.NewReader("# fixture\n" + cliHeader + "\n" + strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatalf("ParseCLI: %v", err)
	}
	return es
}

// wantEntryProblem asserts one projection problem (no row) contains every
// fragment.
func wantEntryProblem(t *testing.T, probs []Problem, fragments ...string) {
	t.Helper()
	for _, p := range probs {
		if p.RowID != "" {
			continue
		}
		ok := true
		for _, f := range fragments {
			ok = ok && strings.Contains(p.Msg, f)
		}
		if ok {
			if !strings.HasPrefix(p.String(), "parity/cli.tsv:") {
				t.Fatalf("String() %q does not name parity/cli.tsv", p.String())
			}
			return
		}
	}
	t.Fatalf("no projection problem containing %q; got %v", fragments, probs)
}

func cliRows(t *testing.T, lines ...string) []Row {
	t.Helper()
	return mustParse(t, tsv(lines...))
}

func TestParseCLI(t *testing.T) {
	es := mustParseCLI(t,
		entry("__demo-snapshot", "internal", "-", "-"),
		entry("apps set", "customer", "apps_set", "--swap,--copies"),
	)
	if len(es) != 2 || es[0].ID != "__demo-snapshot" || es[0].Tool != "" || es[0].Flags != nil || es[0].Line != 3 {
		t.Fatalf("first entry = %+v", es[0])
	}
	if es[1].Tool != "apps_set" || strings.Join(es[1].Flags, " ") != "--swap --copies" || es[1].Audience != AudienceCustomer {
		t.Fatalf("second entry = %+v", es[1])
	}
}

func TestParseCLIErrors(t *testing.T) {
	for name, src := range map[string]string{
		"header":    "id\taudience\n",
		"columns":   cliHeader + "\napps list\tcustomer\n",
		"audience":  cliHeader + "\n" + entry("apps list", "staff", "-", "-") + "\n",
		"duplicate": cliHeader + "\n" + entry("apps list", "customer", "-", "-") + "\n" + entry("apps list", "customer", "-", "-") + "\n",
		"shape":     cliHeader + "\n" + entry("Apps list", "customer", "-", "-") + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseCLI(strings.NewReader(src)); err == nil {
				t.Fatal("ParseCLI succeeded, want an error")
			}
		})
	}
}

// A leaf whose row is removed fails even though its parent's row stays
// (the R3-2 case).
func TestCLIPathsLeafRowRemoved(t *testing.T) {
	es := mustParseCLI(t,
		entry("move", "customer", "-", "-"),
		entry("move status", "customer", "-", "-"),
	)
	rows := cliRows(t, row("move", "instances", "gap", "move", "", "wp-instances", "", ""))
	wantEntryProblem(t, CheckCLIPaths(rows, es), "`move status`", "no row")
	rows = cliRows(t, row("move", "instances", "gap", "move ; move status", "", "wp-instances", "", ""))
	wantClean(t, CheckCLIPaths(rows, es))
}

// A row naming a command the tree does not have fails (the R3-3 case).
func TestCLIPathsUnknownCommand(t *testing.T) {
	es := mustParseCLI(t, entry("apps source pull", "customer", "-", "-"))
	rows := cliRows(t,
		row("pull", "apps", "both", "apps source pull", "GET /x", "", "", ""),
		row("del", "apps", "cli-only", "apps source delete", "", "", "", "why"),
	)
	wantProblem(t, CheckCLIPaths(rows, es), "del", `"apps source delete"`, "not a command")
}

func TestCLIPathsInternal(t *testing.T) {
	es := mustParseCLI(t,
		entry("__demo-snapshot", "internal", "-", "-"),
		entry("apps list", "customer", "-", "-"),
	)
	rows := cliRows(t,
		row("apps", "apps", "cli-only", "apps list", "", "", "", "why"),
		row("plumbing", "platform", "internal", "__demo-snapshot ; __does-not-exist", "", "", "", "why"),
	)
	probs := CheckCLIPaths(rows, es)
	wantProblem(t, probs, "plumbing", `"__does-not-exist"`, "plumbing word")
	if len(probs) != 1 {
		t.Fatalf("want only the __does-not-exist problem, got %v", probs)
	}
	// An internal command needs no row.
	wantClean(t, CheckCLIPaths(rows[:1], es))
}

func TestCLIPathsQualifierFlags(t *testing.T) {
	declared := mustParseCLI(t, entry("env set", "customer", "-", "--environment,--app"))
	mixed := cliRows(t,
		row("env", "config", "both", "env set [--environment, existing bundle]", "GET /x", "", "", ""),
		row("env-new", "config", "gap", "env set [--environment, new bundle]", "", "wp-instances", "", ""),
	)
	wantClean(t, CheckCLIPaths(mixed, declared))

	bad := cliRows(t, row("env", "config", "cli-only", "env set [--bundle, new bundle]", "", "", "", "why"))
	wantProblem(t, CheckCLIPaths(bad, declared), "env", `"env set [--bundle, new bundle]"`, "--bundle")

	// No declared flags yet: the command has no argument model, so flag
	// components are not checked.
	undeclared := mustParseCLI(t, entry("env set", "customer", "-", "-"))
	wantClean(t, CheckCLIPaths(bad, undeclared))
}

// The status leaf is operator; its flag-selected modes sit in two outside
// statuses, which is the rows' call (spec D5).
func TestCLIAudienceStatusRows(t *testing.T) {
	es := mustParseCLI(t, entry("status", "operator", "-", "-"))
	rows := cliRows(t,
		row("op-architecture", "operator", "operator", "status [--instances,--layout]", "GET /fleet/boxes", "", "", "why"),
		row("op-status-live", "operator", "operator", "status [--live]", "GET /fleet/boxes", "", "", "why"),
		row("status-dry-run", "box", "box-local", "status [--dry-run]", "", "", "", "why"),
	)
	wantClean(t, CheckCLIAudience(rows, es))
	wantClean(t, CheckCLIPaths(rows, es))
	wantClean(t, Check(rows, testPkgs))
}

func TestCLIAudienceCustomerOnlyInOperatorRow(t *testing.T) {
	es := mustParseCLI(t, entry("apps set", "customer", "-", "-"))
	rows := cliRows(t, row("op", "operator", "operator", "apps set [--size]", "", "", "", "why"))
	wantEntryProblem(t, CheckCLIAudience(rows, es), "`apps set`", "customer")
	rows = cliRows(t,
		row("op", "operator", "operator", "apps set [--size]", "", "", "", "why"),
		row("swap", "apps", "cli-only", "apps set [--swap]", "", "", "", "why"),
	)
	wantClean(t, CheckCLIAudience(rows, es))
}

func TestCLIAudienceOperatorInCustomerRow(t *testing.T) {
	es := mustParseCLI(t, entry("apps show", "operator", "-", "-"))
	rows := cliRows(t, row("show", "apps", "both", "apps show", "GET /x", "", "", ""))
	wantProblem(t, CheckCLIAudience(rows, es), "show", `"apps show"`, "operator", "both")
}

func TestMCPColumn(t *testing.T) {
	es := mustParseCLI(t,
		entry("gate set", "customer", "gate_set", "-"),
		entry("gate clear", "customer", "-", "-"),
		entry("gate list", "customer", "gate_list", "-"),
	)
	good := cliRows(t, row("gate", "domains", "cli-only", "gate set ; gate clear ; gate list", "", "", "gate_set,gate_list", "why"))
	wantClean(t, CheckMCPColumn(good, es))
	stale := cliRows(t, row("gate", "domains", "cli-only", "gate set ; gate clear ; gate list", "", "", "gate_set", "why"))
	wantProblem(t, CheckMCPColumn(stale, es), "gate", `want "gate_set,gate_list"`)

	none := mustParseCLI(t, entry("gate set", "customer", "-", "-"))
	empty := cliRows(t, row("gate", "domains", "cli-only", "gate set", "", "", "", "why"))
	wantClean(t, CheckMCPColumn(empty, none))
	filled := cliRows(t, row("gate", "domains", "cli-only", "gate set", "", "", "gate_set", "why"))
	wantProblem(t, CheckMCPColumn(filled, none), "gate", `want ""`)
}
