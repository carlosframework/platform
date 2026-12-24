package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"html"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newClosedFixture(t *testing.T, operators ...string) *consoleFixture {
	t.Helper()
	return newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.SignupsClosed = true
		c.SystemOperators = operators
	}})
}

// signInClosed signs addr in and returns the browser, without following the
// landing: on a closed console it may not be an account.
func signInClosed(t *testing.T, fx *consoleFixture, addr, next string) *http.Client {
	t.Helper()
	fx.setUser(addr)
	c := newBrowser(t)
	query := ""
	if next != "" {
		query = "?next=" + url.QueryEscape(next)
	}
	_, loc, _ := get(t, c, fx.ts.URL+"/auth/signin"+query)
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	code := "code-" + addr
	fx.fk.mu.Lock()
	fx.fk.challenge, fx.fk.expectCode = u.Query().Get("code_challenge"), code
	fx.fk.mu.Unlock()
	status, loc, body := get(t, c, fx.ts.URL+"/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(u.Query().Get("state")))
	want := "/"
	if next != "" {
		want = "/?next=" + url.QueryEscape(next)
	}
	if status != http.StatusSeeOther || loc != want {
		t.Fatalf("sign-in as %s = %d -> %q, want 303 -> %q: %s", addr, status, loc, want, body)
	}
	sessionToken(t, fx, c)
	return c
}

func accountsHeld(t *testing.T, fx *consoleFixture, addr string) int {
	t.Helper()
	accts, err := fx.st.AccountsFor(addr)
	if err != nil {
		t.Fatal(err)
	}
	return len(accts)
}

func assertInvitationOnly(t *testing.T, status int, body, want string) {
	t.Helper()
	text := html.UnescapeString(body)
	if status != http.StatusForbidden || !strings.Contains(text, copyText("closed.title")) || !strings.Contains(text, want) {
		t.Fatalf("got %d, want 403 saying %q:\n%s", status, want, body)
	}
}

// Everybody who is not an operator is refused, and refused before anything
// is written to the bucket or the database.
func TestClosedConsoleRefusesANewPerson(t *testing.T) {
	const addr = "stranger@example.com"
	fx := newClosedFixture(t, "boss@example.com")
	c := signInClosed(t, fx, addr, "")
	before, err := fx.rel.List(t.Context(), "accounts/")
	if err != nil {
		t.Fatal(err)
	}
	none := copyText("closed.body", "address", addr)
	if status, loc, _ := get(t, c, fx.ts.URL+"/apps"); status != http.StatusFound || loc != "/" {
		t.Errorf("/apps = %d -> %q, want 302 -> /", status, loc)
	}
	for _, path := range []string{"/", "/accounts/new"} {
		status, _, body := get(t, c, fx.ts.URL+path)
		assertInvitationOnly(t, status, body, none)
	}
	if _, _, body := get(t, c, fx.ts.URL+"/"); strings.Contains(body, "Back to the console") {
		t.Error("the front page links back to itself")
	}
	form := url.Values{"csrf": {csrfToken(sessionToken(t, fx, c))}, "name": {"mine"}}
	status, _, body := postForm(t, c, fx.ts.URL+"/accounts/new", form)
	assertInvitationOnly(t, status, body, none)

	// A page that is not an account's still works, so they can sign out or
	// see their sign-in methods, and none of them offers a new account.
	for _, path := range []string{"/accounts", "/settings"} {
		status, _, body := get(t, c, fx.ts.URL+path)
		if status != http.StatusOK || strings.Contains(body, `href="/accounts/new"`) {
			t.Errorf("%s = %d, offers a new account: %v", path, status, strings.Contains(body, `href="/accounts/new"`))
		}
	}
	if n := accountsHeld(t, fx, addr); n != 0 {
		t.Errorf("%d accounts, want none", n)
	}
	after, err := fx.rel.List(t.Context(), "accounts/")
	if err != nil || len(after) != len(before) {
		t.Errorf("bucket went from %d to %d account objects (%v)", len(before), len(after), err)
	}
}

func TestClosedConsoleRefusesTheCLI(t *testing.T) {
	fx := newClosedFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-acct")
	const addr = "member@example.com"
	if err := fx.st.AddMember(OpsAccountID, addr, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser(addr)
	member := cliToken(t, fx, addr, "code-member")
	status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "mine"}, member)
	if status != http.StatusForbidden || str(t, out, "code") != "signups_closed" || str(t, out, "error") != copyText("closed.cli") {
		t.Fatalf("member's accounts create = %d %v", status, out)
	}
	if status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "ours"}, token); status != http.StatusOK {
		t.Fatalf("operator's accounts create = %d %v", status, out)
	}
}

// Each of the three ways to be an operator is enough by itself, and a member
// of ops is not one.
func TestClosedConsoleOperators(t *testing.T) {
	fx := newClosedFixture(t, "listed@example.com")
	now := time.Now()
	if err := fx.st.SetOperator("granted@example.com", true); err != nil {
		t.Fatal(err)
	}
	for addr, role := range map[string]string{"opsowner@example.com": RoleOwner, "opsmember@example.com": RoleMember} {
		if err := fx.st.AddMember(OpsAccountID, addr, role, now); err != nil {
			t.Fatal(err)
		}
	}
	for addr, want := range map[string]bool{
		"listed@example.com": true, "granted@example.com": true, "opsowner@example.com": true,
		"opsmember@example.com": false, "stranger@example.com": false,
	} {
		_, err := fx.srv.mintAccount(t.Context(), "shop", addr)
		if want && err != nil {
			t.Errorf("%s refused: %v", addr, err)
		}
		if !want && !errors.Is(err, errSignupsClosed) {
			t.Errorf("%s: err = %v, want errSignupsClosed", addr, err)
		}
	}
	// A person granted on the running console signs in for the first time and
	// gets an account, with no restart between.
	const fresh = "fresh@example.com"
	if err := fx.st.SetOperator(fresh, true); err != nil {
		t.Fatal(err)
	}
	c := signInClosed(t, fx, fresh, "")
	if n := accountsHeld(t, fx, fresh); n != 0 {
		t.Fatalf("%d accounts before the landing, want none", n)
	}
	if status, loc, _ := get(t, c, fx.ts.URL+"/"); status != http.StatusFound || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("operator landing = %d -> %q", status, loc)
	}
	if n := accountsHeld(t, fx, fresh); n != 1 {
		t.Fatalf("%d accounts after the landing, want one", n)
	}
	if status, _, body := get(t, c, fx.ts.URL+"/accounts/new"); status != http.StatusOK || !strings.Contains(body, `action="/accounts/new"`) {
		t.Fatalf("operator's new-account page = %d", status)
	}
}

// The invitation link is the way in, so signing in through it must reach it.
func TestClosedConsoleInvitedPersonGetsIn(t *testing.T) {
	const addr = "invited@example.com"
	fx := newClosedFixture(t)
	tok, err := fx.st.CreateInvite(OpsAccountID, addr, "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := "/invite/" + tok
	c := signInClosed(t, fx, addr, path)
	if status, loc, _ := get(t, c, fx.ts.URL+"/?next="+url.QueryEscape(path)); status != http.StatusFound || loc != path {
		t.Fatalf("landing with next = %d -> %q, want 302 -> %s", status, loc, path)
	}
	if status, _, _ := get(t, c, fx.ts.URL+path); status != http.StatusOK {
		t.Fatalf("invitation page = %d", status)
	}
	form := url.Values{"csrf": {csrfToken(sessionToken(t, fx, c))}}
	if status, loc, _ := postForm(t, c, fx.ts.URL+path, form); status != http.StatusSeeOther || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("accept = %d -> %q", status, loc)
	}
	if n := accountsHeld(t, fx, addr); n != 1 {
		t.Fatalf("%d accounts, want only the one they joined", n)
	}
	// A member lands in their account, is offered no other, and is told why
	// if they go looking.
	if status, loc, _ := get(t, c, fx.ts.URL+"/"); status != http.StatusFound || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("member landing = %d -> %q", status, loc)
	}
	if status, _, body := get(t, c, fx.u("/")); status != http.StatusOK || strings.Contains(body, `href="/accounts/new"`) {
		t.Errorf("account page = %d, offers a new account: %v", status, strings.Contains(body, `href="/accounts/new"`))
	}
	status, _, body := get(t, c, fx.ts.URL+"/accounts/new")
	assertInvitationOnly(t, status, body, copyText("closed.member"))
}

// A failed operator check is neither an account nor "invitation only".
func TestClosedConsoleOperatorCheckFails(t *testing.T) {
	fx := newClosedFixture(t)
	if _, err := fx.st.db.Exec(`ALTER TABLE users RENAME COLUMN operator TO operator_gone`); err != nil {
		t.Fatal(err)
	}
	_, err := fx.srv.mintAccount(t.Context(), "shop", "stranger@example.com")
	if err == nil || errors.Is(err, errSignupsClosed) {
		t.Fatalf("err = %v, want the store's error", err)
	}
	if fx.srv.offersNewAccount("stranger@example.com") {
		t.Error("a failed check offers a new account")
	}
}

// The page says so before anybody presses anything, and both doors refuse.
func TestClosedConsoleRefusesADemoClaim(t *testing.T) {
	const addr = "shop@example.com"
	s, _, token := claimTestServer(t)
	s.cfg.SignupsClosed = true
	b := newClaimBrowser(t, s, token)
	b.login(addr, MethodEmail, true)
	w := b.request("GET", "/demo/claim", nil)
	body := html.UnescapeString(w.Body.String())
	if w.Code != http.StatusOK || !strings.Contains(body, copyText("closed.demo")) || strings.Contains(body, `name="create"`) {
		t.Fatalf("claim page = %d, offers an account: %v", w.Code, strings.Contains(body, `name="create"`))
	}
	w = b.post("/demo/claim/select", url.Values{"create": {"1"}})
	if w.Code != http.StatusForbidden || !strings.Contains(html.UnescapeString(w.Body.String()), copyText("closed.demo")) {
		t.Fatalf("browser claim = %d:\n%s", w.Code, w.Body.String())
	}
	accts, err := s.store.AccountsFor(addr)
	if err != nil || len(accts) != 0 {
		t.Fatalf("accounts = %v %v, want none", accts, err)
	}
}

func TestClosedConsoleRefusesADemoClaimOverTheAPI(t *testing.T) {
	const addr = "shop@example.com"
	s, m, token := claimTestServer(t)
	s.cfg.SignupsClosed = true
	flow, w := claimStart(t, s, token, addr, "")
	if w.Code >= 400 {
		t.Fatalf("claim start = %d %s", w.Code, w.Body.String())
	}
	code, _ := claimMail(t, s, m)
	w = claimVerify(s, flow, code)
	var out struct{ Error, Code string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusForbidden || out.Code != "signups_closed" || out.Error != copyText("closed.demo") {
		t.Fatalf("API claim = %d %+v", w.Code, out)
	}
}

// Deleting a last account worked, so the answer is a redirect like any
// other delete's, and the front page then says how things stand.
func TestClosedConsoleDeletingALastAccount(t *testing.T) {
	const addr = "leaver@example.com"
	fx := newClosedFixture(t)
	if err := fx.st.SetOperator(addr, true); err != nil {
		t.Fatal(err)
	}
	a, err := fx.srv.mintAccount(t.Context(), "mine", addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetOperator(addr, false); err != nil {
		t.Fatal(err)
	}
	c := signInClosed(t, fx, addr, "")
	form := url.Values{"csrf": {csrfToken(sessionToken(t, fx, c))}, "confirm": {a.Name}}
	status, loc, body := postGated(t, fx, c, fx.ts.URL+"/a/"+a.Sqid+"/delete", form)
	if status != http.StatusSeeOther || loc != "/" {
		t.Fatalf("delete = %d -> %q, want 303 -> /: %s", status, loc, body)
	}
	if n := accountsHeld(t, fx, addr); n != 0 {
		t.Fatalf("%d accounts left", n)
	}
	status, _, body = get(t, c, fx.ts.URL+"/")
	assertInvitationOnly(t, status, body, copyText("closed.body", "address", addr))
}

// A plan's cap on free accounts must not answer first: it tells people to
// upgrade, which would not help them here.
func TestClosedConsoleRefusesBeforeThePlanCap(t *testing.T) {
	const addr = "member@example.com"
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.PlanCatalog = examplePlanCatalog(t)
	}})
	fx.setUser(addr)
	token := cliToken(t, fx, addr, "code-member")
	if err := fx.srv.checkNewFreeAccount(addr); !isPlanCap(err) {
		t.Fatalf("err = %v, want the plan's cap", err)
	}
	fx.srv.cfg.SignupsClosed = true
	status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "mine"}, token)
	if status != http.StatusForbidden || str(t, out, "code") != "signups_closed" {
		t.Fatalf("accounts create = %d %v", status, out)
	}
}

func TestWarnSignupsClosed(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	warned := func(cfg Config) bool {
		var buf bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(prev)
		(&Server{cfg: cfg, store: st}).WarnSignupsClosed()
		return strings.Contains(buf.String(), "no operator")
	}
	if warned(Config{}) {
		t.Error("an open console warned")
	}
	if warned(Config{SignupsClosed: true, SystemOperators: []string{"boss@example.com"}}) {
		t.Error("warned with an operator listed")
	}
	if !warned(Config{SignupsClosed: true, SystemOperators: []string{"boss"}}) {
		t.Error("no warning when the only entry matches nobody")
	}
	if !warned(Config{SignupsClosed: true}) {
		t.Error("no warning with no operator")
	}
	if err := st.SetOperator("boss@example.com", true); err != nil {
		t.Fatal(err)
	}
	if warned(Config{SignupsClosed: true}) {
		t.Error("warned with an operator granted")
	}
}
