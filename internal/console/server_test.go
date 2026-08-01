package console

import (
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// consoleFixture is a whole console: fixture platform (registry + bucket
// from view_test.go), console store, fake keymail, and the server under an
// httptest listener whose URL is its own OAuth origin.
type consoleFixture struct {
	ts   *httptest.Server
	st   *Store
	fk   *fakeKeymail
	rel  release.Store
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
}

func newConsoleFixture(t *testing.T) *consoleFixture {
	return newConsoleFixtureKeyed(t, true)
}

// newConsoleFixtureKeyed builds the fixture with or without the channel
// signing key (withKey=false is the read-only deployment shape).
func newConsoleFixtureKeyed(t *testing.T, withKey bool) *consoleFixture {
	t.Helper()
	regPath, relStore, priv, pub := buildFixtures(t)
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
	cfg := Config{
		Origin:     ts.URL,
		Keymail:    fk.srv.URL,
		Registry:   regPath,
		Releases:   relStore,
		ReleasePub: pub,
	}
	if withKey {
		cfg.Key = priv
	}
	srv, err = NewServer(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Grant("paul@keymail.dev", "kass"); err != nil {
		t.Fatal(err)
	}
	return &consoleFixture{ts: ts, st: st, fk: fk, rel: relStore, priv: priv, pub: pub}
}

// channelVersion reads a channel pointer straight from the bucket.
func (fx *consoleFixture) channelVersion(t *testing.T, app, channel string) *release.ChannelPointer {
	t.Helper()
	p, err := release.Channel(context.Background(), fx.rel, fx.pub, app, channel)
	if err != nil {
		t.Fatalf("channel %s/%s: %v", app, channel, err)
	}
	return p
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
	if _, _, body := get(t, c, fx.ts.URL+"/"); !strings.Contains(body, "Sign in with Keymail") {
		t.Fatal("landing page is missing the sign-in button")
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
		"bob@keymail.dev", "Create app", `action="/apps/new"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("empty state missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "kass") || strings.Contains(body, "otherapp") {
		t.Fatal("empty state leaked someone else's apps")
	}
}

// signInPaul signs a fresh browser in as the fixture's kass owner.
func signInPaul(t *testing.T, fx *consoleFixture) *http.Client {
	t.Helper()
	c := newBrowser(t)
	signUp(t, fx, c, "code-"+t.Name())
	return c
}

func TestCreateApp(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	// Happy path: claim, own, land on the ship-your-first-release panel.
	status, loc, _ := postForm(t, c, fx.ts.URL+"/apps/new", url.Values{"csrf": {csrf}, "name": {"zephyr"}})
	if status != http.StatusSeeOther || loc != "/apps/zephyr" {
		t.Fatalf("claim = %d -> %q, want 303 -> /apps/zephyr", status, loc)
	}
	status, _, body := get(t, c, fx.ts.URL+"/apps/zephyr")
	if status != 200 {
		t.Fatalf("/apps/zephyr = %d", status)
	}
	for _, want := range []string{
		"Created app zephyr", "Nothing shipped yet",
		"carlos ship -app zephyr -version $(git rev-parse --short HEAD) -target linux-arm64",
		"carlos ship -app zephyr -kind static -version v1",
		"promoted to channels from this page",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/apps/zephyr missing %q in:\n%s", want, body)
		}
	}
	apps, err := fx.st.AppsFor("paul@keymail.dev")
	if err != nil || !strings.Contains(strings.Join(apps, " "), "zephyr") {
		t.Fatalf("AppsFor = %v %v, want zephyr owned", apps, err)
	}

	// A second user cannot claim the same name, a CLI-granted app, or an
	// app with releases already in the bucket — all the same "taken".
	if err := release.Ship(context.Background(), fx.rel, release.Manifest{
		Schema: 1, App: "orphan", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "orphan"}},
	}, map[string][]byte{"linux-amd64": []byte("bin")}); err != nil {
		t.Fatal(err)
	}
	fx.setUser("bob@keymail.dev")
	cb := newBrowser(t)
	signUp(t, fx, cb, "code-bob")
	bobCSRF := sessionToken(t, fx, cb)
	for _, name := range []string{"zephyr", "kass", "orphan"} {
		if status, loc, _ := postForm(t, cb, fx.ts.URL+"/apps/new", url.Values{"csrf": {bobCSRF}, "name": {name}}); status != http.StatusSeeOther || loc != "/apps" {
			t.Fatalf("claim %s = %d -> %q, want 303 -> /apps", name, status, loc)
		}
		if _, _, body := get(t, cb, fx.ts.URL+"/apps"); !strings.Contains(body, "That name is taken.") {
			t.Fatalf("claim %s: no taken flash", name)
		}
		if apps, _ := fx.st.AppsFor("bob@keymail.dev"); len(apps) != 0 {
			t.Fatalf("bob owns %v after refused claim of %s", apps, name)
		}
	}

	// Invalid names refused; CSRF enforced.
	if status, _, _ := postForm(t, cb, fx.ts.URL+"/apps/new", url.Values{"csrf": {bobCSRF}, "name": {"Bad Name!"}}); status != http.StatusSeeOther {
		t.Fatalf("invalid name = %d, want redirect with flash", status)
	}
	if _, _, body := get(t, cb, fx.ts.URL+"/apps"); !strings.Contains(body, "Invalid app name") {
		t.Fatal("no invalid-name flash")
	}
	if status, _, _ := postForm(t, cb, fx.ts.URL+"/apps/new", url.Values{"csrf": {"wrong"}, "name": {"fine-name"}}); status != http.StatusForbidden {
		t.Fatalf("bad csrf claim = %d, want 403", status)
	}
}

func TestPromoteFlow(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	// The app page offers promote forms per shipped version.
	_, _, body := get(t, c, fx.ts.URL+"/apps/kass")
	if !strings.Contains(body, `action="/apps/kass/promote"`) {
		t.Fatal("no promote form on the app page")
	}
	if strings.Contains(body, "Promotions disabled") {
		t.Fatal("keyed fixture rendered the disabled note")
	}

	// Promote v2 to stable (select field).
	status, loc, _ := postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {csrf}, "version": {"v2"}, "channel": {"stable"}})
	if status != http.StatusSeeOther || loc != "/apps/kass" {
		t.Fatalf("promote = %d -> %q", status, loc)
	}
	if p := fx.channelVersion(t, "kass", "stable"); p.Version != "v2" || len(p.History) == 0 || p.History[0] != "v1" {
		t.Fatalf("stable pointer = %+v, want v2 with v1 in history", p)
	}
	_, _, body = get(t, c, fx.ts.URL+"/apps/kass")
	if !strings.Contains(body, "Promoted v2 to stable.") ||
		!strings.Contains(body, "bake window") || !strings.Contains(body, "rollback never bakes") {
		t.Fatalf("promote flash missing bake note:\n%s", body)
	}

	// A brand-new channel via the free-text field; beta also bakes.
	postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {csrf}, "version": {"v1"}, "channel": {"stable"}, "new_channel": {"beta"}})
	if p := fx.channelVersion(t, "kass", "beta"); p.Version != "v1" {
		t.Fatalf("beta pointer = %+v, want v1", p)
	}
	if _, _, body := get(t, c, fx.ts.URL+"/apps/kass"); !strings.Contains(body, "Promoted v1 to beta.") {
		t.Fatal("no beta promote flash")
	}

	// Unshipped version: refused, pointer unmoved.
	postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {csrf}, "version": {"v9"}, "channel": {"stable"}})
	if _, _, body := get(t, c, fx.ts.URL+"/apps/kass"); !strings.Contains(body, "not a shipped release") {
		t.Fatal("no bad-version flash")
	}
	if p := fx.channelVersion(t, "kass", "stable"); p.Version != "v2" {
		t.Fatalf("stable moved to %s on a refused promote", p.Version)
	}

	// Invalid channel name refused.
	postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {csrf}, "version": {"v1"}, "new_channel": {"bad//name"}})
	if _, _, body := get(t, c, fx.ts.URL+"/apps/kass"); !strings.Contains(body, "Invalid channel name.") {
		t.Fatal("no invalid-channel flash")
	}

	// CSRF enforced; non-owners see the same 404 as everyone else.
	if status, _, _ := postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {"wrong"}, "version": {"v1"}, "channel": {"stable"}}); status != http.StatusForbidden {
		t.Fatalf("bad csrf promote = %d, want 403", status)
	}
	fx.setUser("bob@keymail.dev")
	cb := newBrowser(t)
	signUp(t, fx, cb, "code-bob-p")
	if status, _, _ := postForm(t, cb, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {sessionToken(t, fx, cb)}, "version": {"v2"}, "channel": {"stable"}}); status != http.StatusNotFound {
		t.Fatalf("non-owner promote = %d, want 404", status)
	}
}

func TestRollbackFlow(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	// Fixture stable is v1 with no history: no rollback button for it (nor
	// for the single-promote canary), and a forced POST politely refuses.
	_, _, body := get(t, c, fx.ts.URL+"/apps/kass")
	if strings.Contains(body, `name="channel" value="stable"`) || strings.Contains(body, `name="channel" value="canary/x"`) {
		t.Fatal("rollback button rendered for a channel with no history")
	}
	postForm(t, c, fx.ts.URL+"/apps/kass/rollback", url.Values{"csrf": {csrf}, "channel": {"canary/x"}})
	if _, _, body := get(t, c, fx.ts.URL+"/apps/kass"); !strings.Contains(body, "no previous version") {
		t.Fatal("no empty-history rollback flash")
	}

	// Promote v2 over v1, then roll back: pointer returns to v1 and v2
	// becomes the (re-)rollback target.
	postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {csrf}, "version": {"v2"}, "channel": {"stable"}})
	if _, _, body := get(t, c, fx.ts.URL+"/apps/kass"); !strings.Contains(body, `name="channel" value="stable"`) {
		t.Fatal("no rollback button after stable gained history")
	}
	status, loc, _ := postForm(t, c, fx.ts.URL+"/apps/kass/rollback",
		url.Values{"csrf": {csrf}, "channel": {"stable"}})
	if status != http.StatusSeeOther || loc != "/apps/kass" {
		t.Fatalf("rollback = %d -> %q", status, loc)
	}
	p := fx.channelVersion(t, "kass", "stable")
	if p.Version != "v1" || len(p.History) == 0 || p.History[0] != "v2" {
		t.Fatalf("after rollback stable = %+v, want v1 with v2 first in history", p)
	}
	if _, _, body := get(t, c, fx.ts.URL+"/apps/kass"); !strings.Contains(body, "Rolled back stable to v1.") {
		t.Fatal("no rollback flash")
	}
}

func TestPromotionsDisabledWithoutKey(t *testing.T) {
	fx := newConsoleFixtureKeyed(t, false)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	_, _, body := get(t, c, fx.ts.URL+"/apps/kass")
	if !strings.Contains(body, "Promotions disabled: no signing key on this host.") {
		t.Fatal("keyless console is missing the disabled note")
	}
	if strings.Contains(body, `action="/apps/kass/promote"`) || strings.Contains(body, `action="/apps/kass/rollback"`) {
		t.Fatal("keyless console rendered mutation forms")
	}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/apps/kass/promote",
		url.Values{"csrf": {csrf}, "version": {"v2"}, "channel": {"stable"}}); status != http.StatusServiceUnavailable {
		t.Fatalf("keyless promote = %d, want 503", status)
	}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/apps/kass/rollback",
		url.Values{"csrf": {csrf}, "channel": {"stable"}}); status != http.StatusServiceUnavailable {
		t.Fatalf("keyless rollback = %d, want 503", status)
	}
	if p := fx.channelVersion(t, "kass", "stable"); p.Version != "v1" {
		t.Fatalf("keyless console moved a pointer to %s", p.Version)
	}
}
