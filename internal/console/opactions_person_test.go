package console

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/svcrole"
)

func holdPerson(t *testing.T, st *Store, address string) int64 {
	t.Helper()
	return openAct(t, st, OperatorAction{Kind: actionPerson, Address: address, Reason: "r", By: modOwner}, planNow)
}

// terminalToken is a person's CLI token, as an approved device code makes.
func terminalToken(t *testing.T, st *Store, who string, now time.Time) string {
	t.Helper()
	raw := "tok-" + who
	if _, err := st.db.Exec(`INSERT INTO cli_tokens (token_hash, address, label, created_at, expires_at, kind) VALUES (?, ?, 'laptop', ?, ?, ?)`,
		hashToken(raw), who, now.Unix(), now.Add(CLITokenTTL).Unix(), cliKindUser); err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestSuspendedPersonLookups: a suspended person's session and token look
// like ones that don't exist, in every lookup, and work again after the
// restore. Nobody else's change, nor do the credentials they minted.
func TestSuspendedPersonLookups(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, st, now := context.Background(), fx.st, time.Now()
	const alice, bob = "alice@example.com", "bob@example.com"
	type creds struct{ session, cli string }
	made := map[string]creds{}
	for _, who := range []string{alice, bob} {
		sess, err := st.CreateSession(who, "", now)
		if err != nil {
			t.Fatal(err)
		}
		made[who] = creds{sess, terminalToken(t, st, who, now)}
	}
	if err := st.AddMember(OpsAccountID, alice, RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	svc, err := st.NewServicePrincipal(OpsAccountID, "ci", "", svcrole.Publish, alice, now)
	if err != nil {
		t.Fatal(err)
	}
	works := func(who string) map[string]bool {
		c, out := made[who], map[string]bool{}
		_, out["SessionAddress"] = st.SessionAddress(ctx, c.session, now)
		_, _, out["SessionInfo"] = st.SessionInfo(c.session, now)
		_, out["SessionMethodID"] = st.SessionMethodID(c.session, now)
		_, out["CLIPrincipalContext"] = st.CLIPrincipalContext(ctx, c.cli, now)
		_, out["CLITokenAddressContext"] = st.CLITokenAddressContext(ctx, c.cli, now)
		live, err := personCredentialLiveQ(ctx, st.db, c.cli, who, now)
		if err != nil {
			t.Fatal(err)
		}
		out["personCredentialLiveQ"] = live
		return out
	}
	want := func(when, who string, ok bool) {
		t.Helper()
		for lookup, got := range works(who) {
			if got != ok {
				t.Errorf("%s: %s for %s = %v, want %v", when, lookup, who, got, ok)
			}
		}
	}
	want("before", alice, true)
	id := holdPerson(t, st, alice)
	want("suspended", alice, false)
	want("suspended", bob, true)
	if p, ok := st.CLIPrincipalContext(ctx, svc, now); !ok || p.Kind != PrincipalService {
		t.Errorf("a credential they minted = %+v, %v, want it still good", p, ok)
	}
	undo(t, fx, id)
	want("restored", alice, true)
}

// TestSuspendedPersonSignIn: no way of proving who they are makes a session,
// whichever of their sign-in methods it is.
func TestSuspendedPersonSignIn(t *testing.T) {
	fx := newConsoleFixture(t)
	const alice = "alice@example.com"
	// Every method below is alice's.
	proofs := []struct{ method, subject string }{
		{MethodKeymail, alice}, {MethodEmail, alice}, {MethodEmail, "alice.other@example.com"}, {"google", "10769150350006150715113"},
	}
	if _, err := fx.st.db.Exec(`INSERT INTO users (address, created_at) VALUES (?, 1)`, alice); err != nil {
		t.Fatal(err)
	}
	for _, p := range proofs {
		if _, err := fx.st.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, added_at) VALUES (?, ?, ?, 1)`, p.method, p.subject, alice); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func(method, subject string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		fx.srv.finishSignin(w, httptest.NewRequest(http.MethodGet, "/", nil), subject, "grant", method, "")
		return w
	}
	sessions := func() int { return countWhere(t, fx.st, "sessions", "address = '"+alice+"'") }
	id := holdPerson(t, fx.st, alice)
	for _, p := range proofs {
		w := signIn(p.method, p.subject)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), operatorCopy["signin.off"]) || len(w.Result().Cookies()) != 0 {
			t.Errorf("%s %s = %d, cookies %v", p.method, p.subject, w.Code, w.Result().Cookies())
		}
	}
	if n := sessions(); n != 0 {
		t.Errorf("%d sessions were made", n)
	}
	if g, _ := fx.st.GrantToken(alice); g != "" {
		t.Error("a refused sign-in stored a grant")
	}
	undo(t, fx, id)
	for _, p := range proofs {
		if w := signIn(p.method, p.subject); w.Code != http.StatusSeeOther {
			t.Errorf("%s %s after the restore = %d", p.method, p.subject, w.Code)
		}
	}
}

// TestSuspendedPersonEmailDoors drives the emailed code and link, and a
// browser that was already signed in and would approve a terminal.
func TestSuspendedPersonEmailDoors(t *testing.T) {
	fx, m := newEmailFixture(t, true)
	advance := skewLimits(fx)
	const addr = "bob@example.com"
	lookupAnswers(fx, addr, http.StatusNotFound)
	c := newBrowser(t)
	code, _ := askSignin(t, fx, m, c, addr, "")
	if status, _, _ := postCode(t, fx, c, code); status != http.StatusSeeOther {
		t.Fatalf("sign-in = %d", status)
	}
	other := newBrowser(t)
	advance(2 * time.Minute) // past the resend gap
	code, _ = askSignin(t, fx, m, other, addr, "")
	third := newBrowser(t)
	advance(4 * time.Minute)
	_, link := askSignin(t, fx, m, third, addr, "")

	id := holdPerson(t, fx.st, addr)
	_, _, nonce := openLink(t, fx, third, link)
	if status, _, body := postLink(t, fx, third, link, nonce); status != http.StatusForbidden || !strings.Contains(body, operatorCopy["signin.off"]) || !signedOut(t, fx, third) {
		t.Errorf("the link = %d:\n%.300s", status, body)
	}
	if status, _, body := postCode(t, fx, other, code); status != http.StatusForbidden || !strings.Contains(body, operatorCopy["signin.off"]) || !signedOut(t, fx, other) {
		t.Errorf("the code = %d:\n%.300s", status, body)
	}
	if !signedOut(t, fx, c) {
		t.Error("the earlier session still works")
	}
	_, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "l"}, "")
	postFrom(t, fx, c, "/auth/cli/approve", fx.ts.URL, map[string][]string{"code": {str(t, start, "user_code")}, "action": {"approve"}})
	if _, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": str(t, start, "device_code")}, ""); poll["token"] != nil {
		t.Error("a suspended person approved a terminal")
	}
	undo(t, fx, id)
	if signedOut(t, fx, c) {
		t.Error("the same cookie does not work after the restore")
	}
	_, _, nonce = openLink(t, fx, third, link)
	if status, _, _ := postLink(t, fx, third, link, nonce); status != http.StatusSeeOther || signedOut(t, fx, third) {
		t.Errorf("the same link after the restore = %d", status)
	}
}

// TestSuspendedPersonDemoClaim: a person who is suspended can't prove a
// demo claim, and one who proved it before can't go on with it.
func TestSuspendedPersonDemoClaim(t *testing.T) {
	s, _, token := claimTestServer(t)
	ctx := context.Background()
	const who = "shop@example.com"
	f, _ := claimProved(t, s, token, who)
	a := claimAccount(t, s, 501, who, RoleOwner)
	holdPerson(t, s.store, who)
	if _, _, err := s.chooseDemoClaimAccount(ctx, f, ""); !errors.Is(err, errPersonSuspended) {
		t.Errorf("choose = %v", err)
	}
	if _, err := s.reserveDemoClaim(ctx, f, a, regionReq{}); !errors.Is(err, errPersonSuspended) {
		t.Errorf("reserve = %v", err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_claim_flows SET person = ''`); err != nil {
		t.Fatal(err)
	}
	f.Person = ""
	if _, err := s.proveDemoClaim(ctx, f, MethodEmail, who, "", time.Now()); !errors.Is(err, errPersonSuspended) {
		t.Errorf("prove = %v", err)
	}
	for name, answer := range map[string]func(http.ResponseWriter){
		"api proof":  func(w http.ResponseWriter) { s.demoClaimProofError(w, errPersonSuspended) },
		"page proof": func(w http.ResponseWriter) { s.demoClaimBrowserProofError(w, errPersonSuspended) },
		"api account": func(w http.ResponseWriter) {
			s.demoClaimAccountError(w, httptest.NewRequest("POST", "/", nil), errPersonSuspended)
		},
		"page account": func(w http.ResponseWriter) {
			s.demoClaimBrowserAccountError(w, httptest.NewRequest("POST", "/", nil), errPersonSuspended)
		},
	} {
		w := httptest.NewRecorder()
		answer(w)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), operatorCopy["signin.off"]) {
			t.Errorf("%s = %d %.200s", name, w.Code, w.Body)
		}
	}
}

// tokenReadsAllowed are the functions that read sessions or cli_tokens by
// the token's hash without asking whether the person is suspended.
var tokenReadsAllowed = map[string]string{
	"RevokeCLITokenContext":      "ends a token; it grants nothing",
	"RevokeCLITokenValueContext": "ends a token; it grants nothing",
	"cliTokenLabel":              "a name to show whoever is approving",
	"demoSandboxGestureFresh":    "asked after the door resolved the same bearer",
	"revokedLinkPrincipal":       "a linked deployment's credential, never a person's",
	"platformMinterHolds":        "a platform's credential, never a person's",
}

// TestTokenLookupsAskWhoIsSuspended reads the package's SQL: a statement
// that finds a session or a CLI token by its hash holds personOpenSQL, or
// its function is listed above with the reason.
func TestTokenLookupsAskWhoIsSuspended(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	read := regexp.MustCompile(`(?is)\bSELECT\b.*\b(FROM|JOIN)\s+(sessions|cli_tokens)\b.*\btoken_hash\s*=\s*\?`)
	seen, used := 0, map[string]bool{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			name := ""
			if fn, ok := d.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			ast.Inspect(d, func(n ast.Node) bool {
				x, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				sql, isSQL := flatSQL(x)
				if !isSQL {
					return true
				}
				if read.MatchString(sql) {
					seen++
					if strings.Contains(sql, "{personOpenSQL}") {
						return false
					}
					if tokenReadsAllowed[name] == "" {
						t.Errorf("%s: %s reads a token without personOpenSQL: %s", fset.Position(x.Pos()), name, sql)
					}
					used[name] = true
				}
				return false
			})
		}
	}
	if seen < 6 {
		t.Errorf("only %d lookups found; the test no longer sees the SQL", seen)
	}
	for name := range tokenReadsAllowed {
		if !used[name] {
			t.Errorf("%s is listed but reads no token", name)
		}
	}
}

// flatSQL is a string expression as text, with {name} for what is not a
// literal; ok is false for an expression that holds no string literal.
func flatSQL(x ast.Expr) (string, bool) {
	switch x := x.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		return s, err == nil
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		l, lok := flatSQL(x.X)
		r, rok := flatSQL(x.Y)
		if !lok && !rok {
			return "", false
		}
		if id, ok := x.X.(*ast.Ident); ok {
			l = "{" + id.Name + "}"
		}
		if id, ok := x.Y.(*ast.Ident); ok {
			r = "{" + id.Name + "}"
		}
		return l + r, true
	}
	return "", false
}

// TestSuspendedPersonReach: what stopping them leaves behind is the
// accounts only they are in, and the live credentials they minted in the
// others, which go on working.
func TestSuspendedPersonReach(t *testing.T) {
	fx := newConsoleFixture(t)
	st, now := fx.st, time.Now()
	const alice = "alice@example.com"
	const mine = 501
	if err := st.CreateAccount(mine, domains.Sqid(mine), "mine", alice, now); err != nil {
		t.Fatal(err)
	}
	shared := planAccount(t, fx, 502)
	bob := "owner" + shared.Sqid + "@example.com"
	if err := st.AddMember(shared.ID, alice, RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id       int64
		by, name string
	}{{mine, alice, "own"}, {shared.ID, alice, "ci"}, {shared.ID, alice, "gone"}, {shared.ID, bob, "bobs"}} {
		if _, err := st.NewServicePrincipal(c.id, c.name, "", svcrole.Publish, c.by, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RevokeServicePrincipal(shared.ID, "gone", now); err != nil {
		t.Fatal(err)
	}
	terminalToken(t, st, alice, now)
	only, credentials, err := st.SuspendedPersonReach(context.Background(), alice, now)
	if err != nil {
		t.Fatal(err)
	}
	var accts, names []string
	for _, a := range only {
		accts = append(accts, a.Sqid)
	}
	for _, c := range credentials {
		names = append(names, c.Name)
	}
	if !slices.Equal(accts, []string{domains.Sqid(mine)}) || !slices.Equal(names, []string{"ci"}) {
		t.Errorf("only %v, credentials %v; want %s and ci", accts, names, domains.Sqid(mine))
	}
}
