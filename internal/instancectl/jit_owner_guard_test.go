package instancectl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The structural half of rule 4 (spec rev 3, "The invariant"; plan
// decision 6): a binary unit's jit drop-in agrees with the host's current
// registry owner before systemd may start or restart the unit, because
// jitOwnerGate runs first. This guard reads every non-test source in the
// package and judges every use of a systemctl:
//
//   - A direct start: a call of a function named Systemctl with a string
//     literal start verb among its arguments (startVerbs: start, restart,
//     try-restart and the reload-or- forms), with or without --no-block.
//     It must sit in a function in jitExemptStarters (with its reason), or
//     in one in jitGatedStarters where a gate call (jitOwnerGate,
//     restartGate, RestartGate) dominates it: the gate is in an earlier
//     statement of a block that encloses the start, and runs whenever that
//     statement does (not inside a nested block, an else branch, a loop
//     body or a func literal of it; an if's init or condition counts). A
//     gate only under a condition, followed by an unconditional start,
//     fails, as does a gate after the start or none at all.
//   - An indirect use: a Systemctl call that forwards an argument slice
//     (args...), whose verb the guard cannot read, or a Systemctl value
//     that is not called on the spot (a method value or field read bound
//     to a variable, passed on or stored), which can be called anywhere.
//     Each must sit in a function in jitForwardingSites, whose reason
//     says it forwards no start, or the guard fails.
//   - The owner (P1-1 ruling, item 4): hostOwner is called only by the
//     functions in jitOwnerReaders, so a start reads its owner through
//     claimHostOwner, which registers it. A gated starter calls
//     claimHostOwner itself, dominating each start as the gate must, and
//     defers its release; or it is in jitClaimHeldBy, which says who holds
//     the registration for it.
//     Each submission is judged on its own: the claim and a "defer
//     release()" of it dominate it, and the release is used by that defer
//     and nothing else (an explicit release, idempotent, would end the
//     registration early).
//   - Egress (jitHeldRestarters), per try-restart: the nearest earlier
//     gate in an enclosing block binds its release; release is not called
//     between that gate and the try-restart; release() follows the
//     try-restart in that block; and no return, break, continue or goto
//     lies between the gate and that release but the gate's own error
//     check (which holds nothing). A second try-restart after release()
//     fails.
//   - Verbs: a Systemctl call's verb (its first argument after the context
//     that is not a literal flag) must be a string literal, or the call is
//     an indirect use, allowed only in jitForwardingSites.
//   - Delegation (jitClaimDelegates; Astra branch review R3 P2-6): a gated
//     starter in jitClaimHeldBy because another function holds the
//     registration for it is referred to only by that holder, only as a
//     call, and each call passes the owner the holder's claimHostOwner
//     bound and is dominated, as a start would be, by that claim and by a
//     "defer release()" of it. A second caller, a method value, or the
//     dispatch moved ahead of the claim or its deferred release fails.
//     The call is synchronous (Astra branch review R4 P2): one in a go
//     statement, a deferred call or a func literal runs elsewhere or
//     later, outside the lifetime its place in the holder suggests, and
//     fails. The owner argument is the very variable the claim bound, by
//     go/types object identity, not by name: a shadowing variable of the
//     same name fails, and so does any later write to the claimed
//     variable in the holder: an assignment, inc/dec or address-taking of
//     it or of any field, element or dereference based on it (jitOwner is
//     a mutable struct; owner.App = "x" changes the owner as surely as
//     owner = other does). jitOwner has no pointer-receiver method, which
//     could write it through an implicit &owner (checked).
//
// A list entry whose function no longer does what it was listed for is a
// stale allowance and fails. Functions are named by receiver type and name
// ("Server.handleStart"), so a method elsewhere with the same name is not
// covered by accident.
//
// What it does not see: a systemctl reached through a value not named
// Systemctl at its source (the os/exec package called directly, say), or a
// gate whose own body does nothing. The runtime tests are the control;
// this is the guard. Fixtures under testdata/jit_owner_guard prove each
// rejection.
var (
	jitGatedStarters = map[string]bool{
		"Server.handleStart":            true,
		"Server.startGen":               true,
		"Server.handleSeed":             true,
		"Server.startOneShot":           true,
		"EgressAsserter.restartRunning": true,
	}
	jitExemptStarters = map[string]string{
		"Server.startRootfs":                 "rootfs units: their own R11 drop-in, decided from the rootfs manifest; no shared source",
		"Server.startRootfsCmd":              "rootfs cmd and tty units: as startRootfs",
		"Server.runRootfsProbe":              "the rootfs isolation probe: never gets jit (rule 3)",
		"Server.RunProbe":                    "the binary isolation probe: never gets jit (rule 3); not a binary instance unit",
		"Server.runGVisorProbe":              "the gVisor probe: never gets jit (rule 3)",
		"Server.assertGVisorUnit":            "starts the host's slice, not a unit",
		"Server.edgeFenceDeny":               "starts carlos-instances.slice, not a unit",
		"Server.fenceWithoutAddresses":       "starts carlos-instances.slice, not a unit",
		"ClaimUnits.start":                   "claim launches: out of scope; claimunit_effective refuses any MemoryDenyWriteExecute but yes",
		"demoSnapshotSupervisor.prepareDisk": "a demo snapshot's mount unit, not an instance unit",
		"demoSnapshotSupervisor.run":         "a demo snapshot unit, not an instance unit",
	}
	// jitForwardingSites: functions that forward or hand on a systemctl,
	// each verified to forward no start verb.
	jitForwardingSites = map[string]string{
		"Server.sandboxUnitsFor":            "list-units with its unit patterns appended; no start",
		"Server.managedHeldActive":          "list-units with its unit patterns appended; no start",
		"Server.allowResolvers":             "set-property --runtime carlos-instances.slice IPAddressAllow=; no start",
		"EgressAsserter.assertSliceLocked":  "set-property --runtime <slice> IPAddressAllow=; no start",
		"Server.applyWorkerSliceProperties": "sliceTierArgs: set-property of a worker slice's tier; no start",
		"Server.setTier":                    "hands s.Systemctl to sliceTierFor: set-property of the host slice's tier (sliceTierArgs); no start",
		"ClaimUnits.start":                  "hands u.Systemctl to sliceTier: set-property only; the function's own start is exempt (claims)",
		"Server.clearLegacyClaimLaunch":     "binds s.Systemctl into a ClaimUnits used for launchPaths and Gone (show, stop): no start",
		"Server.bindEgressFence":            "wraps the asserter's systemctl in MarkingSystemctl; the asserter's starts are restartRunning's, gated",
		"runWithClaim":                      "builds production's systemctl (systemd.Command(systemd.Systemctl, args...)) and wraps it in guardStarts; it starts nothing itself",
		"newHairpinResetServer":             "builds a systemctl for the hairpin reset's own Server; that path revokes the hairpin and starts nothing",
		"systemdEdgeMainPID":                "systemd.Command(systemd.Systemctl, show -p MainPID carlos-edge.service); no start",
	}
	jitGateCalls = map[string]bool{"jitOwnerGate": true, "restartGate": true, "RestartGate": true}
	// jitOwnerReaders: the only functions that may call hostOwner.
	jitOwnerReaders = map[string]string{
		"Server.claimHostOwner":    "the helper: the read and the registration are one step under the host's mutex",
		"Server.validateStagedExe": "gVisor bundles (ensureHostExeAt's gVisor arm, ocibundle) and root claim launches (ValidateStagedExe): no binary jit drop-in; a binary start validates through refuseStagedExe against its claimed owner",
	}
	// jitClaimHeldBy: gated starters that read no owner, and who holds the
	// registration for them.
	jitClaimHeldBy = map[string]string{
		"Server.startGen":               "called only by Server.handleStart, with the owner it claimed; handleStart's deferred release runs after startGen returns (jitClaimDelegates holds each call to that)",
		"EgressAsserter.restartRunning": "holds RestartGate's registration across each try-restart (jitHeldRestarters)",
	}
	// jitClaimDelegates: the jitClaimHeldBy entries whose registration
	// another function holds, and that function, the only one that may
	// refer to them (judged at each reference: judgeDelegation).
	jitClaimDelegates = map[string]string{"Server.startGen": "Server.handleStart"}
	jitHeldRestarters = map[string]bool{"EgressAsserter.restartRunning": true}
	jitClaimCalls     = map[string]bool{"claimHostOwner": true}
)

func TestBinaryUnitStartsPassTheJITOwnerGate(t *testing.T) {
	t.Run("package", func(t *testing.T) {
		files, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal(err)
		}
		var problems []string
		starters := map[string]bool{}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			problems = append(problems, scanJITStarts(t, name, starters)...)
		}
		problems = append(problems, jitOwnerPointerMethods(t, files)...)
		for fn := range jitGatedStarters {
			if !starters[fn] {
				problems = append(problems, "jitGatedStarters lists "+fn+", which starts nothing: drop it")
			}
		}
		for fn := range jitExemptStarters {
			if !starters[fn] {
				problems = append(problems, "jitExemptStarters lists "+fn+", which starts nothing: drop it")
			}
		}
		for fn := range jitForwardingSites {
			if !starters["indirect:"+fn] {
				problems = append(problems, "jitForwardingSites lists "+fn+", which forwards no systemctl: drop it")
			}
		}
		for fn := range jitOwnerReaders {
			if !starters["owner:"+fn] {
				problems = append(problems, "jitOwnerReaders lists "+fn+", which reads no owner: drop it")
			}
		}
		for fn := range jitClaimHeldBy {
			if !jitGatedStarters[fn] {
				problems = append(problems, "jitClaimHeldBy lists "+fn+", which is not a gated starter: drop it")
			}
		}
		for fn, holder := range jitClaimDelegates {
			if _, ok := jitClaimHeldBy[fn]; !ok {
				problems = append(problems, "jitClaimDelegates lists "+fn+", which jitClaimHeldBy does not: drop it")
			}
			if !starters["delegate:"+fn] {
				problems = append(problems, "jitClaimDelegates lists "+fn+", which "+holder+" never calls: drop it")
			}
		}
		sort.Strings(problems)
		for _, p := range problems {
			t.Error(p)
		}
	})
	for file, want := range map[string]string{
		"ungated.go":       "start without jitOwnerGate",
		"gatelate.go":      "jitOwnerGate after systemctl start",
		"unlisted.go":      "start in a function neither gated nor exempt",
		"variadic.go":      "systemctl call forwarding an argument slice, in a function not in jitForwardingSites",
		"localvar.go":      "systemctl value used other than by a call, in a function not in jitForwardingSites",
		"conditional.go":   "jitOwnerGate does not dominate systemctl start",
		"directowner.go":   "owner read outside claimHostOwner",
		"noclaim.go":       "start without claimHostOwner",
		"nodefer.go":       "claimHostOwner's release is not deferred before this start",
		"unheld.go":        "try-restart outside the gate's held registration",
		"earlyexit.go":     "leaves the gate's held registration without releasing it",
		"verbvar.go":       "systemctl call whose verb the guard cannot read",
		"releasefirst.go":  "claimHostOwner's release used other than by its defer",
		"deferlate.go":     "claimHostOwner's release is not deferred before this start",
		"secondrestart.go": "the gate's registration is released before the try-restart",
		"genearly.go":      "startGen dispatched where claimHostOwner does not dominate it",
		"gendeferlate.go":  "startGen dispatched before claimHostOwner's release is deferred",
		"gencaller.go":     "startGen referred to outside Server.handleStart",
		"genvalue.go":      "startGen used other than by a call",
		"genowner.go":      "startGen not handed the owner claimHostOwner registered",
		"gengo.go":         "startGen dispatched in a go statement",
		"gendefer.go":      "startGen dispatched by a deferred call",
		"genclosure.go":    "startGen dispatched inside a function literal",
		"genshadow.go":     "startGen handed a variable named owner that is not the one claimHostOwner bound",
		"genreassign.go":   "owner, which claimHostOwner bound for startGen, is reassigned",
		"genfield.go":      "owner, which claimHostOwner bound for startGen, has a field or element written (owner.App)",
	} {
		t.Run(file, func(t *testing.T) {
			got := scanJITStarts(t, filepath.Join("testdata", "jit_owner_guard", file), map[string]bool{})
			found := false
			for _, g := range got {
				found = found || strings.Contains(g, want)
			}
			if !found {
				t.Errorf("the guard did not report %q; it reported:\n%s", want, strings.Join(got, "\n"))
			}
		})
	}
}

// jitOwnerPointerMethods refuses a method of jitOwner with a pointer
// receiver: calling one on the claimed owner would change it through an
// implicit &owner, which judgeDelegation's write check, reading only
// syntax, cannot see.
func jitOwnerPointerMethods(t *testing.T, files []string) []string {
	t.Helper()
	var problems []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok || d.Recv == nil || len(d.Recv.List) == 0 {
				continue
			}
			if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok && id.Name == "jitOwner" {
					problems = append(problems, fset.Position(d.Pos()).String()+": jitOwner."+d.Name.Name+" has a pointer receiver; a call of it on the claimed owner would write it unseen by the delegation guard")
				}
			}
		}
	}
	return problems
}

// scanJITStarts judges every function and package-level value in one
// source, recording in starters each function that starts a unit.
func scanJITStarts(t *testing.T, name string, starters map[string]bool) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The file is checked alone, for its local scopes only: which variable
	// an identifier denotes (judgeDelegation's owner identity). Names from
	// other files and imports stay unresolved, and the errors that leaves
	// are dropped; a local variable's object is recorded all the same.
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Error: func(error) {}}
	_, _ = conf.Check(f.Name.Name, fset, []*ast.File{f}, info)
	var problems []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				problems = append(problems, judgeJITStarts(fset, info, funcKey(d), d.Body, starters)...)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, v := range vs.Values {
						problems = append(problems, judgeJITStarts(fset, info, vs.Names[0].Name, v, starters)...)
					}
				}
			}
		}
	}
	return problems
}

// funcKey names a function by its receiver's type and its name.
func funcKey(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	typ := d.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if idx, ok := typ.(*ast.IndexExpr); ok {
		typ = idx.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + d.Name.Name
	}
	return d.Name.Name
}

func judgeJITStarts(fset *token.FileSet, info *types.Info, fn string, body ast.Node, starters map[string]bool) []string {
	var problems []string
	var starts []jitStart
	var gates []token.Pos
	releases := map[string]bool{}     // claimHostOwner's release variables
	owners := map[types.Object]bool{} // claimHostOwner's owner variables
	var claimed []*ast.Ident          // the identifiers binding them
	var writes []ownerWrite           // assignments, inc/dec and address-takings
	var delegations []jitStart        // references to a jitClaimDelegates function
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		at := func() string { return fset.Position(n.Pos()).String() + " (" + fn + "): " }
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Rhs) == 1 && len(x.Lhs) == 4 {
				if c, ok := x.Rhs[0].(*ast.CallExpr); ok && jitClaimCalls[calleeName(c)] {
					if id, ok := x.Lhs[2].(*ast.Ident); ok && id.Name != "_" {
						releases[id.Name] = true
					}
					if id, ok := x.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
						if obj := info.ObjectOf(id); obj != nil {
							owners[obj] = true
						}
						claimed = append(claimed, id)
					}
				}
			}
			for _, l := range x.Lhs {
				writes = appendWrite(writes, l, "is reassigned")
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, l := range []ast.Expr{x.Key, x.Value} {
					writes = appendWrite(writes, l, "is reassigned")
				}
			}
		case *ast.IncDecStmt:
			writes = appendWrite(writes, x.X, "is reassigned")
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				writes = appendWrite(writes, x.X, "has its address taken")
			}
		case *ast.CallExpr:
			callee := calleeName(x)
			if jitGateCalls[callee] {
				gates = append(gates, x.Pos())
			}
			if callee == "hostOwner" {
				starters["owner:"+fn] = true
				if _, ok := jitOwnerReaders[fn]; !ok {
					problems = append(problems, at()+"owner read outside claimHostOwner (hostOwner in a function not in jitOwnerReaders)")
				}
			}
			if callee != "Systemctl" {
				break
			}
			if x.Ellipsis != token.NoPos {
				starters["indirect:"+fn] = true
				if _, ok := jitForwardingSites[fn]; !ok {
					problems = append(problems, at()+"systemctl call forwarding an argument slice, in a function not in jitForwardingSites")
				}
			} else if !literalVerb(x) {
				starters["indirect:"+fn] = true
				if _, ok := jitForwardingSites[fn]; !ok {
					problems = append(problems, at()+"systemctl call whose verb the guard cannot read (not a string literal), in a function not in jitForwardingSites")
				}
			}
			if startsAUnit(x) {
				starts = append(starts, jitStart{x, append([]ast.Node(nil), stack...)})
			}
		case *ast.Ident:
			if delegateNamed(x.Name) != "" {
				delegations = append(delegations, jitStart{nil, append([]ast.Node(nil), stack...)})
			}
		case *ast.SelectorExpr:
			if x.Sel.Name != "Systemctl" || len(stack) < 2 {
				break
			}
			if call, ok := stack[len(stack)-2].(*ast.CallExpr); ok && call.Fun == x {
				break
			}
			if isNilComparison(stack[len(stack)-2]) {
				break // s.Systemctl == nil reads no value that can be called
			}
			starters["indirect:"+fn] = true
			if _, ok := jitForwardingSites[fn]; !ok {
				problems = append(problems, at()+"systemctl value used other than by a call, in a function not in jitForwardingSites")
			}
		}
		return true
	})
	problems = append(problems, judgeDelegation(fset, info, fn, delegations, releases, owners, claimed, writes, starters)...)
	if len(starts) == 0 {
		return problems
	}
	starters[fn] = true
	if _, exempt := jitExemptStarters[fn]; exempt {
		return problems
	}
	if jitHeldRestarters[fn] {
		problems = append(problems, judgeHeldRestart(fset, fn, body, starts)...)
	}
	if _, held := jitClaimHeldBy[fn]; jitGatedStarters[fn] && !held {
		problems = append(problems, judgeClaim(fset, fn, body, starts, releases)...)
	}
	for _, st := range starts {
		at := fset.Position(st.call.Pos()).String() + " (" + fn + "): "
		switch {
		case !jitGatedStarters[fn]:
			problems = append(problems, at+"start in a function neither gated nor exempt (jitGatedStarters, jitExemptStarters)")
		case len(gates) == 0:
			problems = append(problems, at+"start without jitOwnerGate")
		case dominatedBy(st.stack, jitGateCalls):
		case gates[0] > st.call.Pos():
			problems = append(problems, at+"jitOwnerGate after systemctl start")
		default:
			problems = append(problems, at+"jitOwnerGate does not dominate systemctl start (a gate under a condition, in a loop body or a literal)")
		}
	}
	return problems
}

// delegateNamed is the jitClaimDelegates entry whose method is named name,
// or "".
func delegateNamed(name string) string {
	for fn := range jitClaimDelegates {
		if _, method, _ := strings.Cut(fn, "."); method == name {
			return fn
		}
	}
	return ""
}

// judgeDelegation judges each reference to a jitClaimDelegates function
// (each stack ends at the identifier; a declaration's own name is not a
// reference, as judgeJITStarts sees only bodies and values): it must sit in
// the delegate's holder and be the function of a call; that call must run
// where it stands (not in a go statement, a deferred call or a func
// literal), must pass the very variable the holder's claimHostOwner bound
// (go/types identity, so a shadow of the same name fails), and the claim
// and a "defer release()" of it must dominate it, as they would a start of
// the holder's own. In a holder that dispatches, the claimed variable is
// written by the claim alone: a later assignment or &owner fails, as the
// variable would no longer hold the owner registered.
func judgeDelegation(fset *token.FileSet, info *types.Info, fn string, refs []jitStart, releases map[string]bool, owners map[types.Object]bool, claimed []*ast.Ident, writes []ownerWrite, starters map[string]bool) []string {
	var problems []string
	dispatched := "" // the delegate the holder calls, if any
	for _, ref := range refs {
		id := ref.stack[len(ref.stack)-1].(*ast.Ident)
		delegate := delegateNamed(id.Name)
		holder := jitClaimDelegates[delegate]
		at := fset.Position(id.Pos()).String() + " (" + fn + "): " + id.Name + " "
		if fn != holder {
			problems = append(problems, at+"referred to outside "+holder+", which holds its registration (jitClaimDelegates)")
			continue
		}
		// The call's function is id itself or the selector s.<id>.
		i := len(ref.stack) - 2
		if sel, ok := ref.stack[i].(*ast.SelectorExpr); ok && sel.Sel == id {
			i--
		}
		call, ok := ref.stack[i].(*ast.CallExpr)
		if !ok || call.Fun != ref.stack[i+1] {
			problems = append(problems, at+"used other than by a call (a value of it can be called anywhere)")
			continue
		}
		starters["delegate:"+delegate] = true
		dispatched = id.Name
		passed, shadow := false, ""
		for _, a := range call.Args {
			aid, ok := a.(*ast.Ident)
			if !ok {
				continue
			}
			if obj := info.ObjectOf(aid); obj != nil && owners[obj] {
				passed = true
			}
			for _, c := range claimed {
				if c.Name == aid.Name {
					shadow = aid.Name
				}
			}
		}
		stack := ref.stack[:i+1]
		async := ""
		for j := len(stack) - 2; j >= 0 && async == ""; j-- {
			switch stack[j].(type) {
			case *ast.GoStmt:
				async = "dispatched in a go statement (it runs on its own goroutine, after the holder may have released the registration)"
			case *ast.DeferStmt:
				async = "dispatched by a deferred call (it runs as the holder returns, not where it stands)"
			case *ast.FuncLit:
				async = "dispatched inside a function literal (it runs when the literal is called, not where it stands)"
			}
		}
		switch {
		case async != "":
			problems = append(problems, at+async)
		case !passed && shadow != "":
			problems = append(problems, at+"handed a variable named "+shadow+" that is not the one claimHostOwner bound (a shadow)")
		case !passed:
			problems = append(problems, at+"not handed the owner claimHostOwner registered")
		case !dominatedBy(stack, jitClaimCalls):
			problems = append(problems, at+"dispatched where claimHostOwner does not dominate it")
		case !deferDominates(stack, releases):
			problems = append(problems, at+"dispatched before claimHostOwner's release is deferred (a defer of it must dominate the call)")
		}
	}
	if dispatched == "" {
		return problems
	}
	isClaim := map[*ast.Ident]bool{}
	for _, c := range claimed {
		isClaim[c] = true
	}
	for _, w := range writes {
		if obj := info.ObjectOf(w.base); obj != nil && owners[obj] && !isClaim[w.base] {
			problems = append(problems, fset.Position(w.at.Pos()).String()+" ("+fn+"): "+w.base.Name+", which claimHostOwner bound for "+dispatched+", "+w.what+" (it must hold the owner registered)")
		}
	}
	return problems
}

// ownerWrite is one place a function writes a variable, or could: base is
// the variable written (owner for owner, owner.Acct, owner.x[i] or
// *owner.p alike), at the whole expression written, what the kind of
// write.
type ownerWrite struct {
	base *ast.Ident
	at   ast.Expr
	what string
}

// appendWrite records e as written when it denotes a variable or a part of
// one: an identifier, or a field, index, slice or dereference whose base is
// one. A write to a part of the variable says so (a field of the owner
// changes the owner as surely as an assignment to it).
func appendWrite(writes []ownerWrite, e ast.Expr, what string) []ownerWrite {
	if e == nil {
		return writes
	}
	part := false
	for x := e; ; {
		switch y := x.(type) {
		case *ast.Ident:
			if y.Name == "_" {
				return writes
			}
			if part && what == "is reassigned" {
				what = "has a field or element written (" + types.ExprString(e) + ")"
			}
			return append(writes, ownerWrite{base: y, at: e, what: what})
		case *ast.ParenExpr:
			x = y.X
			continue
		case *ast.SelectorExpr:
			x = y.X
		case *ast.IndexExpr:
			x = y.X
		case *ast.IndexListExpr:
			x = y.X
		case *ast.SliceExpr:
			x = y.X
		case *ast.StarExpr:
			x = y.X
		default:
			return writes
		}
		part = true
	}
}

// isNilComparison reports whether n is a comparison with nil.
func isNilComparison(n ast.Node) bool {
	b, ok := n.(*ast.BinaryExpr)
	if !ok || (b.Op != token.EQL && b.Op != token.NEQ) {
		return false
	}
	for _, side := range []ast.Expr{b.X, b.Y} {
		if id, ok := side.(*ast.Ident); ok && id.Name == "nil" {
			return true
		}
	}
	return false
}

// jitStart is one systemctl submission and the nodes enclosing it.
type jitStart struct {
	call  *ast.CallExpr
	stack []ast.Node
}

// judgeClaim holds each submission of a gated starter that reads its own
// owner to claimHostOwner's registration: the claim dominates it, and so
// does a "defer release()" of that claim, so the registration is held
// when systemctl is asked. The release is used by that defer and nothing
// else: an explicit call (release is idempotent) ends the registration
// before the deferred one runs, and a release passed on can be called
// anywhere.
func judgeClaim(fset *token.FileSet, fn string, body ast.Node, starts []jitStart, releases map[string]bool) []string {
	var problems []string
	for _, st := range starts {
		at := fset.Position(st.call.Pos()).String() + " (" + fn + "): "
		switch {
		case len(releases) == 0:
			problems = append(problems, at+"start without claimHostOwner (the owner must be read and registered through it, or the function listed in jitClaimHeldBy)")
		case !dominatedBy(st.stack, jitClaimCalls):
			problems = append(problems, at+"claimHostOwner does not dominate systemctl start")
		case !deferDominates(st.stack, releases):
			problems = append(problems, at+"claimHostOwner's release is not deferred before this start (a defer of it must dominate the start)")
		}
	}
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		id, ok := n.(*ast.Ident)
		if !ok || !releases[id.Name] || len(stack) < 2 {
			return true
		}
		switch p := stack[len(stack)-2].(type) {
		case *ast.AssignStmt:
			for _, l := range p.Lhs {
				if l == id {
					return true // the claim binding it
				}
			}
		case *ast.CallExpr:
			if p.Fun == id && len(stack) >= 3 {
				if d, ok := stack[len(stack)-3].(*ast.DeferStmt); ok && d.Call == p {
					return true
				}
			}
		}
		problems = append(problems, fset.Position(id.Pos()).String()+" ("+fn+"): claimHostOwner's release used other than by its defer (an explicit call ends the registration early)")
		return true
	})
	return problems
}

// deferDominates reports whether a "defer r()", r in names, runs before
// the node at the top of stack on every path that reaches it: a statement
// of an enclosing block, before the one that holds the node. The walk stops
// at a func literal.
func deferDominates(stack []ast.Node, names map[string]bool) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		var list []ast.Stmt
		switch b := stack[i].(type) {
		case *ast.FuncLit:
			return false
		case *ast.BlockStmt:
			list = b.List
		case *ast.CaseClause:
			list = b.Body
		case *ast.CommClause:
			list = b.Body
		default:
			continue
		}
		for _, stmt := range list {
			if stmt == stack[i+1] {
				break
			}
			if d, ok := stmt.(*ast.DeferStmt); ok && len(d.Call.Args) == 0 {
				if id, ok := d.Call.Fun.(*ast.Ident); ok && names[id.Name] {
					return true
				}
			}
		}
	}
	return false
}

// judgeHeldRestart holds each egress try-restart to a gate registration:
// the nearest earlier statement of an enclosing block binds the gate's
// release ("release, err := gate"); release is not called between that
// gate and the try-restart (anywhere, a nested block included); a
// "release()" statement follows the try-restart in that block; and nothing
// between the gate and that release leaves the block but the gate's own
// error check, right after it, which holds nothing. A second try-restart
// after release() therefore fails: its nearest gate's registration has
// already ended.
func judgeHeldRestart(fset *token.FileSet, fn string, body ast.Node, starts []jitStart) []string {
	var problems []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			problems = append(problems, p)
		}
	}
	for _, st := range starts {
		at := fset.Position(st.call.Pos()).String() + " (" + fn + "): "
		block, g, k, rel := heldGate(st.stack)
		if block == nil {
			add(at + "try-restart outside the gate's held registration (want release, err := gate; try-restart; release())")
			continue
		}
		gate := block.List[g]
		ast.Inspect(body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) != 0 {
				return true
			}
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == rel && c.Pos() > gate.End() && c.Pos() < st.call.Pos() {
				add(fset.Position(c.Pos()).String() + " (" + fn + "): the gate's registration is released before the try-restart at " + fset.Position(st.call.Pos()).String())
			}
			return true
		})
		end := -1
		for i := k + 1; i < len(block.List); i++ {
			if isCallOf(block.List[i], rel) {
				end = i
				break
			}
		}
		if end < 0 {
			add(at + "the gate's held registration is not released after this try-restart in its block (want release() after it)")
			end = len(block.List)
		}
		for i := g + 1; i < end; i++ {
			if i == g+1 && isErrCheck(block.List[i]) {
				continue
			}
			if leaves(block.List[i]) {
				add(fset.Position(block.List[i].Pos()).String() + " (" + fn + "): a path leaves the gate's held registration without releasing it")
			}
		}
	}
	return problems
}

// heldGate finds, for the node at the top of stack, the nearest gate
// statement that binds a release ("release, err := gate(...)") earlier in
// an enclosing block: the block, the gate's index, the index of the
// statement holding the node, and the release's name. block is nil when
// there is none; the walk stops at a func literal.
func heldGate(stack []ast.Node) (block *ast.BlockStmt, g, k int, rel string) {
	for i := len(stack) - 2; i >= 0; i-- {
		if _, ok := stack[i].(*ast.FuncLit); ok {
			return nil, 0, 0, ""
		}
		b, ok := stack[i].(*ast.BlockStmt)
		if !ok {
			continue
		}
		k := -1
		for j, stmt := range b.List {
			if stmt == stack[i+1] {
				k = j
				break
			}
		}
		for j := k - 1; j >= 0; j-- {
			as, ok := b.List[j].(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 2 || len(as.Rhs) != 1 {
				continue
			}
			c, ok := as.Rhs[0].(*ast.CallExpr)
			if !ok || !jitGateCalls[calleeName(c)] {
				continue
			}
			if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
				return b, j, k, id.Name
			}
		}
	}
	return nil, 0, 0, ""
}

// isCallOf reports whether stmt is the statement "name()".
func isCallOf(stmt ast.Stmt, name string) bool {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	c, ok := es.X.(*ast.CallExpr)
	if !ok || len(c.Args) != 0 {
		return false
	}
	id, ok := c.Fun.(*ast.Ident)
	return ok && id.Name == name
}

// stmtStarts reports whether stmt holds a Systemctl start call outside a
// func literal.
func stmtStarts(stmt ast.Stmt) bool {
	found := false
	ast.Inspect(stmt, func(n ast.Node) bool {
		if found {
			return false
		}
		switch c := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			found = calleeName(c) == "Systemctl" && startsAUnit(c)
		}
		return true
	})
	return found
}

// isErrCheck reports whether stmt is "if err != nil { ... }".
func isErrCheck(stmt ast.Stmt) bool {
	ifs, ok := stmt.(*ast.IfStmt)
	if !ok || ifs.Init != nil {
		return false
	}
	b, ok := ifs.Cond.(*ast.BinaryExpr)
	if !ok || b.Op != token.NEQ {
		return false
	}
	x, xok := b.X.(*ast.Ident)
	y, yok := b.Y.(*ast.Ident)
	return xok && yok && x.Name == "err" && y.Name == "nil"
}

// leaves reports whether stmt holds a return or a branch statement outside
// a func literal.
func leaves(stmt ast.Stmt) bool {
	found := false
	ast.Inspect(stmt, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt, *ast.BranchStmt:
			found = true
		}
		return !found
	})
	return found
}

// dominatedBy reports whether a call named in names runs before the node
// at the top of stack on every path that reaches it: some block enclosing
// the node has, before the statement that holds the node, a statement
// that makes such a call unconditionally (unconditionalCall). The walk
// stops at a func literal: a literal runs when it is called, not where it
// stands.
func dominatedBy(stack []ast.Node, names map[string]bool) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		var list []ast.Stmt
		switch b := stack[i].(type) {
		case *ast.FuncLit:
			return false
		case *ast.BlockStmt:
			list = b.List
		case *ast.CaseClause:
			list = b.Body
		case *ast.CommClause:
			list = b.Body
		default:
			continue
		}
		for _, stmt := range list {
			if stmt == stack[i+1] {
				break
			}
			if unconditionalCall(stmt, names) {
				return true
			}
		}
	}
	return false
}

// unconditionalCall reports whether stmt makes a call named in names
// whenever it runs: in a simple statement, or in an if's init or condition
// or a switch's init or tag. Nested blocks, else branches, loop bodies and
// func literals do not count.
func unconditionalCall(stmt ast.Stmt, names map[string]bool) bool {
	var parts []ast.Node
	switch x := stmt.(type) {
	case *ast.ExprStmt, *ast.AssignStmt, *ast.DeclStmt:
		parts = []ast.Node{x}
	case *ast.IfStmt:
		parts = []ast.Node{x.Init, x.Cond}
	case *ast.SwitchStmt:
		parts = []ast.Node{x.Init, x.Tag}
	}
	found := false
	for _, p := range parts {
		if p == nil {
			continue
		}
		ast.Inspect(p, func(n ast.Node) bool {
			if found {
				return false
			}
			switch c := n.(type) {
			case *ast.FuncLit, *ast.BlockStmt:
				return false
			case *ast.CallExpr:
				if names[calleeName(c)] {
					found = true
				}
			}
			return true
		})
	}
	return found
}

// literalVerb reports whether a Systemctl call's verb, its first argument
// after the context that is not a literal flag ("--no-block"), is a string
// literal the guard can read. A call with no such argument has none.
func literalVerb(call *ast.CallExpr) bool {
	for _, a := range call.Args[min(1, len(call.Args)):] {
		lit, ok := a.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		if v, err := strconv.Unquote(lit.Value); err != nil || !strings.HasPrefix(v, "-") {
			return err == nil
		}
	}
	return true
}

// startsAUnit reports whether a Systemctl call has a start verb as a
// string literal argument.
func startsAUnit(call *ast.CallExpr) bool {
	for _, a := range call.Args {
		lit, ok := a.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		if v, err := strconv.Unquote(lit.Value); err == nil && startVerbs[v] {
			return true
		}
	}
	return false
}
