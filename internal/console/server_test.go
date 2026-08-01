package console

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// consoleFixture is a whole console: fixture platform (registry + bucket
// from view_test.go), console store, fake keymail, and the server under an
// httptest listener whose URL is its own OAuth origin.
type consoleFixture struct {
	ts *httptest.Server
	st *Store
	fk *fakeKeymail
}

func newConsoleFixture(t *testing.T) *consoleFixture {
	t.Helper()
	regPath, relStore, pub := buildFixtures(t)
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fk := newFakeKeymail(t, "paul@keymail.dev")
	// The origin must equal the listener's URL, which only exists after the
	// listener does — hence the indirection.
	var srv *Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv, err = NewServer(Config{
		Origin:     ts.URL,
		Keymail:    fk.srv.URL,
		Registry:   regPath,
		Releases:   relStore,
		ReleasePub: pub,
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Grant("paul@keymail.dev", "kass"); err != nil {
		t.Fatal(err)
	}
	return &consoleFixture{ts: ts, st: st, fk: fk}
}

func (fx *consoleFixture) setUser(address string) {
	fx.fk.mu.Lock()
	defer fx.fk.mu.Unlock()
	fx.fk.address = address
}

// newBrowser is a cookie-jarred client that never follows redirects, so
// every hop is assertable.
func newBrowser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func get(t *testing.T, c *http.Client, u string) (status int, location, body string) {
	t.Helper()
	res, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header.Get("Location"), string(raw)
}

func postForm(t *testing.T, c *http.Client, u string, form url.Values) (status int, location, body string) {
	t.Helper()
	res, err := c.PostForm(u, form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header.Get("Location"), string(raw)
}

// signUp walks the whole OAuth ceremony: /auth/signin's redirect is parsed
// for state + PKCE challenge (handed to the fake, which verifies the
// verifier at exchange), then the callback lands with a code.
func signUp(t *testing.T, fx *consoleFixture, c *http.Client, code string) {
	t.Helper()
	status, loc, _ := get(t, c, fx.ts.URL+"/auth/signin")
	if status != http.StatusSeeOther {
		t.Fatalf("signin = %d, want 303", status)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	km, _ := url.Parse(fx.fk.srv.URL)
	if u.Host != km.Host || u.Path != "/oauth/authorize" {
		t.Fatalf("authorize redirect went to %v, want %s/oauth/authorize", u, km.Host)
	}
	q := u.Query()
	if q.Get("client_id") != fx.ts.URL || q.Get("redirect_uri") != fx.ts.URL+"/auth/callback" {
		t.Fatalf("authorize params = %v", q)
	}
	if q.Get("scope") != "identify send" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("authorize params = %v", q)
	}
	fx.fk.mu.Lock()
	fx.fk.challenge = q.Get("code_challenge")
	fx.fk.expectCode = code
	fx.fk.mu.Unlock()
	status, loc, _ = get(t, c, fx.ts.URL+"/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(q.Get("state")))
	if status != http.StatusSeeOther || loc != "/apps" {
		t.Fatalf("callback = %d -> %q, want 303 -> /apps", status, loc)
	}
}

func sessionToken(t *testing.T, fx *consoleFixture, c *http.Client) string {
	t.Helper()
	u, _ := url.Parse(fx.ts.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == sessionCookie {
			return ck.Value
		}
	}
	t.Fatal("no session cookie in jar")
	return ""
}

func TestConsoleE2E(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)

	if status, _, body := get(t, c, fx.ts.URL+"/healthz"); status != 200 || !strings.Contains(body, "ok") {
		t.Fatalf("healthz = %d %q", status, body)
	}
	if status, loc, _ := get(t, c, fx.ts.URL+"/apps"); status != http.StatusFound || loc != "/" {
		t.Fatalf("signed-out /apps = %d -> %q, want 302 -> /", status, loc)
	}
	if _, _, body := get(t, c, fx.ts.URL+"/"); !strings.Contains(body, "Continue with Keymail") {
		t.Fatal("landing page is missing the continue button")
	}

	signUp(t, fx, c, "code-1")

	// First view: kass listed (and only kass), with the account-created flash.
	_, _, body := get(t, c, fx.ts.URL+"/apps")
	for _, want := range []string{"Account created", "paul@keymail.dev", "kass", "v1", "canary/x v2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("/apps missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "otherapp") {
		t.Fatal("/apps lists an app the user does not own")
	}
	// The flash is one-shot.
	if _, _, body := get(t, c, fx.ts.URL+"/apps"); strings.Contains(body, "Account created") {
		t.Fatal("welcome flash survived a second page view")
	}

	// Detail page: routes and channels, with the bake approximation labeled.
	status, _, body := get(t, c, fx.ts.URL+"/apps/kass")
	if status != 200 {
		t.Fatalf("/apps/kass = %d", status)
	}
	for _, want := range []string{
		"kass.carlosapp.dev", "docs.kass.carlosapp.dev", "instance", "static",
		"ready", "v1", "stable", "canary/x", "v2",
		"bakes until ~", "<td>live</td>", "approximation",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/apps/kass missing %q in:\n%s", want, body)
		}
	}

	// Apps not owned 404 exactly like apps that don't exist.
	if status, _, _ := get(t, c, fx.ts.URL+"/apps/otherapp"); status != http.StatusNotFound {
		t.Fatalf("/apps/otherapp = %d, want 404", status)
	}
	if status, _, _ := get(t, c, fx.ts.URL+"/apps/nosuchapp"); status != http.StatusNotFound {
		t.Fatalf("/apps/nosuchapp = %d, want 404", status)
	}

	// Signout: wrong CSRF refused, right CSRF signs out.
	raw := sessionToken(t, fx, c)
	if status, _, _ := postForm(t, c, fx.ts.URL+"/auth/signout", url.Values{"csrf": {"wrong"}}); status != http.StatusForbidden {
		t.Fatalf("signout with bad csrf = %d, want 403", status)
	}
	if status, loc, _ := postForm(t, c, fx.ts.URL+"/auth/signout", url.Values{"csrf": {raw}}); status != http.StatusSeeOther || loc != "/" {
		t.Fatalf("signout = %d -> %q, want 303 -> /", status, loc)
	}
	if status, _, _ := get(t, c, fx.ts.URL+"/apps"); status != http.StatusFound {
		t.Fatalf("post-signout /apps = %d, want redirect", status)
	}
}

var confirmLinkRe = regexp.MustCompile(`https?://[^\s"]+/auth/confirm\?token=[A-Za-z0-9_%.~-]+`)

func TestReturningSignInViaConfirmationLink(t *testing.T) {
	fx := newConsoleFixture(t)
	signUp(t, fx, newBrowser(t), "code-1") // the one-time ceremony stores the grant

	// A fresh browser, no session: the console sends a confirmation link
	// into the Apps inbox using the stored grant.
	c := newBrowser(t)
	status, _, body := postForm(t, c, fx.ts.URL+"/auth/continue", url.Values{"address": {"paul@keymail.dev"}})
	if status != 200 || !strings.Contains(body, "Check your Keymail") {
		t.Fatalf("continue = %d %q", status, body)
	}
	fx.fk.mu.Lock()
	if len(fx.fk.sends) != 1 {
		fx.fk.mu.Unlock()
		t.Fatalf("keymail got %d sends, want 1", len(fx.fk.sends))
	}
	sent := fx.fk.sends[0]
	fx.fk.mu.Unlock()
	if sent.To != "paul@keymail.dev" || !strings.Contains(sent.Subject, "Sign in") {
		t.Fatalf("sent = %+v", sent)
	}
	link := confirmLinkRe.FindString(sent.Body)
	if link == "" {
		t.Fatalf("no confirmation link in sealed body: %q", sent.Body)
	}

	// The link mints a session — once.
	if status, loc, _ := get(t, c, link); status != http.StatusSeeOther || loc != "/apps" {
		t.Fatalf("confirm = %d -> %q, want 303 -> /apps", status, loc)
	}
	_, _, body = get(t, c, fx.ts.URL+"/apps")
	if !strings.Contains(body, "kass") {
		t.Fatal("confirmed session doesn't see the user's apps")
	}
	if strings.Contains(body, "Account created") {
		t.Fatal("returning sign-in flashed the account-created banner")
	}
	if status, _, body := get(t, newBrowser(t), link); status != http.StatusGone || !strings.Contains(body, "already used") {
		t.Fatalf("reused link = %d %q, want 410", status, body)
	}
}

func TestContinueIndistinguishableAndOAuthFallback(t *testing.T) {
	fx := newConsoleFixture(t)
	signUp(t, fx, newBrowser(t), "code-1")

	normalize := func(body, addr string) string { return strings.ReplaceAll(body, addr, "ADDR") }

	sKnown, _, known := postForm(t, newBrowser(t), fx.ts.URL+"/auth/continue", url.Values{"address": {"paul@keymail.dev"}})
	sUnknown, _, unknown := postForm(t, newBrowser(t), fx.ts.URL+"/auth/continue", url.Values{"address": {"stranger@keymail.dev"}})
	if sKnown != sUnknown {
		t.Fatalf("status differs: known %d, unknown %d", sKnown, sUnknown)
	}
	if normalize(known, "paul@keymail.dev") != normalize(unknown, "stranger@keymail.dev") {
		t.Fatal("interstitial reveals whether an address is known")
	}

	// A revoked grant (send 401) must render the same interstitial — the
	// OAuth ceremony link on it is the road back, and it must always be there.
	fx.fk.mu.Lock()
	fx.fk.send401 = true
	fx.fk.mu.Unlock()
	sRevoked, _, revoked := postForm(t, newBrowser(t), fx.ts.URL+"/auth/continue", url.Values{"address": {"paul@keymail.dev"}})
	if sRevoked != sKnown || normalize(revoked, "paul@keymail.dev") != normalize(unknown, "stranger@keymail.dev") {
		t.Fatal("revoked-grant interstitial is distinguishable")
	}
	for _, body := range []string{known, unknown, revoked} {
		if !strings.Contains(body, `href="/auth/signin"`) {
			t.Fatal("interstitial is missing the OAuth fallback link")
		}
	}
}

func TestSecondOAuthIsPlainSignIn(t *testing.T) {
	fx := newConsoleFixture(t)
	c1 := newBrowser(t)
	signUp(t, fx, c1, "code-1")
	get(t, c1, fx.ts.URL+"/apps") // consume the flash

	c2 := newBrowser(t)
	signUp(t, fx, c2, "code-2") // same address, fresh ceremony: no re-signup
	if _, _, body := get(t, c2, fx.ts.URL+"/apps"); strings.Contains(body, "Account created") {
		t.Fatal("second OAuth for a known address flashed account-created")
	}
	fx.fk.mu.Lock()
	defer fx.fk.mu.Unlock()
	if fx.fk.exchanges != 2 {
		t.Fatalf("exchanges = %d, want 2", fx.fk.exchanges)
	}
}

func TestEmptyStateWelcomesNewUser(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.setUser("bob@keymail.dev") // no grants for bob
	c := newBrowser(t)
	signUp(t, fx, c, "code-b")
	status, _, body := get(t, c, fx.ts.URL+"/apps")
	if status != 200 {
		t.Fatalf("/apps = %d", status)
	}
	for _, want := range []string{
		"Account created", "Welcome to the CARLOS platform",
		"bob@keymail.dev", "coming soon",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("empty state missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "kass") || strings.Contains(body, "otherapp") {
		t.Fatal("empty state leaked someone else's apps")
	}
}
