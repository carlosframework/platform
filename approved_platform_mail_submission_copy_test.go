package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// platformMailSubmissionCopyIDs is the plan's copy inventory for the mail
// submission switch (Task 6 step 0): the door's refusals and answers, the
// serve doors' build refusal, and the CLI's lines.
var platformMailSubmissionCopyIDs = []string{
	"PMS-C1", "PMS-C2", "PMS-C3", "PMS-C4", "PMS-C5", "PMS-C6", "PMS-C7", "PMS-C8", "PMS-C9", "PMS-C10", "PMS-C11", "PMS-C12", "PMS-C13", "PMS-C14", "PMS-C15", "PMS-C16", "PMS-C17", "PMS-C18", "PMS-C19", "PMS-C20", "PMS-C21", "PMS-C22", "PMS-C23", "PMS-C24", "PMS-C25", "PMS-C26", "PMS-C27", "PMS-C28", "PMS-C29", "PMS-C30", "PMS-C31", "PMS-C32", "PMS-C33", "PMS-C34", "PMS-C35", "PMS-C36", "PMS-C37", "PMS-C38", "PMS-C39", "PMS-C40", "PMS-C41", "PMS-C42", "PMS-C43", "PMS-C44", "PMS-C45", "PMS-C46", "PMS-C47", "PMS-C48", "PMS-C49", "PMS-C50", "PMS-C51", "PMS-C52", "PMS-C53", "PMS-C54", "PMS-C55", "PMS-C56",
}

// Every string of the switch's copy record is in the file it names, byte
// for byte. Until Paul has reviewed it the record is a draft (no
// approved_by): the same check runs against the draft, so the record and
// the code cannot drift apart while the review is pending, and the test
// says it is pending. Once approved, it is checkApprovedCopy as for every
// other reviewed record.
func TestApprovedPlatformMailSubmissionCopy(t *testing.T) {
	raw, err := os.ReadFile("docs/superpowers/plans/platform-mail-submission-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["approved_by"] == "" {
		t.Log("platform mail submission copy: DRAFT, awaiting Paul's copy review")
		rec["approved_by"], rec["approved_on"] = "draft", "draft"
		if raw, err = json.Marshal(rec); err != nil {
			t.Fatal(err)
		}
	}
	checkApprovedCopy(t, raw, ".", platformMailSubmissionCopyIDs, nil)
}

// TestPlatformMailSubmissionCopyCoversTheCode is the other direction (Fable
// P2-4): every string the switch's code says has a row in the record. The
// door's table (submissionCopy), the CLI's submission and ship constants,
// and the mailer_unarmed alert's keys each appear as some row's text; and
// the door and gate files answer only through the table, never with a
// string literal of their own.
func TestPlatformMailSubmissionCopyCoversTheCode(t *testing.T) {
	raw, err := os.ReadFile("docs/superpowers/plans/platform-mail-submission-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Entries []struct{ File, Text string } `json:"entries"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	for _, e := range rec.Entries {
		rows[e.File+"\x00"+e.Text] = true
	}
	parse := func(path string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	str := func(e ast.Expr) (string, bool) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(lit.Value)
		return v, err == nil
	}
	need := func(file, what, text string) {
		if !rows[file+"\x00"+text] {
			t.Errorf("%s %s has no row in the copy record: %q", file, what, text)
		}
	}
	// The door's table.
	ast.Inspect(parse("internal/console/submissioncopy.go"), func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if v, ok := str(kv.Value); ok {
				need("internal/console/submissioncopy.go", fmt.Sprint(kv.Key), v)
			}
		}
		return true
	})
	// The CLI's constants.
	for file, prefixes := range map[string][]string{"mail_cli.go": {"submission"}, "ship_mail.go": {"shipMail", "shipBadMail"}} {
		ast.Inspect(parse(file), func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) && slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name.Name, p) }) {
					if v, ok := str(vs.Values[i]); ok {
						need(file, name.Name, v)
					}
				}
			}
			return true
		})
	}
	// The alert's keys.
	for file, prefix := range map[string]string{"internal/console/alertnotify.go": "rule.mailer_unarmed.", "internal/console/alertpages.go": "rules.when.mailer_unarmed"} {
		ast.Inspect(parse(file), func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok {
				if k, ok := str(kv.Key); ok && strings.HasPrefix(k, prefix) {
					if v, ok := str(kv.Value); ok {
						need(file, k, v)
					}
				}
			}
			return true
		})
	}
	// No literal answers in the door and the gate.
	for _, file := range []string{"internal/console/apisubmission.go", "internal/console/submissiongate.go"} {
		ast.Inspect(parse(file), func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "jsonError" && len(n.Args) == 3 {
					if v, ok := str(n.Args[2]); ok {
						t.Errorf("%s answers a literal %q: put it in submissionCopy", file, v)
					}
				}
			case *ast.KeyValueExpr:
				if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Msg" {
					if v, ok := str(n.Value); ok {
						t.Errorf("%s answers a literal %q: put it in submissionCopy", file, v)
					}
				}
			}
			return true
		})
	}
}
