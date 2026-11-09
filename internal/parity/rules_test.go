package parity

import (
	"strings"
	"testing"
)

var testPkgs = []Package{{ID: "wp-instances", Title: "Instances", Line: 2}}

// checkRows parses src and runs Check with testPkgs.
func checkRows(t *testing.T, lines ...string) []Problem {
	t.Helper()
	return Check(mustParse(t, tsv(lines...)), testPkgs)
}

// wantProblem asserts one problem names rowID and contains every fragment.
func wantProblem(t *testing.T, probs []Problem, rowID string, fragments ...string) {
	t.Helper()
	for _, p := range probs {
		if p.RowID != rowID {
			continue
		}
		ok := true
		for _, f := range fragments {
			if !strings.Contains(p.Msg, f) {
				ok = false
				break
			}
		}
		if ok {
			if !strings.Contains(p.String(), "row "+rowID+": ") {
				t.Fatalf("String() %q does not name row %s", p.String(), rowID)
			}
			return
		}
	}
	t.Fatalf("no problem for row %s containing %q; got %v", rowID, fragments, probs)
}

func wantClean(t *testing.T, probs []Problem) {
	t.Helper()
	if len(probs) != 0 {
		t.Fatalf("want no problems, got %v", probs)
	}
}

func TestCheckCleanFixture(t *testing.T) {
	wantClean(t, checkRows(t,
		row("apps-list", "apps", "both", "apps", "GET /a/{sqid}/apps", "", "", ""),
		row("apps-env", "apps", "partial", "env set", "POST /a/{sqid}/env", "", "", "console cannot set a bundle"),
		row("moves", "instances", "gap", "instances move", "", "wp-instances", "", ""),
		row("logs", "apps", "cli-only", "logs", "", "", "", "a stream fits a terminal"),
		row("graph", "apps", "console-only", "", "/fleet/architecture", "", "", "a picture"),
		row("login", "auth", "auth", "login", "GET /login", "", "", "sign-in plumbing"),
		row("snap", "demo", "internal", "__demo-snapshot", "", "", "", "dispatched before the switch"),
	))
}

func TestProblemString(t *testing.T) {
	p := Problem{Line: 7, RowID: "apps-list", Msg: "fix it"}
	if got, want := p.String(), "parity/parity.tsv:7: row apps-list: fix it"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestCheckDuplicateID(t *testing.T) {
	probs := checkRows(t,
		row("a", "apps", "cli-only", "apps", "", "", "", "why"),
		row("a", "apps", "cli-only", "deploy", "", "", "", "why"),
	)
	wantProblem(t, probs, "a", "duplicate row id", "line 2")
	if probs[0].Line != 3 {
		t.Fatalf("duplicate reported on line %d, want 3", probs[0].Line)
	}
}

func TestCheckDuplicateMemberInRow(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "cli-only", "apps ; apps", "", "", "", "why")),
		"a", `CLI member "apps"`, "twice")
	wantProblem(t, checkRows(t, row("a", "apps", "console-only", "", "/x ; /x", "", "", "why")),
		"a", `console member "/x"`, "twice")
}

func TestCheckEmptyRow(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "auth", "", "", "", "", "why")), "a", "no CLI or console members")
}

func TestCheckBothAndPartialNeedBothSides(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "both", "apps", "", "", "", "")), "a", "both", "console member")
	wantProblem(t, checkRows(t, row("a", "apps", "partial", "", "/x", "", "", "why")), "a", "partial", "CLI member")
}

func TestCheckPartialNeedsNote(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "partial", "apps", "/x", "", "", "")), "a", "note", "missing")
}

func TestCheckGapSides(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "gap", "apps", "/x", "wp-instances", "", "")), "a", "gap", "one side")
	wantProblem(t, checkRows(t, row("a", "apps", "gap", "", "", "wp-instances", "", "")), "a", "gap", "one side")
}

func TestCheckGapPackage(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "gap", "apps", "", "", "", "")), "a", "work package")
	wantProblem(t, checkRows(t, row("a", "apps", "gap", "apps", "", "wp-nope", "", "")), "a", `"wp-nope"`, "packages.tsv")
}

func TestCheckNonGapWithPackage(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "both", "apps", "/x", "wp-instances", "", "")), "a", "only gap rows")
}

func TestCheckOneSidedStatuses(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "cli-only", "apps", "/x", "", "", "why")), "a", "cli-only", "console member")
	wantProblem(t, checkRows(t, row("a", "apps", "console-only", "apps", "/x", "", "", "why")), "a", "console-only", "CLI member")
}

func TestCheckReasonRequired(t *testing.T) {
	for _, s := range []string{"cli-only", "console-only", "auth", "demo", "asset", "internal", "operator", "box-local"} {
		t.Run(s, func(t *testing.T) {
			cli, console := "apps", ""
			if s == "console-only" {
				cli, console = "", "/x"
			}
			wantProblem(t, checkRows(t, row("a", "apps", s, cli, console, "", "", "")), "a", s, "note")
		})
	}
}

func TestCheckUnknownStatus(t *testing.T) {
	wantProblem(t, checkRows(t, row("a", "apps", "maybe", "apps", "", "", "", "why")), "a", `unknown status "maybe"`)
}

func TestCheckSharedMemberUnqualified(t *testing.T) {
	probs := checkRows(t,
		row("a", "apps", "both", "apps set [--swap]", "/x", "", "", ""),
		row("b", "apps", "cli-only", "apps set", "", "", "", "why"),
	)
	wantProblem(t, probs, "b", `CLI member "apps set"`, "row a", "qualifier")
}

func TestCheckSharedMemberEqualQualifiers(t *testing.T) {
	probs := checkRows(t,
		row("a", "apps", "both", "apps set [--swap]", "/x", "", "", ""),
		row("b", "apps", "cli-only", "apps set [--swap]", "", "", "", "why"),
	)
	wantProblem(t, probs, "b", `"apps set [--swap]"`, "row a", "distinct")
}

func TestCheckSharedMemberDistinctQualifiers(t *testing.T) {
	wantClean(t, checkRows(t,
		row("a", "apps", "both", "env set [--environment, existing bundle]", "/x", "", "", ""),
		row("b", "apps", "gap", "env set [--environment, new bundle]", "", "wp-instances", "", ""),
	))
}

func TestCheckConsoleMayBeSharedUnqualified(t *testing.T) {
	wantClean(t, checkRows(t,
		row("a", "settings", "both", "apps rename", "GET /a/{sqid}/settings", "", "", ""),
		row("b", "settings", "both", "apps domains", "GET /a/{sqid}/settings", "", "", ""),
	))
}

func TestCheckCLIWordShape(t *testing.T) {
	for _, m := range []string{"Apps", "apps Set", "apps  set", "apps --swap", "apps_set", "apps/set"} {
		t.Run(m, func(t *testing.T) {
			wantProblem(t, checkRows(t, row("a", "apps", "cli-only", m, "", "", "", "why")), "a", "CLI member", "word")
		})
	}
	wantClean(t, checkRows(t, row("a", "apps", "internal", "__demo-snapshot ; db pull2", "", "", "", "why")))
}

func TestCheckConsoleShape(t *testing.T) {
	for _, m := range []string{"x", "GETS /x", "get /x", "GET x", "GET /x y", "GET  /x"} {
		t.Run(m, func(t *testing.T) {
			wantProblem(t, checkRows(t, row("a", "apps", "console-only", "", m, "", "", "why")), "a", "console member")
		})
	}
	for _, m := range []string{"GET /x", "HEAD /x", "POST /x", "PUT /x", "PATCH /x", "DELETE /x", "/x/{a}/b"} {
		t.Run("ok "+m, func(t *testing.T) {
			wantClean(t, checkRows(t, row("a", "apps", "console-only", "", m, "", "", "why")))
		})
	}
}
