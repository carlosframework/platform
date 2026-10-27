package console

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The billing lint tests (plans 6b, Global Constraints): the lock discipline,
// provider neutrality, the single outstanding predicate and the single
// recovery gate are properties of the source, so they are checked there.

// billingSourceFile is a billing file of this package: billing*.go and
// apibilling*.go, tests excluded.
func billingSourceFile(name string) bool {
	if strings.HasSuffix(name, "_test.go") {
		return false
	}
	return strings.HasPrefix(name, "billing") || strings.HasPrefix(name, "apibilling")
}

// parsePackageSources parses every non-test .go file of this package.
func parsePackageSources(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, name := range names {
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
		files[name] = f
	}
	return fset, files
}

func parsePlanted(t *testing.T, fset *token.FileSet, name, src string) map[string]*ast.File {
	t.Helper()
	f, err := parser.ParseFile(fset, name, "package console\n"+src, 0)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]*ast.File{name: f}
}

// exprText is a selector chain as written (s.billing.locks.lock).
func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprText(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		return exprText(x.Fun) + "()"
	}
	return "?"
}

func firstParamIsBillingHold(fd *ast.FuncDecl) bool {
	if fd.Type.Params == nil || len(fd.Type.Params.List) == 0 {
		return false
	}
	id, ok := fd.Type.Params.List[0].Type.(*ast.Ident)
	return ok && id.Name == "billingHold" && len(fd.Type.Params.List[0].Names) == 1
}

func anyParamIsBillingHold(fd *ast.FuncDecl) bool {
	if fd.Type.Params == nil {
		return false
	}
	for _, p := range fd.Type.Params.List {
		if id, ok := p.Type.(*ast.Ident); ok && id.Name == "billingHold" {
			return true
		}
	}
	return false
}

// billingLockFindings selects (a) every function in a billing file whose name
// ends in Locked and (b) every function anywhere with a billingHold parameter,
// and reports each one that does not take billingHold first or that takes the
// billing lock itself (holdBilling, syncSubscription, closeBillingProblem or
// s.billing.locks.lock). It returns the selected names and the findings.
func billingLockFindings(fset *token.FileSet, files map[string]*ast.File) (selected, findings []string) {
	for name, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			endsLocked := strings.HasSuffix(fd.Name.Name, "Locked")
			if !((billingSourceFile(name) && endsLocked) || anyParamIsBillingHold(fd)) {
				continue
			}
			selected = append(selected, fd.Name.Name)
			pos := fset.Position(fd.Pos()).String()
			if !firstParamIsBillingHold(fd) {
				findings = append(findings, pos+": "+fd.Name.Name+" does not take billingHold as its first parameter")
			}
			if fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "holdBilling", "syncSubscription", "closeBillingProblem":
					findings = append(findings, fset.Position(call.Pos()).String()+": "+fd.Name.Name+" calls "+sel.Sel.Name)
				case "lock":
					if strings.HasSuffix(exprText(sel.X), "billing.locks") {
						findings = append(findings, fset.Position(call.Pos()).String()+": "+fd.Name.Name+" takes s.billing.locks.lock")
					}
				}
				return true
			})
		}
	}
	sort.Strings(selected)
	sort.Strings(findings)
	return selected, findings
}

// TestBillingLockedHelpersNeverLock: every *Locked helper in a billing file,
// and every function taking a billingHold anywhere, takes the hold first and
// never takes the lock itself. The two 6a helpers migrated by 6b are named,
// and ensureLocked (a mailer helper in another file) is out of scope.
func TestBillingLockedHelpersNeverLock(t *testing.T) {
	fset, files := parsePackageSources(t)
	selected, findings := billingLockFindings(fset, files)
	for _, f := range findings {
		t.Error(f)
	}
	for _, want := range []string{"closeBillingProblemLocked", "endMissingSubscriptionLocked", "syncSubscriptionLocked", "refreshLocked",
		"allowanceLocked", "sendOpLocked", "finishOpLocked", "settleOpsLocked", "restoreCheckLocked"} {
		if !slices.Contains(selected, want) {
			t.Errorf("%s was not selected (selected: %v)", want, selected)
		}
	}
	if slices.Contains(selected, "ensureLocked") {
		t.Error("ensureLocked (not billing code) was selected")
	}
	// The check catches what it is for: a billing-file *Locked helper with no
	// hold, and one that takes the lock itself.
	planted := parsePlanted(t, fset, "billingplanted.go", `
func (s *Server) fooLocked(ctx int) {}
func (s *Server) barLocked(h billingHold) { s.holdBilling("x"); s.syncSubscription(nil, "", nil) }
func (s *Server) baz(x int, h billingHold) { defer s.billing.locks.lock("x")() }
`)
	_, got := billingLockFindings(fset, planted)
	if len(got) != 5 {
		t.Fatalf("planted findings = %d %v, want 5 (fooLocked no hold; barLocked holdBilling, syncSubscription; baz hold not first, locks.lock)", len(got), got)
	}
	// Outside billing files only the hold parameter selects.
	elsewhere := parsePlanted(t, fset, "mailer.go", `
func (m *mailer) ensureLocked() {}
`)
	if sel, got := billingLockFindings(fset, elsewhere); len(sel) != 0 || len(got) != 0 {
		t.Fatalf("a non-billing *Locked was selected: %v %v", sel, got)
	}
}

// billingHoldMintFindings reports every billingHold composite literal outside
// holdBilling: a hold built anywhere else is a hold nobody took.
func billingHoldMintFindings(fset *token.FileSet, files map[string]*ast.File) []string {
	var findings []string
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == "holdBilling" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.CompositeLit); ok {
					if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "billingHold" {
						findings = append(findings, fset.Position(lit.Pos()).String()+": "+fd.Name.Name+" builds a billingHold")
					}
				}
				return true
			})
		}
	}
	sort.Strings(findings)
	return findings
}

// TestBillingHoldMintedOnlyByHoldBilling: only holdBilling makes a
// billingHold, so every function that has one was handed a lock someone
// took (no forged billingHold{} for a deleted account).
func TestBillingHoldMintedOnlyByHoldBilling(t *testing.T) {
	fset, files := parsePackageSources(t)
	for _, f := range billingHoldMintFindings(fset, files) {
		t.Error(f)
	}
	planted := parsePlanted(t, fset, "billingplanted.go", `
func (s *Server) holdBilling(sqid string) (billingHold, func()) { return billingHold{sqid: sqid}, func() {} }
func (s *Server) forge() { s.closeBillingProblemLocked(billingHold{}, nil, nil, "", "", 0) }
`)
	if got := billingHoldMintFindings(fset, planted); len(got) != 1 || !strings.Contains(got[0], "forge") {
		t.Fatalf("planted findings = %v, want forge only", got)
	}
}

// beginOpCallers names every non-test function that calls BeginBillingOp.
func beginOpCallers(files map[string]*ast.File) []string {
	var callers []string
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "BeginBillingOp" {
						callers = append(callers, fd.Name.Name)
					}
				}
				return true
			})
		}
	}
	sort.Strings(callers)
	return callers
}

// TestBeginBillingOpOnlyFromSend: sendOpLocked is the one production
// writer of an operation, so its checks (provider time, the restore margin,
// a recorded start quantity) cover every operation the console sends.
func TestBeginBillingOpOnlyFromSend(t *testing.T) {
	fset, files := parsePackageSources(t)
	if got := beginOpCallers(files); !slices.Equal(got, []string{"sendOpLocked"}) {
		t.Fatalf("BeginBillingOp callers = %v, want [sendOpLocked]", got)
	}
	planted := parsePlanted(t, fset, "billingplanted.go", `
func (s *Server) sneak(op billingOp) { s.store.BeginBillingOp(op) }
`)
	if got := beginOpCallers(planted); !slices.Equal(got, []string{"sneak"}) {
		t.Fatalf("planted callers = %v", got)
	}
}

// providerStatusWords are the provider's own status words, which stay inside
// the adapter (Global Constraints: provider neutrality).
var providerStatusWords = regexp.MustCompile(`\b(active|trialing|past_due|incomplete|incomplete_expired|unpaid|canceled|paused)\b`)

func TestConsoleBillingHasNoProviderWords(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range names {
		if !billingSourceFile(name) {
			continue
		}
		checked++
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if m := providerStatusWords.FindString(line); m != "" {
				t.Errorf("%s:%d: provider status word %q: %s", name, i+1, m, strings.TrimSpace(line))
			}
		}
	}
	if checked < 6 {
		t.Fatalf("checked only %d billing files", checked)
	}
}

// TestOpOutstandingMatchesIndex: the partial unique index on
// billing_operations lists exactly the states opOutstanding is true for
// (Invariant 7).
func TestOpOutstandingMatchesIndex(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var ddl string
	if err := st.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'billing_operations_outstanding'`).Scan(&ddl); err != nil {
		t.Fatalf("index billing_operations_outstanding: %v", err)
	}
	m := regexp.MustCompile(`(?i)state\s+IN\s*\(([^)]*)\)`).FindStringSubmatch(ddl)
	if m == nil {
		t.Fatalf("index DDL has no state IN (...) list: %s", ddl)
	}
	var indexed []string
	for _, s := range strings.Split(m[1], ",") {
		indexed = append(indexed, strings.Trim(strings.TrimSpace(s), `'"`))
	}
	var predicate []string
	for _, s := range []string{opSending, opUnresolved, opPending, opApplied, opFailed, opAbandoned} {
		if opOutstanding(s) {
			predicate = append(predicate, s)
		}
	}
	sort.Strings(indexed)
	sort.Strings(predicate)
	if !slices.Equal(indexed, predicate) {
		t.Fatalf("index states %v, opOutstanding states %v", indexed, predicate)
	}
	if !slices.Equal(predicate, []string{opPending, opSending, opUnresolved}) {
		t.Fatalf("opOutstanding = %v, want sending, unresolved and pending", predicate)
	}
}

// sendGateFindings: in billing files, every function that sends (calls
// Provider.Send, or sendPreparedLocked, the one place a prepared request
// reaches the provider) also calls recoveryEligible, and sends from one call
// site, so no resend site exists outside the gate (Invariant 8).
// sendPreparedLocked itself is the send primitive, pinned by
// TestProviderWritesOnlyThroughTheReadyGate.
func sendGateFindings(fset *token.FileSet, files map[string]*ast.File) []string {
	var findings []string
	for name, f := range files {
		if !billingSourceFile(name) {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == "sendPreparedLocked" {
				continue
			}
			sends, gated := 0, false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					if fun.Sel.Name == "Send" || fun.Sel.Name == "sendPreparedLocked" {
						sends++
					}
					if fun.Sel.Name == "recoveryEligible" {
						gated = true
					}
				case *ast.Ident:
					if fun.Name == "recoveryEligible" {
						gated = true
					}
				}
				return true
			})
			pos := fset.Position(fd.Pos()).String()
			if sends > 0 && !gated {
				findings = append(findings, pos+": "+fd.Name.Name+" sends without recoveryEligible")
			}
			if sends > 1 {
				findings = append(findings, pos+": "+fd.Name.Name+" has more than one Send call site")
			}
		}
	}
	sort.Strings(findings)
	return findings
}

// TestRecoveryEligibleIsTheOnlyGate is a structural proxy: it proves no
// billing function sends without calling the gate, and that each has one
// Send site, not that the gate's answer is honoured. The behavioural tests
// prove that (TestNoResendAfterKeyLifetime, TestNoResendAfterPeriodMargin,
// TestFirstSendUnderSkewThenLateRecoveryRefused, TestFailedProbeSendsNothing,
// TestNoProviderTimeNoSend); a gate whose result is ignored fails them.
func TestRecoveryEligibleIsTheOnlyGate(t *testing.T) {
	fset, files := parsePackageSources(t)
	for _, f := range sendGateFindings(fset, files) {
		t.Error(f)
	}
	planted := parsePlanted(t, fset, "billingplanted.go", `
func (s *Server) resendAnyway(p int) { s.billing.cfg.Provider.Send(nil, p) }
func (s *Server) twice(p int) { recoveryEligible(p, p); s.billing.cfg.Provider.Send(nil, p); s.billing.cfg.Provider.Send(nil, p) }
func (s *Server) throughTheHelper(p int) { s.sendPreparedLocked(h, nil, p) }
`)
	if got := sendGateFindings(fset, planted); len(got) != 3 {
		t.Fatalf("planted findings = %v, want an ungated send, a double send and an ungated helper send", got)
	}
	// The gate is called by the code that sends: at least sendOpLocked and
	// finishOpLocked.
	gated := 0
	for name, f := range files {
		if !billingSourceFile(name) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && (fd.Name.Name == "sendOpLocked" || fd.Name.Name == "finishOpLocked") {
				gated++
			}
		}
	}
	if gated != 2 {
		t.Fatalf("sendOpLocked and finishOpLocked: found %d", gated)
	}
}

// passSourceWrites is every Send or PortalURL call in the pass files
// (billingpass.go): there must be none (Invariant 5).
func passSourceWrites(t *testing.T) []string {
	t.Helper()
	fset, files := parsePackageSources(t)
	var found []string
	for name, f := range files {
		if name != "billingpass.go" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Send" || sel.Sel.Name == "sendPreparedLocked" || sel.Sel.Name == "PortalURL") {
					found = append(found, fset.Position(call.Pos()).String()+": "+sel.Sel.Name)
				}
			}
			return true
		})
	}
	return found
}

// providerWriteFindings: every provider Send in the package, and every Send
// call in a billing file, is inside sendPreparedLocked, and
// sendPreparedLocked asks requireBillingReady before its one Send. So no
// billing write (an operation, a recovery's resend, a customer create, a
// Checkout create or expiry) reaches the provider while billing isn't ready,
// whichever handler or helper started it (plans 6b branch review; 6a's
// readiness). It answers the findings and how many sendPreparedLocked it
// saw.
func providerWriteFindings(fset *token.FileSet, files map[string]*ast.File) (findings []string, gates int) {
	for name, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			var sends []token.Pos
			ready := token.NoPos
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "Send":
					if billingSourceFile(name) || strings.HasSuffix(exprText(sel.X), "Provider") {
						sends = append(sends, call.Pos())
					}
				case "requireBillingReady":
					if ready == token.NoPos {
						ready = call.Pos()
					}
				}
				return true
			})
			pos := fset.Position(fd.Pos()).String()
			if fd.Name.Name == "sendPreparedLocked" {
				gates++
				if len(sends) != 1 || ready == token.NoPos || ready > sends[0] {
					findings = append(findings, pos+": sendPreparedLocked must call requireBillingReady before its one Send")
				}
				continue
			}
			for _, p := range sends {
				findings = append(findings, fset.Position(p).String()+": "+fd.Name.Name+" sends to the provider outside sendPreparedLocked")
			}
		}
	}
	sort.Strings(findings)
	return findings, gates
}

// TestProviderWritesOnlyThroughTheReadyGate is the readiness guard's
// structural half; the WhileNotReady tests in billingready_test.go are its
// behaviour.
func TestProviderWritesOnlyThroughTheReadyGate(t *testing.T) {
	fset, files := parsePackageSources(t)
	findings, gates := providerWriteFindings(fset, files)
	for _, f := range findings {
		t.Error(f)
	}
	if gates != 1 {
		t.Fatalf("sendPreparedLocked: found %d, want 1", gates)
	}
	for _, c := range []struct{ name, file, src string }{
		{"a billing-file Send", "billingplanted.go", `func (s *Server) direct(p int) { s.billing.cfg.Provider.Send(nil, p) }`},
		{"a provider Send elsewhere", "planted.go", `func (s *Server) elsewhere(p int) { cfg.Provider.Send(nil, p) }`},
		{"a gate that does not ask", "billingplanted.go", `func (s *Server) sendPreparedLocked(h billingHold, p int) { s.billing.cfg.Provider.Send(nil, p) }`},
		{"a gate that asks too late", "billingplanted.go", `func (s *Server) sendPreparedLocked(h billingHold, p int) { s.billing.cfg.Provider.Send(nil, p); s.requireBillingReady() }`},
	} {
		if got, _ := providerWriteFindings(fset, parsePlanted(t, fset, c.file, c.src)); len(got) != 1 {
			t.Errorf("%s: findings = %v, want one", c.name, got)
		}
	}
	ok := parsePlanted(t, fset, "billingplanted.go", `
func (s *Server) sendPreparedLocked(h billingHold, p int) { if err := s.requireBillingReady(); err != nil { return }; s.billing.cfg.Provider.Send(nil, p) }
`)
	ok["delivery.go"] = parsePlanted(t, fset, "delivery.go", `func (s *Server) mail() { s.consoleMail.Send(nil, "", "", "") }`)["delivery.go"]
	if got, n := providerWriteFindings(fset, ok); len(got) != 0 || n != 1 {
		t.Errorf("a well-formed gate and a mailer's Send: findings %v gates %d", got, n)
	}
}

// TestSeatChargeTargetIsTheOnlyQuantityPlanInSeats: the seat code computes a
// join's restore and charge only through seatJoinTarget, which refuses a
// charge for uncovered members (plans 6b branch review, Invariant 2, Call
// 11), so no second calculation in billingseats.go can charge past consent.
func TestSeatChargeTargetIsTheOnlyQuantityPlanInSeats(t *testing.T) {
	_, files := parsePackageSources(t)
	f, ok := files["billingseats.go"]
	if !ok {
		t.Fatal("billingseats.go not parsed")
	}
	var callers []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "quantityPlan" {
					callers = append(callers, fd.Name.Name)
				}
			}
			return true
		})
	}
	if !slices.Equal(callers, []string{"seatJoinTarget"}) {
		t.Fatalf("quantityPlan callers in billingseats.go = %v, want [seatJoinTarget]", callers)
	}
}
