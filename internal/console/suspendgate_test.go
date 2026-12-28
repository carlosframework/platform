package console

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
)

// offAllowed is every changing door a suspended account's members may still
// use, or that has no account behind it, with the reason. A prefix ends in
// "*". TestEveryDoorHasAnOffClass holds it to the declarations both ways.
var offAllowed = map[string]string{
	"POST /auth/*":                                     "signing in and out; a suspended person is refused at sign-in",
	"POST /accounts/new":                               "makes a new account; it names none",
	"* /fleet/*":                                       "the operator's own pages",
	"POST /alerts/*":                                   "a link from an alert email, proven by its token",
	"POST /billing/webhook":                            "the payment provider",
	"POST /api/ses/*":                                  "the mail provider",
	"POST /api/fleet/*":                                "a machine's own door",
	"POST /api/box/*":                                  "a box's own door",
	"* /api/economics/*":                               "an operator's read",
	"POST /demo/*":                                     "a demo has no account",
	"POST /api/demo/*":                                 "a demo has no account",
	"* /api/cli/system/*":                              "an operator's door",
	"POST /api/cli/ops/*":                              "an operator's door",
	"POST /api/cli/operator/*":                         "an operator's door",
	"POST /api/cli/relay/rotate":                       "an operator's door",
	"POST /api/cli/billing/*":                          "an operator's door",
	"POST /api/cli/link/start":                         "an operator's door",
	"POST /api/cli/link/rotate":                        "an operator's door",
	"DELETE /api/cli/link":                             "an operator's door; it takes a link away",
	"DELETE /api/cli/link/*":                           "an operator's door; it takes a publication away",
	"DELETE /api/link":                                 "takes a link away",
	"DELETE /api/link/*":                               "takes a publication away",
	"POST /api/cli/accounts/{account}/plan":            "an operator's door",
	"PUT /api/cli/accounts/{account}/platform":         "an operator's door",
	"POST /api/cli/accounts/{account}/platform/revoke": "an operator's door",
	"POST /api/cli/accounts/{account}/store/approve":   "an operator's door",
	"POST /api/cli/accounts/{account}/store/decline":   "an operator's door",
	"POST /api/cli/apps/{account}/{app}/email/pause":   "an operator's door",
	"POST /api/cli/apps/{account}/{app}/push/pause":    "an operator's door",

	"POST /a/{sqid}/billing/portal":     "paying what is owed, and invoices",
	"POST /a/{sqid}/billing/renewal":    "cancelling",
	"POST /a/{sqid}/billing/boxes/stop": "cancelling",

	"POST /a/{sqid}/invite/revoke":                                    "takes access away",
	"POST /a/{sqid}/services/revoke":                                  "takes a credential away",
	"POST /a/{sqid}/links/{id}/unlink":                                "takes a link away",
	"POST /api/cli/services/{account}/{name}/revoke":                  "takes a credential away",
	"DELETE /api/cli/links/{account}/{id}":                            "takes a link away",
	"POST /api/cli/apps/{account}/{app}/door-keys/{id}/revoke":        "takes a credential away",
	"POST /api/cli/apps/{account}/{app}/store/credentials/revoke":     "takes a credential away",
	"DELETE /api/cli/apps/{account}/{app}/email/credentials/{name}":   "takes a credential away",
	"DELETE /api/cli/apps/{account}/{app}/interactive/approvals/{id}": "takes a request away",

	"POST /a/{sqid}/domains/check/{domain}":                    "only reads",
	"POST /a/{sqid}/domains/buy/check":                         "only reads",
	"POST /a/{sqid}/apps/{app}/domains/check":                  "a redirect",
	"POST /a/{sqid}/apps/{app}/domains/buy":                    "a redirect",
	"POST /api/cli/accounts/{account}/domains/check":           "only reads",
	"POST /api/cli/accounts/{account}/domains/transfers/check": "only reads",
	"POST /api/cli/apps/{account}/{app}/db/{host}/reads":       "only reads",
	"POST /api/cli/apps/{account}/{app}/regions/guess":         "only reads",
	"POST /api/cli/apps/{account}/{app}/pdf/health":            "only reads",

	"POST /a/{sqid}/apps/{app}/star":   "the person's own mark",
	"POST /a/{sqid}/getting-started/*": "the person's own mark",
}

// offOwnDoors is every door that learns its account from a body or a
// token, with the test that proves it refuses.
var offOwnDoors = map[string]string{
	"POST /invite/{token}":            "TestSuspendedInvite",
	"POST /sessions/approve":          "TestSuspendedApproval",
	"POST /api/cli/link/publications": "TestSuspendedHomeLinkPublish",
	"POST /api/link/publications":     "TestSuspendedLinkDoors",
	"POST /api/link/rotate":           "TestSuspendedLinkDoors",
	"POST /api/demo/claims/verify":    "TestSuspendedDemoClaim",
	"POST /api/demo/claims/select":    "TestSuspendedDemoClaim",
	"POST /demo/claim/select":         "TestSuspendedDemoClaim",
}

// offReason is offAllowed's entry for pattern: exact first, then the
// longest prefix whose method matches ("*" is any, and a methodless
// pattern has only "*").
func offReason(pattern string) string {
	if _, ok := offAllowed[pattern]; ok {
		return pattern
	}
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		method, path = "*", pattern
	}
	best, n := "", -1
	for k := range offAllowed {
		m, p, _ := strings.Cut(k, " ")
		p, star := strings.CutSuffix(p, "*")
		if star && (m == "*" || m == method) && strings.HasPrefix(path, p) && len(p) > n {
			best, n = k, len(p)
		}
	}
	return best
}

func TestEveryDoorHasAnOffClass(t *testing.T) {
	used := map[string]bool{}
	own := map[string]bool{}
	for _, d := range routeDecls {
		c, ok := d.offClass()
		if !ok {
			t.Errorf("%s can change something and names no account in its path: say what it does for a suspended account (routeDecl.Off)", d.Pattern)
			continue
		}
		read := strings.HasPrefix(d.Pattern, "GET ") || strings.HasPrefix(d.Pattern, "HEAD ")
		switch {
		case c == offOwn:
			own[d.Pattern] = true
			if offOwnDoors[d.Pattern] == "" {
				t.Errorf("%s checks for itself, and no test is named for it in offOwnDoors", d.Pattern)
			}
		case c == offAllow && !read:
			k := offReason(d.Pattern)
			if k == "" {
				t.Errorf("%s stays open for a suspended account, with no reason in offAllowed", d.Pattern)
			}
			used[k] = true
		case c == offRefuse && !strings.Contains(d.Pattern, "{account}") && !strings.Contains(d.Pattern, "{sqid}"):
			t.Errorf("%s is offRefuse, and the wrapper finds no account in its path", d.Pattern)
		}
	}
	for k := range offAllowed {
		if !used[k] {
			t.Errorf("offAllowed names %q, which no open door uses", k)
		}
	}
	for k := range offOwnDoors {
		if !own[k] {
			t.Errorf("offOwnDoors names %q, which is no offOwn door", k)
		}
	}
}

// offRig is an account with the apps shop and blog, its member signed in
// both ways, an admin credential of it, and a stranger.
type offRig struct {
	*consoleFixture
	acct                *Account
	member, memberTok   string // a session cookie's value, and a CLI token
	stranger, strangers string
	admin               string
}

func newOffRig(t *testing.T) *offRig {
	t.Helper()
	fx, acct, _ := lapseFixture(t)
	r := &offRig{consoleFixture: fx, acct: acct}
	who := func(address string) (string, string) {
		raw, err := fx.st.CreateSession(address, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return raw, offToken(t, fx.st, address)
	}
	r.member, r.memberTok = who("owner" + acct.Sqid + "@example.com")
	if err := fx.st.CreateAccount(777, "strangr", "elsewhere", "stranger@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.stranger, r.strangers = who("stranger@example.com")
	r.admin = serviceToken(t, fx.st, acct.ID, "root", "", svcrole.Admin)
	return r
}

func offToken(t *testing.T, st *Store, address string) string {
	t.Helper()
	raw := "offtest-" + address
	if _, err := st.db.Exec(`INSERT INTO cli_tokens (token_hash, address, label, remote_addr, created_at, expires_at) VALUES (?, ?, 'test', '', ?, ?)`,
		hashToken(raw), address, time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	return raw
}

// offURL fills a pattern's path: seg for the account, app for the app.
func offURL(path, seg, app string) string {
	return strings.NewReplacer("{account}", seg, "{sqid}", seg, "{app}", app, "{host}", "shop-0.example.com", "{route...}", "render",
		"{fleet}", "edge", "{label}", "box1", "{name}", "hub", "{id}", "deadbeefdeadbeef", "{version}", "v1", "{customer}", "cust1",
		"{domain}", "shop.example", "{ledger}", "main", "{address}", "a@example.com", "{decision}", "approve").Replace(path)
}

// dial makes one request in process, as a browser when the path is a
// page's and as the CLI otherwise.
func (r *offRig) dial(t *testing.T, method, path, session, token string) (int, string) {
	t.Helper()
	body := "{}"
	ctype := "application/json"
	if !strings.HasPrefix(path, "/api/") {
		body, ctype = "csrf="+url.QueryEscape(csrfToken(session)), "application/x-www-form-urlencoded"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, r.ts.URL+path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", ctype)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if session != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	}
	w := httptest.NewRecorder()
	r.srv.ServeHTTP(w, req)
	out, _ := io.ReadAll(w.Result().Body)
	return w.Code, string(out)
}

func isSuspendedAnswer(path string, status int, body string) bool {
	if status != http.StatusForbidden {
		return false
	}
	if strings.HasPrefix(path, "/api/") {
		return strings.Contains(body, `"code":"suspended"`)
	}
	return strings.Contains(body, operatorCopy["off.title"])
}

// refusingDoors is every offRefuse door this console registers.
func (r *offRig) refusingDoors(t *testing.T) []routeDecl {
	t.Helper()
	var out []routeDecl
	for _, d := range routeDecls {
		if c, _ := d.offClass(); c == offRefuse && (d.Gate == nil || d.Gate.holds(r.srv.cfg)) {
			out = append(out, d)
		}
	}
	if len(out) < 200 {
		t.Fatalf("%d refusing doors, want the couple of hundred there are", len(out))
	}
	return out
}

func TestSuspendedDoors(t *testing.T) {
	r := newOffRig(t)
	doors := r.refusingDoors(t)
	type answer struct {
		status int
		body   string
	}
	asStranger := func(d routeDecl) answer {
		method, path, _ := strings.Cut(d.Pattern, " ")
		u := offURL(path, r.acct.Sqid, "shop")
		tok := r.strangers
		if !strings.HasPrefix(path, "/api/") {
			tok = ""
		}
		st, b := r.dial(t, method, u, r.stranger, tok)
		return answer{st, b}
	}
	before := map[string]answer{}
	for _, d := range doors {
		before[d.Pattern] = asStranger(d)
	}
	holdAccount(t, r.consoleFixture, r.acct)
	for _, d := range doors {
		method, path, _ := strings.Cut(d.Pattern, " ")
		for _, seg := range []string{r.acct.Sqid, r.acct.Name} {
			u := offURL(path, seg, "shop")
			if strings.Contains(u, "{") {
				t.Fatalf("%s has a wildcard this test does not fill", d.Pattern)
			}
			tok := r.memberTok
			if !d.Kind.isCLI() {
				tok = ""
			}
			if st, b := r.dial(t, method, u, r.member, tok); !isSuspendedAnswer(path, st, b) {
				t.Errorf("a member at %s %s = %d %.200s, want the suspended refusal", method, u, st, b)
			}
		}
		if d.Kind.isCLI() && d.Allow.Permits(svcrole.Admin) {
			u := offURL(path, r.acct.Sqid, "shop")
			if st, b := r.dial(t, method, u, "", r.admin); !isSuspendedAnswer(path, st, b) {
				t.Errorf("an admin credential at %s %s = %d %.200s, want the suspended refusal", method, u, st, b)
			}
		}
		if got := asStranger(d); got != before[d.Pattern] {
			t.Errorf("a stranger at %s = %d %.200s, want what it was before: %d %.200s", d.Pattern, got.status, got.body, before[d.Pattern].status, before[d.Pattern].body)
		}
	}
	for path, tok := range map[string]string{
		"/a/" + r.acct.Sqid + "/":                             "",
		"/a/" + r.acct.Sqid + "/apps/shop":                    "",
		"/api/cli/apps/" + r.acct.Sqid + "/shop/instances":    r.memberTok,
		"/api/cli/apps/" + r.acct.Sqid + "/shop/deploy-state": r.memberTok,
	} {
		if st, b := r.dial(t, "GET", path, r.member, tok); isSuspendedAnswer(path, st, b) || st == http.StatusForbidden || st >= 500 {
			t.Errorf("reading %s = %d %.200s, want it still readable", path, st, b)
		}
	}
}

// TestSuspendedSqidThatIsAlsoAName: a member who is also in an account named
// like the suspended one's id can't use the clash to get past the refusal,
// and can still change the account that is not suspended.
func TestSuspendedSqidThatIsAlsoAName(t *testing.T) {
	r := newOffRig(t)
	if err := r.st.CreateAccount(778, "decoyy", r.acct.Sqid, "owner"+r.acct.Sqid+"@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	decoy, err := r.st.AccountBySqid("decoyy")
	if err != nil {
		t.Fatal(err)
	}
	try := func(path string) bool {
		tok := r.memberTok
		if !strings.HasPrefix(path, "/api/") {
			tok = ""
		}
		st, b := r.dial(t, "POST", path, r.member, tok)
		return isSuspendedAnswer(path, st, b)
	}
	id := holdAccount(t, r.consoleFixture, r.acct)
	for _, path := range []string{
		"/api/cli/apps/" + r.acct.Sqid + "/shop/restart?exact=sqid",
		"/api/cli/apps/" + r.acct.Sqid + "/shop/restart",
		"/a/" + r.acct.Sqid + "/apps/shop/restart",
		"/a/" + r.acct.Name + "/apps/shop/restart?exact=sqid",
	} {
		if !try(path) {
			t.Errorf("POST %s was not refused", path)
		}
	}
	undo(t, r.consoleFixture, id)
	holdAccount(t, r.consoleFixture, decoy)
	if path := "/api/cli/apps/" + r.acct.Sqid + "/shop/restart?exact=sqid"; try(path) {
		t.Errorf("POST %s was refused for another account's suspension", path)
	}
}

func TestSuspendedApp(t *testing.T) {
	r := newOffRig(t)
	holdApp(t, r.consoleFixture, r.acct, "shop")
	for _, c := range []struct {
		method, path string
		refused      bool
	}{
		{"POST", "/api/cli/apps/{account}/shop/restart", true},
		{"POST", "/api/cli/apps/{account}/SHOP/restart", true},
		{"POST", "/api/cli/apps/{account}/shop/delete", true},
		{"POST", "/api/cli/apps/{account}/blog/restart", false},
		{"POST", "/api/cli/services/{account}", false},
		{"POST", "/a/{sqid}/apps/shop/restart", true},
		{"POST", "/a/{sqid}/apps/blog/star", false},
	} {
		tok := r.memberTok
		if !strings.HasPrefix(c.path, "/api/") {
			tok = ""
		}
		st, b := r.dial(t, c.method, offURL(c.path, r.acct.Sqid, ""), r.member, tok)
		if got := isSuspendedAnswer(c.path, st, b); got != c.refused {
			t.Errorf("%s %s = %d %.200s, refused %v, want %v", c.method, c.path, st, b, got, c.refused)
		}
	}
	// The trash forms carry the app in the body.
	for _, path := range []string{"/trash/restore", "/trash/delete"} {
		for app, want := range map[string]bool{"shop": true, "blog": false} {
			req := httptest.NewRequest("POST", r.ts.URL+"/a/"+r.acct.Sqid+path,
				strings.NewReader(url.Values{"csrf": {csrfToken(r.member)}, "app": {app}, "confirm": {app}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: r.member})
			w := httptest.NewRecorder()
			r.srv.ServeHTTP(w, req)
			if got := isSuspendedAnswer("/a/", w.Code, w.Body.String()); got != want {
				t.Errorf("%s with app %s: %d, refused %v, want %v", path, app, w.Code, got, want)
			}
		}
	}
}

// TestSuspendedUnread: a console that cannot read what is stopped refuses,
// rather than let a change through.
func TestSuspendedUnread(t *testing.T) {
	r := newOffRig(t)
	// Something is stopped, though nothing here, and which is unreadable.
	// Sign-ins read the same table, so it is one column that goes.
	openAct(t, r.st, OperatorAction{Kind: actionApp, AccountID: r.acct.ID, Account: r.acct.Sqid, App: "blog", Reason: "r", By: modOwner}, time.Now())
	if _, err := r.st.db.Exec(`ALTER TABLE operator_actions RENAME COLUMN evidence TO gone`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/cli/apps/" + r.acct.Sqid + "/shop/restart", "/a/" + r.acct.Sqid + "/apps/shop/restart"} {
		tok := r.memberTok
		if !strings.HasPrefix(path, "/api/") {
			tok = ""
		}
		if st, b := r.dial(t, "POST", path, r.member, tok); st != http.StatusServiceUnavailable {
			t.Errorf("POST %s = %d %.200s, want 503", path, st, b)
		}
	}
}

// holdSqid suspends the account with this id.
func holdSqid(t *testing.T, st *Store, id int64, sqid string) {
	t.Helper()
	openAct(t, st, OperatorAction{Kind: actionAccount, AccountID: id, Account: sqid, Reason: "r", By: modOwner}, time.Now())
}

// TestSuspendedInvite: an invitation to a suspended account reads as gone.
// The person holding it is no member, so nothing says why.
func TestSuspendedInvite(t *testing.T) {
	r := newOffRig(t)
	token, err := r.st.CreateInvite(r.acct.ID, "stranger@example.com", "owner"+r.acct.Sqid+"@example.com", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	gone, goneBody := r.dial(t, "POST", "/invite/unknown", r.stranger, "")
	holdSqid(t, r.st, r.acct.ID, r.acct.Sqid)
	if st, b := r.dial(t, "POST", "/invite/"+token, r.stranger, ""); st != gone || b != goneBody {
		t.Errorf("accepting = %d %.300s, want the answer for an unknown invitation, %d", st, b, gone)
	}
	if role, _ := r.st.Role(r.acct.ID, "stranger@example.com"); role != "" {
		t.Errorf("the invitation made a %s of a suspended account", role)
	}
}

func TestSuspendedApproval(t *testing.T) {
	fx := newApproveFx(t, "code-sg-approve")
	c := fx.browserFor(t, saAlice, "code-sg-approve-alice")
	id, _ := fx.sessionApproval(t, saAlice, fx.alice, "shop-1.example.com")
	holdSqid(t, fx.st, fx.row(t, id).AccountID, fx.sqid)
	st, _, body := fx.decide(t, c, hashToken(id), "approve")
	if !isSuspendedAnswer("/sessions/approve", st, body) {
		t.Errorf("approve = %d %.300s, want the suspended refusal", st, body)
	}
	if st, _, body := fx.decide(t, c, hashToken(id), "deny"); isSuspendedAnswer("/sessions/approve", st, body) {
		t.Errorf("deny = %d, want a denial to work still", st)
	}
	if got := fx.row(t, id).State; got != approvalDenied {
		t.Errorf("state = %s, want denied", got)
	}
}

func TestSuspendedHomeLinkPublish(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-suspended")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	homeApp(t, home, "blog", registry.Route{Host: "blog.home.example.com", Status: "ready", Version: "v1"})
	acct := home.account(t)
	openAct(t, home.st, OperatorAction{Kind: actionApp, AccountID: acct.ID, Account: acct.Sqid, App: "blog", Reason: "r", By: modOwner}, time.Now())
	st, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"account":"`+home.sqid+`","app":"blog"}`)
	if !isSuspendedAnswer("/api/", st, body) {
		t.Errorf("publish = %d %s, want the suspended refusal", st, body)
	}
	if got := f.callLog(); len(got) != 0 {
		t.Errorf("the serving console was called: %v", got)
	}
}

func TestSuspendedLinkDoors(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l := mintLink(t, fx, browser, "home")
	holdSqid(t, fx.st, fx.account(t).ID, fx.sqid)
	for path, body := range map[string]string{"/api/link/publications": `{"app":"blog"}`, "/api/link/rotate": ""} {
		if st, out := linkDoor(t, fx, http.MethodPost, path, l.token, body); !isSuspendedAnswer("/api/", st, out) {
			t.Errorf("POST %s = %d %s, want the suspended refusal", path, st, out)
		}
	}
	if st, out := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); st >= 400 {
		t.Errorf("unlink = %d %s, want it to work still", st, out)
	}
}

func TestSuspendedDemoClaim(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, "shop@example.com", RoleOwner)
	holdSqid(t, s.store, a.ID, a.Sqid)
	if _, err := s.reserveDemoClaim(context.Background(), f, a, regionReq{}); !errors.Is(err, errSuspended) {
		t.Fatalf("reserve = %v, want errSuspended", err)
	}
	w := httptest.NewRecorder()
	s.demoClaimAccountError(w, httptest.NewRequest("POST", "/api/demo/claims/select", nil), errSuspended)
	if !isSuspendedAnswer("/api/", w.Code, w.Body.String()) {
		t.Errorf("the claim API answers %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	s.demoClaimBrowserAccountError(w, httptest.NewRequest("POST", "/demo/claim/select", nil), errSuspended)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), operatorCopy["off.account"]) {
		t.Errorf("the claim page answers %d %.300s", w.Code, w.Body)
	}
}

// TestSuspendedCustomer: a platform's credential can't change a suspended
// customer or get a credential for one, and still can once it's restored.
func TestSuspendedCustomer(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	try := func() map[string]int {
		change, _, _ := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "renamed"})
		mint, _, _ := mintCustomerCredential(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"})
		return map[string]int{"change": change, "mint": mint}
	}
	id := holdAccount(t, fx, cust)
	for what, status := range try() {
		if status != http.StatusForbidden {
			t.Errorf("%s while suspended = %d, want 403", what, status)
		}
	}
	undo(t, fx, id)
	for what, status := range try() {
		if status/100 != 2 {
			t.Errorf("%s after the restore = %d, want success", what, status)
		}
	}
}
