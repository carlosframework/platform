package console

// The structural role gate (spec §3b). Every /api/cli/ door names the roles
// that may reach it AT REGISTRATION, and a service principal that lacks the
// role is refused before the handler runs.
//
// The order is: bearer -> principal (401) -> role (403) -> scope (404) ->
// budget (429) -> handler. Role BEFORE scope is deliberate. A role refusal
// reads neither the account segment nor the database, so it is a constant
// function of the door and the caller's own role — identical whether the
// named account exists, belongs to someone else, or belongs to the caller.
// There is nothing in it to leak. Checking scope first would instead make the
// pair of answers a membership oracle: 404 for an account you do not hold,
// 403 for one you do.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// mintDoors and fleetDoors are the two families no role may ever reach.
// Listed as substrings of the registered pattern, because that is the shape
// the table is keyed on. /api/cli/services/ has no doors yet — the services
// API is a later task — so that entry is a standing guard rather than a live
// assertion: the day those doors appear, they appear closed or this fails.
var (
	mintDoors  = []string{"/instance-token", "/api/cli/services/"}
	fleetDoors = []string{"/api/cli/fleets/"}
)

// closedDoors is the exact set of /api/cli/ patterns registered with the zero
// Set — the Set that permits nothing, including admin.
//
// The list is spelled out rather than derived, and asserted as an EQUALITY,
// because the two ways of getting this wrong pull in opposite directions. A
// door that forgot to name its roles must fail (it would be an accidental
// zero Set, unreachable by every credential, and silently so). A door that
// must be shut but is not must fail too (it would be an escalation path).
// Only an equality catches both; "no empty Sets" catches neither, and "these
// are empty" catches only the first.
var closedDoors = []string{
	// A credential may never mint a credential, including itself. This is
	// the escalation cut of spec §3.
	"POST /api/cli/apps/{account}/{app}/instance-token",
	// Enrolling a BOX into a fleet, and rotating or detaching one, is a
	// human act with a machine's credentials as its output. Same cut.
	"POST /api/cli/fleets/{account}/new",
	"GET /api/cli/fleets/{account}",
	"POST /api/cli/fleets/{account}/{fleet}/boxes",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/rotate",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/detach",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/tags",
}

// TestEveryCLIDoorNamesItsRoles is the default-deny guarantee for the
// /api/cli/ half. A door registered with plain mux.HandleFunc would not
// appear in cliRoles at all; a door registered with an accidental empty Set
// is unreachable by every service principal. Both are failures worth catching
// at build time rather than in production.
func TestEveryCLIDoorNamesItsRoles(t *testing.T) {
	s := newConsoleFixture(t).srv

	var empty []string
	for pattern, set := range s.cliRoles {
		if set.Empty() {
			empty = append(empty, pattern)
		}
	}
	sort.Strings(empty)
	wantClosed := append([]string(nil), closedDoors...)
	sort.Strings(wantClosed)
	if !reflect.DeepEqual(empty, wantClosed) {
		t.Errorf("doors registered with an empty role set:\n got %q\nwant %q\n"+
			"An unexpected empty Set is a door nobody can reach; a missing one is a door that should be shut and is not.",
			empty, wantClosed)
	}

	registered := registeredCLIPatterns(t)
	for _, pattern := range registered {
		if _, ok := s.cliRoles[pattern]; !ok {
			t.Errorf("%s: registered without going through cliRoute", pattern)
		}
	}
	if len(s.cliRoles) != len(registered) {
		t.Errorf("cliRoles holds %d doors, the source registers %d — the two must be the same set",
			len(s.cliRoles), len(registered))
	}
}

// TestNoRoleReachesAMintOrFleetDoor is the escalation cut: a credential must
// never be able to mint or rotate a credential — including itself — and must
// never enrol a box.
func TestNoRoleReachesAMintOrFleetDoor(t *testing.T) {
	s := newConsoleFixture(t).srv
	for pattern, set := range s.cliRoles {
		for _, closed := range append(append([]string{}, mintDoors...), fleetDoors...) {
			if !strings.Contains(pattern, closed) {
				continue
			}
			for _, r := range svcrole.All() {
				if set.Permits(r) {
					t.Errorf("%s is reachable by role %q; mint and fleet doors must be closed to every role", pattern, r)
				}
			}
		}
	}
}

// exemptFromLegacyPin names doors that permit `instance` DELIBERATELY as new
// access rather than as legacy reach, and so must not be pinned by
// TestInstanceRoleMatchesTodaysAppTokenReach.
//
// GET /api/cli/apps is the only one. It is scope-scoped rather than
// role-gated (spec §3a-i): its answer is the caller's OWN binding, nothing
// else, so every role may ask it. An app token cannot reach it today — the
// handler goes through cliUser and answers 401 — so listing it in `want`
// below would make that map lie about what legacy reach is.
var exemptFromLegacyPin = map[string]bool{
	"GET /api/cli/apps": true,
}

// TestInstanceRoleMatchesTodaysAppTokenReach is the compatibility pin of spec
// §5. kind='app' tokens today reach the instance verbs AND domains AND logs —
// titogo's router re-attaches every hostname on every reload pass with its
// CARLOS_INSTANCE_TOKEN. A tidy `instance` role meaning "the instance verbs"
// would 403 that router on the next console deploy.
//
// If this test fails because a door moved, that is the point: decide
// deliberately, then update BOTH this list and the role table.
func TestInstanceRoleMatchesTodaysAppTokenReach(t *testing.T) {
	want := map[string]bool{
		"PUT /api/cli/apps/{account}/{app}/instances-manifest":  true,
		"GET /api/cli/apps/{account}/{app}/instances":           true,
		"POST /api/cli/apps/{account}/{app}/instances":          true,
		"GET /api/cli/apps/{account}/{app}/instances/{host}":    true,
		"PATCH /api/cli/apps/{account}/{app}/instances/{host}":  true,
		"DELETE /api/cli/apps/{account}/{app}/instances/{host}": true,
		"GET /api/cli/apps/{account}/{app}/domains":             true,
		"POST /api/cli/apps/{account}/{app}/domains":            true,
		"DELETE /api/cli/apps/{account}/{app}/domains/{host}":   true,
		"GET /api/cli/apps/{account}/{app}/logs":                true,
	}
	s := newConsoleFixture(t).srv
	got := map[string]bool{}
	for pattern, set := range s.cliRoles {
		if set.Permits(svcrole.Instance) && !exemptFromLegacyPin[pattern] {
			got[pattern] = true
		}
	}
	for p := range want {
		if !got[p] {
			t.Errorf("%s: role instance does not reach it, but an app token does today", p)
		}
	}
	for p := range got {
		if !want[p] {
			t.Errorf("%s: role instance reaches it, but an app token does not today — widening the legacy role", p)
		}
	}
}

// registeredCLIPatterns reads the package's own source rather than the mux,
// because http.ServeMux cannot be enumerated. The check it enables is worth
// the unusual shape: it catches a door added tomorrow with plain
// mux.HandleFunc, which is the exact way default-deny would be lost.
func registeredCLIPatterns(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("authcli.go")
	if err != nil {
		t.Fatalf("read authcli.go: %v", err)
	}
	var out []string
	for _, line := range strings.Split(string(src), "\n") {
		if !strings.Contains(line, "/api/cli/") {
			continue
		}
		if strings.Contains(line, "s.mux.HandleFunc(") {
			t.Errorf("door registered with mux.HandleFunc, bypassing the role gate:\n  %s", strings.TrimSpace(line))
			continue
		}
		if !strings.Contains(line, "s.cliRoute(") {
			continue
		}
		// The pattern is the first quoted string on the line.
		i := strings.Index(line, `"`)
		if i < 0 {
			continue
		}
		j := strings.Index(line[i+1:], `"`)
		if j < 0 {
			continue
		}
		out = append(out, line[i+1:i+1+j])
	}
	if len(out) < 40 {
		t.Fatalf("found only %d cliRoute patterns; the parser is broken, not the code", len(out))
	}
	return out
}

// TestAuthCLIFamilyResolvesOnlyPersons is the OTHER half of default-deny.
// The /auth/cli/ handlers — whoami, revoke, tokens/revoke, accounts (which
// creates an ACCOUNT) — sit outside cliRoute and need no role bindings,
// because every one of them that reads a bearer at all gates on cliUser,
// which answers only for a person's token. That is currently true by
// construction; this makes it true by test, so the day someone reaches for
// CLIPrincipal over there the build says so.
func TestAuthCLIFamilyResolvesOnlyPersons(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parse package: %v", err)
	}
	pkg, ok := pkgs["console"]
	if !ok {
		t.Fatal("package console not found by the parser")
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range pkg.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name != nil && fd.Body != nil {
				funcs[fd.Name.Name] = fd
			}
		}
	}
	reg, ok := funcs["registerCLIRoutes"]
	if !ok {
		t.Fatal("registerCLIRoutes not found; this test is reading the wrong package")
	}

	var named []string
	ast.Inspect(reg.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "HandleFunc" || len(call.Args) != 2 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			t.Errorf("mux.HandleFunc at %s: pattern is not a string literal, so this test cannot classify it",
				fset.Position(call.Pos()))
			return true
		}
		pattern, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Errorf("mux.HandleFunc at %s: unquote %s: %v", fset.Position(call.Pos()), lit.Value, err)
			return true
		}
		if strings.Contains(pattern, "/api/cli/") {
			t.Errorf("%s: registered with mux.HandleFunc, bypassing the role gate", pattern)
			return true
		}
		switch h := call.Args[1].(type) {
		case *ast.SelectorExpr:
			named = append(named, h.Sel.Name)
			assertResolvesOnlyPersons(t, fset, pattern, funcs[h.Sel.Name])
		case *ast.Ident:
			named = append(named, h.Name)
			assertResolvesOnlyPersons(t, fset, pattern, funcs[h.Name])
		case *ast.FuncLit:
			assertBodyResolvesOnlyPersons(t, fset, pattern, h.Body)
		default:
			t.Errorf("%s: handler is neither a named function nor a literal; this test cannot see inside it", pattern)
		}
		return true
	})
	if len(named) < 8 {
		t.Fatalf("found only %d named non-/api/cli/ handlers; the walker is broken, not the code", len(named))
	}

	// The positive half: the three doors of the family that DO read a
	// bearer must read it through cliUser. Without this the test above
	// would still pass if a handler stopped authenticating altogether.
	for _, name := range []string{"handleCLIWhoami", "handleCLIRevoke", "handleCLINewAccount"} {
		fd, ok := funcs[name]
		if !ok {
			t.Errorf("%s: not found in the package", name)
			continue
		}
		if !callsSelector(fd.Body, "cliUser") {
			t.Errorf("%s: does not go through cliUser; a bearer-reading /auth/cli/ door must", name)
		}
	}
}

// assertResolvesOnlyPersons is assertBodyResolvesOnlyPersons with the lookup
// of a named handler folded in.
func assertResolvesOnlyPersons(t *testing.T, fset *token.FileSet, what string, fd *ast.FuncDecl) {
	t.Helper()
	if fd == nil {
		t.Errorf("%s: handler function not found in the package", what)
		return
	}
	assertBodyResolvesOnlyPersons(t, fset, what, fd.Body)
}

// assertBodyResolvesOnlyPersons fails if a handler outside /api/cli/ resolves
// a bearer by any route other than cliUser. CLIPrincipal answers for a
// SERVICE credential and CLITokenAddress is the raw resolver cliUser wraps;
// a handler over here calling either one has stopped being person-only, and
// that is precisely the drift this catches.
func assertBodyResolvesOnlyPersons(t *testing.T, fset *token.FileSet, what string, body *ast.BlockStmt) {
	t.Helper()
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "CLIPrincipal", "CLITokenAddress", "principalFrom":
			t.Errorf("%s: resolves a bearer through %s at %s — the /auth/cli/ family must go through cliUser, which answers only for a person",
				what, sel.Sel.Name, fset.Position(sel.Pos()))
		}
		return true
	})
}

// callsSelector reports whether body calls something named name.
func callsSelector(body *ast.BlockStmt, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if fn.Sel.Name == name {
				found = true
			}
		case *ast.Ident:
			if fn.Name == name {
				found = true
			}
		}
		return true
	})
	return found
}

// TestRoleRefusalIsConstantAcrossAccounts is the reason role is checked
// before scope. The same credential at the same door gets the SAME BYTES
// whether the account segment names its own account, an account that belongs
// to someone else, or an account that does not exist at all. Were scope
// checked first, the 404/403 pair would answer "are you a member of this?"
// for any account an attacker cared to name.
func TestRoleRefusalIsConstantAcrossAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	// A publish credential at an OPERATE door.
	tok := serviceToken(t, fx.st, OpsAccountID, "shipper", "kass", svcrole.Publish)

	var bodies []string
	for _, acct := range []string{fx.sqid, "cdef", "zzzz"} {
		status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/"+acct+"/kass/config", tok)
		if status != http.StatusForbidden {
			t.Fatalf("publish credential on the config door of %q = %d %s, want 403", acct, status, body)
		}
		bodies = append(bodies, body)
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Errorf("role refusal differs by account:\n own: %s\nother: %s", bodies[0], bodies[i])
		}
	}
	if !strings.Contains(bodies[0], "publish") || !strings.Contains(bodies[0], "operate") {
		t.Errorf("403 body = %s; it should name the role held and the role the door needs", bodies[0])
	}
}

// TestServiceRoleReachesTheDoorItNames: the gate lets a credential through
// when its role is on the door. It is asserted as "not 403" rather than as a
// success code on purpose — at this task the handlers still resolve their
// caller through cliUser, so a service principal that passes the gate then
// meets the handler's own 401. Wiring the principal into the handlers is the
// next task; the gate's job here is only to not refuse.
func TestServiceRoleReachesTheDoorItNames(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "runner", "kass", svcrole.Operate)
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/config", tok); status == http.StatusForbidden {
		t.Fatalf("operate credential on the config door = 403 %s, want the gate to pass it", body)
	}
}

// TestAdminIsRefusedAtAClosedDoor proves the escalation cut end to end, not
// just in the table. Admin is the union of every role, so it is the one
// credential most likely to slip through a door that named no roles — and
// the zero Set has to refuse it too, or "forgot to name a role" would read
// as "admin-only" rather than as the closure it is.
func TestAdminIsRefusedAtAClosedDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin)
	if status, body := postRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/instance-token",
		map[string]string{}, tok); status != http.StatusForbidden {
		t.Fatalf("admin credential minting a token = %d %s, want 403", status, body)
	}
	if status, body := postRaw(t, fx.ts.URL+"/api/cli/fleets/"+fx.sqid+"/new",
		map[string]string{"name": "edge"}, tok); status != http.StatusForbidden {
		t.Fatalf("admin credential enrolling a fleet = %d %s, want 403", status, body)
	}
}

// TestPersonNeverMeetsTheRoleGate: a person's authority is their membership
// set, evaluated per request by the handler. The role gate is for service
// principals only and must be invisible to a human at a terminal — including
// at the doors only `admin` reaches.
func TestPersonNeverMeetsTheRoleGate(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := cliToken(t, fx, "paul@keymail.dev", "code-role-gate-person")
	for _, u := range []string{
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/ledgers",
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/config",
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/store",
	} {
		if status, body := getRaw(t, u, tok); status == http.StatusForbidden {
			t.Errorf("person at %s = 403 %s; the role gate must not see a person at all", u, body)
		}
	}
}

// TestCLIRouteUnauthorizedMatchesCLIUser: the gate's 401 and cliUser's 401
// are the SAME BYTES. If they differed, "this bearer is a service credential
// at a person's door" would be distinguishable from "this bearer does not
// exist" — which is exactly the property the service-principal model exists
// to hold.
func TestCLIRouteUnauthorizedMatchesCLIUser(t *testing.T) {
	fx := newConsoleFixture(t)
	// /auth/cli/whoami is cliUser's own door; /api/cli/apps is cliRoute's.
	userStatus, userBody := getRaw(t, fx.ts.URL+"/auth/cli/whoami", "not-a-token")
	routeStatus, routeBody := getRaw(t, fx.ts.URL+"/api/cli/apps", "not-a-token")
	if userStatus != http.StatusUnauthorized || routeStatus != http.StatusUnauthorized {
		t.Fatalf("whoami = %d, apps = %d; want 401 from both", userStatus, routeStatus)
	}
	if userBody != routeBody {
		t.Errorf("401 bodies differ:\ncliUser:  %s\ncliRoute: %s", userBody, routeBody)
	}
	// A revoked service credential is the same answer as a fabricated one.
	tok := serviceToken(t, fx.st, OpsAccountID, "gone", "kass", svcrole.Publish)
	if err := fx.st.RevokeServicePrincipal(OpsAccountID, "gone", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/apps", tok); status != http.StatusUnauthorized || body != routeBody {
		t.Errorf("revoked service credential = %d %s, want the fabricated-token 401 %s", status, body, routeBody)
	}
}

// TestPrincipalReachesTheHandler: cliRoute resolves the bearer once and hands
// the result down the request context, so the handler's own resolution (Task
// 4's collapse of apiInstancePrincipal) needs no second database read. The
// probe door is registered on this fixture's own server, which is why it does
// not disturb the coverage tests above.
func TestPrincipalReachesTheHandler(t *testing.T) {
	fx := newConsoleFixture(t)
	got := make(chan Principal, 1)
	fx.srv.cliRoute("GET /api/cli/probe", svcrole.Allow(svcrole.Publish),
		func(w http.ResponseWriter, r *http.Request) {
			p, ok := principalFrom(r.Context())
			if !ok {
				t.Error("principalFrom: no principal on a cliRoute request")
			}
			got <- p
			w.WriteHeader(http.StatusNoContent)
		})

	tok := serviceToken(t, fx.st, OpsAccountID, "shipper", "kass", svcrole.Publish)
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/probe", tok); status != http.StatusNoContent {
		t.Fatalf("probe = %d %s, want 204", status, body)
	}
	p := <-got
	if p.Kind != PrincipalService || p.Role != svcrole.Publish || p.Name != "shipper" ||
		p.App != "kass" || p.AccountID != OpsAccountID {
		t.Errorf("principal = %+v, want the shipper service principal", p)
	}

	person := cliToken(t, fx, "paul@keymail.dev", "code-role-gate-probe")
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/probe", person); status != http.StatusNoContent {
		t.Fatalf("probe as a person = %d %s, want 204", status, body)
	}
	p = <-got
	if p.Kind != PrincipalUser || p.Address != "paul@keymail.dev" {
		t.Errorf("principal = %+v, want paul as a person", p)
	}
}

// TestPrincipalFromEmptyContextIsNotAPrincipal: nothing outside this package
// can forge a principal onto a request, and a request that never went through
// cliRoute reports no principal rather than a zero-valued one that would read
// as a user principal with no address.
func TestPrincipalFromEmptyContextIsNotAPrincipal(t *testing.T) {
	if p, ok := principalFrom(context.Background()); ok {
		t.Errorf("principalFrom(background) = %+v, true; want ok=false", p)
	}
}
