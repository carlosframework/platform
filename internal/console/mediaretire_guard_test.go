package console

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The retirement guard (media conversion plan 2 Task 7, pre-flight F24 and
// fix round 1). Every call that removes a store, an app's content or an
// account sits in a function that retires that scope's media jobs as a
// statement of its own, at closure depth 0, in a block that encloses the
// call, before it (after it, for a reap). A retire inside a closure (a
// callback, a deferred or an uncalled func literal), in a branch that does
// not enclose the call, as a deferred or bare call, or with its answer
// discarded, satisfies nothing.

// retireRule is one kind of guarded call.
type retireRule struct {
	what   string
	match  func(fn string, call *ast.CallExpr) bool // fn: the enclosing FuncDecl
	retire []string                                 // the calls that satisfy it
	after  bool                                     // the retire follows the call (a reap)
	result bool                                     // the retire's answer is assigned, not discarded
	lock   bool                                     // a store walk lock is taken before the retire
}

func selectorCall(call *ast.CallExpr, pkg string, names ...string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if pkg != "" {
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != pkg {
			return false
		}
	}
	for _, n := range names {
		if sel.Sel.Name == n {
			return true
		}
	}
	return false
}

var retireRules = []retireRule{
	{
		what:   "objstore teardown",
		match:  func(_ string, c *ast.CallExpr) bool { return selectorCall(c, "objstore", "Teardown", "TeardownIn") },
		retire: []string{"mediaStoreRetire"}, result: true, lock: true,
	},
	{
		what:   "account deletion",
		match:  func(_ string, c *ast.CallExpr) bool { return selectorCall(c, "", "DeleteAccount") },
		retire: []string{"mediaAccountRetire"}, result: true,
	},
	{
		what:   "account reap",
		match:  func(_ string, c *ast.CallExpr) bool { return selectorCall(c, "", "ReapAccount") },
		retire: []string{"retireReapedMedia"}, after: true,
	},
	{
		// purgeAppWithLifetimes's own sweep is held through its callers.
		what: "app purge",
		match: func(fn string, c *ast.CallExpr) bool {
			return fn != "purgeAppWithLifetimes" && (selectorCall(c, "release", "PurgeApp", "PurgeAppIfTrashedAt", "PurgeAppExcept") ||
				selectorCall(c, "", "purgeAppWithLifetimes"))
		},
		retire: []string{"mediaPurgeRetire", "purgeAppStores"}, result: true,
	},
	{
		// Fix round 2 (Astra P2): an automatic purge retires media jobs
		// only once its own guards have passed, so a purge they refuse
		// (store estate, a production flag, a restore) hides nothing.
		what:   "media purge retire",
		match:  func(_ string, c *ast.CallExpr) bool { return selectorCall(c, "", "mediaPurgeRetire") },
		retire: []string{"PurgeAppGuards"}, result: true,
	},
}

// mediaRetireExempt are the files whose guarded calls need no retirement,
// each with its reason. A file listed here with no guarded call fails the
// guard, so the list cannot go stale.
var mediaRetireExempt = map[string]string{
	// The host-claim purge. Media conversion refuses claims mode (spec §11
	// A1): the door answers claims_console before writing and media_jobs is
	// gated with Refuse, so no media row exists on a console that runs it.
	"claim_purge.go": "media refuses claims mode (spec §11 A1), so no media_jobs row exists there",
}

type callSite struct {
	call  *ast.CallExpr
	stack []ast.Node // the FuncDecl down to the call
}

func callName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

func callsIn(fd *ast.FuncDecl) []callSite {
	var out []callSite
	var stack []ast.Node
	ast.Inspect(fd, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		if c, ok := n.(*ast.CallExpr); ok {
			out = append(out, callSite{c, append([]ast.Node(nil), stack...)})
		}
		return true
	})
	return out
}

func stmtList(n ast.Node) ([]ast.Stmt, bool) {
	switch b := n.(type) {
	case *ast.BlockStmt:
		return b.List, true
	case *ast.CaseClause:
		return b.Body, true
	case *ast.CommClause:
		return b.Body, true
	}
	return nil, false
}

func indexOf(list []ast.Stmt, n ast.Node) int {
	for i, s := range list {
		if s == n {
			return i
		}
	}
	return -1
}

// retireChain is every block enclosing the site at closure depth 0, with the
// index of the statement in it that holds the site.
func retireChain(site callSite) map[ast.Node]int {
	out := map[ast.Node]int{}
	for k, n := range site.stack {
		if _, ok := n.(*ast.FuncLit); ok {
			break
		}
		if list, ok := stmtList(n); ok && k+1 < len(site.stack) {
			if i := indexOf(list, site.stack[k+1]); i >= 0 {
				out[n] = i
			}
		}
	}
	return out
}

// statementAt places a call that is a statement of its own at closure
// depth 0 (directly, or as an if statement's init): its block and index.
func statementAt(c callSite) (block ast.Node, idx int, ok bool) {
	for _, n := range c.stack {
		if _, lit := n.(*ast.FuncLit); lit {
			return nil, 0, false
		}
	}
	i := len(c.stack) - 2
	for i >= 0 {
		if _, isStmt := c.stack[i].(ast.Stmt); isStmt {
			break
		}
		i--
	}
	if i < 1 {
		return nil, 0, false
	}
	stmt := c.stack[i]
	if ifs, isIf := c.stack[i-1].(*ast.IfStmt); isIf && ifs.Init == stmt && i >= 2 {
		i--
		stmt = ifs
	}
	list, isList := stmtList(c.stack[i-1])
	if !isList {
		return nil, 0, false
	}
	if j := indexOf(list, stmt); j >= 0 {
		return c.stack[i-1], j, true
	}
	return nil, 0, false
}

// answerUsed: the call is the right-hand side of an assignment whose
// targets are all named (no bare statement, defer, go or blank target).
func answerUsed(c callSite) bool {
	as, ok := c.stack[len(c.stack)-2].(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 || as.Rhs[0] != c.call {
		return false
	}
	for _, l := range as.Lhs {
		if id, ok := l.(*ast.Ident); !ok || id.Name == "_" {
			return false
		}
	}
	return true
}

// placedFor says whether cand is a statement in a block enclosing ref,
// before it (or after it).
func placedFor(ref, cand callSite, after bool) bool {
	block, idx, ok := statementAt(cand)
	if !ok {
		return false
	}
	at, ok := retireChain(ref)[block]
	if !ok {
		return false
	}
	if after {
		return idx > at
	}
	return idx < at
}

func isStoreWalkLock(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "lock" {
		return false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	return ok && inner.Sel.Name == "storeWalks"
}

// retireGuard checks one file: the guarded sites it found ("file: func:
// what") and the problems.
func retireGuard(fset *token.FileSet, name string, f *ast.File) (sites, problems []string) {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		calls := callsIn(fd)
		for _, g := range calls {
			for _, rule := range retireRules {
				if !rule.match(fd.Name.Name, g.call) {
					continue
				}
				sites = append(sites, name+": "+fd.Name.Name+": "+rule.what)
				if _, ok := mediaRetireExempt[name]; ok {
					continue
				}
				var found *callSite
				for i := range calls {
					c := calls[i]
					if !retireContains(rule.retire, callName(c.call)) || !placedFor(g, c, rule.after) || rule.result && !answerUsed(c) {
						continue
					}
					found = &c
					break
				}
				where := fset.Position(g.call.Pos())
				if found == nil {
					problems = append(problems, where.String()+": "+fd.Name.Name+": "+rule.what+" with no "+strings.Join(rule.retire, " or ")+
						" statement, its answer used, at closure depth 0 in an enclosing block "+map[bool]string{false: "before", true: "after"}[rule.after]+" it")
					continue
				}
				if rule.lock {
					locked := false
					for _, l := range calls {
						if isStoreWalkLock(l.call) && placedFor(*found, l, false) {
							locked = true
						}
					}
					if !locked {
						problems = append(problems, where.String()+": "+fd.Name.Name+": "+callName(found.call)+" with no store walk lock taken before it")
					}
				}
			}
		}
	}
	return sites, problems
}

func retireContains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestEveryStoreTeardownRetiresMedia runs the guard over every non-test
// file of this package and pins the guarded sites it finds: a new one must
// be read and guarded, not slip in unseen.
func TestEveryStoreTeardownRetiresMedia(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var sites []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		s, problems := retireGuard(fset, name, f)
		sites = append(sites, s...)
		for _, p := range problems {
			t.Error(p)
		}
	}
	for name, why := range mediaRetireExempt {
		used := false
		for _, s := range sites {
			used = used || strings.HasPrefix(s, name+": ")
		}
		if !used {
			t.Errorf("%s is exempt (%s) but makes no guarded call: drop it from mediaRetireExempt", name, why)
		}
	}
	sort.Strings(sites)
	got := strings.Join(sites, "\n")
	want := strings.Join([]string{
		"appsettings.go: handleStoreDestroy: objstore teardown",
		"claim_purge.go: teardown: objstore teardown",
		"demo_claim_transfer.go: finishDemoClaimAbort: app purge",
		"demo_claim_transfer.go: finishDemoClaimAbort: media purge retire",
		"demo_expiry.go: retireDemoLocked: app purge",
		"demo_expiry.go: retireDemoLocked: app purge",
		"demo_expiry.go: retireDemoLocked: media purge retire",
		"expirypass.go: purgeOne: app purge",
		"expirypass.go: purgeOne: app purge",
		"expirypass.go: purgeOne: media purge retire",
		"lifetimes_purge.go: sweepTrashedApp: app purge",
		"lifetimes_purge.go: sweepTrashedApp: app purge",
		"lifetimes_purge.go: sweepTrashedApp: media purge retire",
		"materialize.go: materializeAccounts: account reap",
		"ownership.go: deleteAccountNow: account deletion",
		"ownership.go: handlePurgeApp: app purge",
		"ownership.go: handlePurgeApp: app purge",
		"ownership.go: purgeOneStore: objstore teardown",
		"seedfinish.go: finishSeedStore: objstore teardown",
	}, "\n")
	if got != want {
		t.Errorf("guarded sites:\n got\n%s\nwant\n%s", got, want)
	}
}

// TestRetireGuardRefusesEachBypass (fix round 1): the guard itself, on
// fixtures. The shape it must accept, then each way of keeping a retire in
// the function without it guarding the teardown.
func TestRetireGuardRefusesEachBypass(t *testing.T) {
	const lock = "\tdefer s.storeWalks.lock(a, b, \"\")()\n"
	const retire = "\tif refusal, err := s.mediaStoreRetire(ctx, a, b, \"\"); err != nil {\n\t\treturn err\n\t} else if refusal != \"\" {\n\t\treturn nil\n\t}\n"
	const teardown = "\treturn s.claimAppMutation(ctx, acct, app, \"x\", func(ctx context.Context) error {\n%s\t\treturn objstore.TeardownIn(ctx, nil, nil, nil, a, b, \"\")\n\t})\n"
	body := func(inCallback string) string { return strings.Replace(teardown, "%s", inCallback, 1) }
	cases := []struct {
		name, src string
		ok        bool
	}{
		{"guarded", lock + retire + body(""), true},
		{"removed", lock + body(""), false},
		{"no lock", retire + body(""), false},
		{"in the callback", lock + body("\t\tif refusal, err := s.mediaStoreRetire(ctx, a, b, \"\"); err != nil || refusal != \"\" {\n\t\t\treturn err\n\t\t}\n"), false},
		{"deferred closure", lock + "\tdefer func() {\n\t\trefusal, err := s.mediaStoreRetire(ctx, a, b, \"\")\n\t\t_, _ = refusal, err\n\t}()\n" + body(""), false},
		{"uncalled closure", lock + "\tf := func() error {\n\t\trefusal, err := s.mediaStoreRetire(ctx, a, b, \"\")\n\t\t_ = refusal\n\t\treturn err\n\t}\n\t_ = f\n" + body(""), false},
		{"discarded result", lock + "\ts.mediaStoreRetire(ctx, a, b, \"\")\n" + body(""), false},
		{"blank result", lock + "\t_, _ = s.mediaStoreRetire(ctx, a, b, \"\")\n" + body(""), false},
		{"deferred call", lock + "\tdefer s.mediaStoreRetire(ctx, a, b, \"\")\n" + body(""), false},
		{"a branch that never runs", lock + "\tif false {\n" + retire + "\t}\n" + body(""), false},
		{"after the teardown", lock + "\terr := s.claimAppMutation(ctx, acct, app, \"x\", func(ctx context.Context) error {\n\t\treturn objstore.TeardownIn(ctx, nil, nil, nil, a, b, \"\")\n\t})\n" + retire + "\treturn err\n", false},
		{"only in a comment", lock + "\t// s.mediaStoreRetire(ctx, a, b, \"\")\n" + body(""), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := "package console\n\nfunc (s *Server) destroy(ctx context.Context) error {\n" + c.src + "}\n"
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", src, parser.ParseComments)
			if err != nil {
				t.Fatalf("%v\n%s", err, src)
			}
			sites, problems := retireGuard(fset, "fixture.go", f)
			if len(sites) != 1 {
				t.Fatalf("sites %v", sites)
			}
			if c.ok != (len(problems) == 0) {
				t.Fatalf("problems %v, want ok %v:\n%s", problems, c.ok, src)
			}
		})
	}

	// Fix round 2: an automatic purge's guards before its media retirement.
	for _, c := range []struct {
		name, src string
		ok        bool
	}{
		{"guards first", "\terr := release.PurgeAppGuards(ctx, nil, nil, a, b, at, now)\n\tif err == nil {\n\t\tif refusal, err := s.mediaPurgeRetire(ctx, a, b); err != nil || refusal != \"\" {\n\t\t\treturn err\n\t\t}\n\t\terr = release.PurgeAppIfTrashedAt(ctx, nil, nil, a, b, at, now)\n\t}\n\treturn err\n", true},
		{"retire before the guards", "\tif refusal, err := s.mediaPurgeRetire(ctx, a, b); err != nil || refusal != \"\" {\n\t\treturn err\n\t}\n\tif err := release.PurgeAppGuards(ctx, nil, nil, a, b, at, now); err != nil {\n\t\treturn err\n\t}\n\treturn release.PurgeAppIfTrashedAt(ctx, nil, nil, a, b, at, now)\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := "package console\n\nfunc (s *Server) sweep(ctx context.Context) error {\n" + c.src + "}\n"
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", src, 0)
			if err != nil {
				t.Fatalf("%v\n%s", err, src)
			}
			sites, problems := retireGuard(fset, "fixture.go", f)
			if len(sites) != 2 || c.ok != (len(problems) == 0) {
				t.Fatalf("sites %v problems %v, want ok %v:\n%s", sites, problems, c.ok, src)
			}
		})
	}

	// The account rules: DeleteAccount and ReapAccount on any receiver.
	for _, c := range []struct {
		name, src string
		ok        bool
	}{
		{"delete guarded", "\tif refusal, err := s.mediaAccountRetire(ctx, a); err != nil || refusal != \"\" {\n\t\treturn err\n\t}\n\treturn x.DeleteAccount(1, now)\n", true},
		{"delete on another receiver, unguarded", "\treturn st.reg.DeleteAccount(1, now)\n", false},
		{"reap then retire", "\tif err := st.ReapAccount(1, now); err != nil {\n\t\treturn err\n\t}\n\tretireReapedMedia(ctx, st, nil, a)\n\treturn nil\n", true},
		{"retire before the reap", "\tretireReapedMedia(ctx, st, nil, a)\n\treturn st.ReapAccount(1, now)\n", false},
		{"reap, no retire", "\treturn st.ReapAccount(1, now)\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := "package console\n\nfunc (s *Server) gone(ctx context.Context) error {\n" + c.src + "}\n"
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", src, 0)
			if err != nil {
				t.Fatalf("%v\n%s", err, src)
			}
			sites, problems := retireGuard(fset, "fixture.go", f)
			if len(sites) != 1 || c.ok != (len(problems) == 0) {
				t.Fatalf("sites %v problems %v, want ok %v:\n%s", sites, problems, c.ok, src)
			}
		})
	}
}
