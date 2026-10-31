package main

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
)

func sponsorTestCatalog(t *testing.T, cutoff time.Time) *plans.Catalog {
	t.Helper()
	b, err := os.ReadFile("../../internal/plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), `"default_plan": "free",`,
		`"default_plan": "free", "sponsor_accounts_before": "`+cutoff.UTC().Format(time.RFC3339)+`",`, 1)
	c, err := plans.ParseCatalog([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A sponsorship that does not settle leaves this start with plans off and
// billing off, never with plans on: the account it was for never sees the
// default plan's limits. One that settles keeps the catalog.
func TestSponsorAtStart(t *testing.T) {
	st, err := console.Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Unix(1_800_000_000, 0)
	if err := st.CreateAccount(501, domains.Sqid(501), "acct", "owner@example.com", now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "CARLOS_BILLING" {
			return "test" // and nothing else set: billingConfig would refuse
		}
		return ""
	}

	cat, off, err := sponsorAtStart(st, sponsorTestCatalog(t, now.Add(time.Hour)), now)
	if cat != nil || !off || err != nil {
		t.Fatalf("future cutoff: catalog %v, plans off %v; want none, off", cat != nil, off)
	}
	if b, err := billingConfigFor(env, cat, off); b != nil || err != nil {
		t.Fatalf("billing with plans off = %v, %v; want off, no error", b, err)
	}
	if _, err := billingConfigFor(env, nil, false); err == nil {
		t.Fatal("billing with no catalog configured at all no longer refuses")
	}

	want := sponsorTestCatalog(t, now.Add(-time.Hour))
	cat, off, err = sponsorAtStart(st, want, now)
	if cat != want || off || err != nil {
		t.Fatalf("past cutoff: catalog kept %v, plans off %v", cat == want, off)
	}
}

// An old rule that cannot be removed stops the start (Astra R3): left in
// place, it would go on sponsoring every account inserted, whatever this
// start's catalog says.
func TestSponsorAtStartStopsWhenTheOldRuleStays(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "console.db")
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Unix(1_800_000_000, 0)
	if _, _, err := sponsorAtStart(st, sponsorTestCatalog(t, now.Add(-time.Hour)), now); err != nil {
		t.Fatal(err)
	}
	// The database refuses the delete (a failing disk, say).
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	if _, err := raw.Exec(`CREATE TRIGGER keep_rule BEFORE DELETE ON plan_launch_sponsorship
 BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	noCutoff, err := plans.LoadCatalog("../../internal/plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, cat := range map[string]*plans.Catalog{
		"plans off":        nil,
		"no cutoff":        noCutoff,
		"a refused cutoff": sponsorTestCatalog(t, now.Add(time.Hour)),
	} {
		got, off, err := sponsorAtStart(st, cat, now)
		if !errors.Is(err, console.ErrLaunchRuleNotCleared) || got != nil || !off {
			t.Errorf("%s: catalog %v, plans off %v, err %v; want the start stopped", name, got != nil, off, err)
		}
	}
}

// serve() is not callable from a test, so this reads main.go: serve()
// settles the sponsorship (sponsorAtStart) once, on the catalog
// planCatalog loaded, and before billing, console.NewServer, every
// worker, the listener and Serve. That ordering is what makes "owed and
// not yet sponsored" impossible while the console serves.
func TestServeSettlesTheSponsorshipBeforeItServes(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var serve *ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "serve" {
			serve = fn
		}
	}
	if serve == nil {
		t.Fatal("no serve() in main.go")
	}
	first := map[string]token.Pos{}
	count := map[string]int{}
	ast.Inspect(serve.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			name = fun.Name
		case *ast.SelectorExpr:
			if x, ok := fun.X.(*ast.Ident); ok {
				name = x.Name + "." + fun.Sel.Name
			} else {
				name = "." + fun.Sel.Name
			}
		}
		if name == "" {
			return true
		}
		count[name]++
		if _, seen := first[name]; !seen {
			first[name] = call.Pos()
		}
		return true
	})
	if count["sponsorAtStart"] != 1 {
		t.Fatalf("serve() calls sponsorAtStart %d times, want once", count["sponsorAtStart"])
	}
	at := first["sponsorAtStart"]
	if p, ok := first["planCatalog"]; !ok || p > at {
		t.Error("sponsorAtStart runs before planCatalog loads the catalog")
	}
	for _, later := range []string{"billingConfigFor", "console.NewServer", "srv.RunClaimWorker", "net.Listen", "httpSrv.Serve", "NotifyReady"} {
		p, ok := first[later]
		if !ok {
			t.Errorf("serve() no longer calls %s; update this test", later)
			continue
		}
		if p < at {
			t.Errorf("%s runs before the sponsorship settles", later)
		}
	}
	if !fatalsOnSponsorError(serve.Body) {
		t.Error("serve() does not stop with log.Fatal when sponsorAtStart returns an error")
	}
	if count["billingConfig"] != 0 {
		t.Error("serve() calls billingConfig directly; billing must go through billingConfigFor so a start with plans off keeps billing off")
	}
}

// fatalsOnSponsorError reports whether body has `..., err := sponsorAtStart(...)`
// followed at once by `if err != nil { log.Fatalf(...) }`.
func fatalsOnSponsorError(body *ast.BlockStmt) bool {
	for i, st := range body.List {
		as, ok := st.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 || len(as.Lhs) != 3 || i+1 >= len(body.List) {
			continue
		}
		call, ok := as.Rhs[0].(*ast.CallExpr)
		if !ok || !isIdent(call.Fun, "sponsorAtStart") || !isIdent(as.Lhs[2], "err") {
			continue
		}
		ifs, ok := body.List[i+1].(*ast.IfStmt)
		if !ok || len(ifs.Body.List) == 0 {
			return false
		}
		es, ok := ifs.Body.List[0].(*ast.ExprStmt)
		if !ok {
			return false
		}
		fatal, ok := es.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := fatal.Fun.(*ast.SelectorExpr)
		return ok && isIdent(sel.X, "log") && sel.Sel.Name == "Fatalf"
	}
	return false
}
