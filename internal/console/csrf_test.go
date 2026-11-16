package console

// The CSRF token is a one-way derivation of the session (csrf.go), so a page
// that leaks — a screenshot, a saved copy, a proxy log of the HTML — no longer
// leaks a 30-day session. The raw session is still accepted for one release
// so forms rendered before the deploy keep working.

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestCSRFTokenIsNotTheSession(t *testing.T) {
	raw := "s3ss10n-t0ken-for-the-test"
	tok := csrfToken(raw)
	if tok == raw {
		t.Fatal("csrfToken returned the raw session")
	}
	if tok == hashToken(raw) {
		t.Fatal("csrfToken equals hashToken(raw), the sessions table's key")
	}
	if tok != csrfToken(raw) {
		t.Fatal("csrfToken is not stable")
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(tok) {
		t.Fatalf("csrfToken = %q, want 64 lowercase hex", tok)
	}
	if csrfToken("other-session") == tok {
		t.Fatal("two sessions share a CSRF token")
	}
	if csrfToken("") != "" {
		t.Fatal("no session must mean no token, so signed-out pages render none")
	}
}

func TestCSRFOKAcceptsDerivedAndTransitionRaw(t *testing.T) {
	raw := "s3ss10n-t0ken-for-the-test"
	if !csrfOK(csrfToken(raw), raw) {
		t.Fatal("the derived token was refused")
	}
	// TRANSITION(csrf-v1): a form rendered before the deploy carries raw.
	if !csrfOK(raw, raw) {
		t.Fatal("the raw session was refused during the transition release")
	}
}

func TestCSRFOKRefusesOther(t *testing.T) {
	raw := "s3ss10n-t0ken-for-the-test"
	tok := csrfToken(raw)
	for name, got := range map[string]string{
		"empty":                   "",
		"other session's derived": csrfToken("other-session"),
		"other session's raw":     "other-session",
		"truncated derived":       tok[:len(tok)-1],
		"truncated raw":           raw[:len(raw)-1],
		"session hash":            hashToken(raw),
		"derived plus a byte":     tok + "0",
	} {
		if csrfOK(got, raw) {
			t.Errorf("%s: accepted", name)
		}
	}
	// No session is never a match, not even for an empty token.
	if csrfOK("", "") || csrfOK(csrfToken(""), "") {
		t.Fatal("an empty session accepted a token")
	}
}

func TestCSRFFormOKWantsExactlyOneBodyValue(t *testing.T) {
	raw := "s3ss10n-t0ken-for-the-test"
	tok := csrfToken(raw)
	post := func(body, query string) *http.Request {
		r, _ := http.NewRequest(http.MethodPost, "/x?"+query, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	if !csrfFormOK(post(url.Values{"csrf": {tok}}.Encode(), ""), raw) {
		t.Fatal("one derived body value was refused")
	}
	if !csrfFormOK(post(url.Values{"csrf": {raw}}.Encode(), ""), raw) {
		t.Fatal("one raw body value was refused during the transition")
	}
	for name, r := range map[string]*http.Request{
		"none":          post("", ""),
		"query only":    post("", "csrf="+tok),
		"two values":    post(url.Values{"csrf": {tok, tok}}.Encode(), ""),
		"raw + derived": post(url.Values{"csrf": {raw, tok}}.Encode(), ""),
		"wrong":         post(url.Values{"csrf": {"wrong"}}.Encode(), ""),
	} {
		if csrfFormOK(r, raw) {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestSignedInPageDoesNotContainSessionToken: no page a signed-in browser
// fetches carries the session cookie's value; the forms carry the derived
// token instead.
func TestSignedInPageDoesNotContainSessionToken(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	raw := sessionToken(t, fx, c)
	tok := csrfToken(raw)
	if status, loc, _ := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {tok}, "name": {"zephyr"}}); status != http.StatusSeeOther {
		t.Fatalf("create app = %d -> %q", status, loc)
	}
	for _, u := range []string{
		fx.ts.URL + "/accounts",
		fx.ts.URL + "/accounts/new",
		fx.ts.URL + "/settings",
		fx.u("/"),
		fx.u("/settings"),
		fx.u("/apps/zephyr"),
		fx.u("/apps/zephyr/settings"),
		fx.u("/apps/zephyr/releases"),
	} {
		status, _, body := get(t, c, u)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d", u, status)
		}
		if strings.Contains(body, raw) {
			t.Errorf("GET %s: the page carries the raw session token", u)
		}
		if !strings.Contains(body, `name="csrf" value="`+tok+`"`) {
			t.Errorf("GET %s: no form carries the derived CSRF token", u)
		}
	}

	// A confirm card: its hidden fields are built in Go, not by the layout.
	freshApp(t, fx, "sprout")
	status, _, body := postForm(t, c, fx.u("/apps/sprout/rename"), url.Values{"csrf": {tok}, "to": {"sapling"}})
	card := confirmCard(t, status, body, "Rename sprout to sapling?", raw)
	if strings.Contains(card, raw) {
		t.Error("the confirm card carries the raw session token")
	}

	// The signed-in demo claim page, which fills its own CSRF field.
	s, _, claim := claimTestServer(t)
	b := newClaimBrowser(t, s, claim)
	b.login("actual@example.com", MethodKeymail, true)
	page := b.request("GET", "/demo/claim", nil).Body.String()
	if b.session == "" || strings.Contains(page, b.session) {
		t.Error("the signed-in demo claim page carries the raw session token")
	}
	if !strings.Contains(page, `name="csrf" value="`+csrfToken(b.session)+`"`) {
		t.Error("the signed-in demo claim page carries no derived CSRF token")
	}
}

// TestCSRFTransitionEndToEnd: a form rendered before the deploy (raw token)
// and one rendered after (derived) both go through during the transition
// release; anything else is the same 403 as ever.
func TestCSRFTransitionEndToEnd(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	raw := sessionToken(t, fx, c)
	for name, form := range map[string]url.Values{
		"raw (pre-deploy page)": {"csrf": {raw}, "name": {"before"}},
		"derived":               {"csrf": {csrfToken(raw)}, "name": {"after"}},
	} {
		if status, loc, body := postForm(t, c, fx.u("/apps/new"), form); status != http.StatusSeeOther {
			t.Fatalf("%s: create app = %d -> %q:\n%s", name, status, loc, body)
		}
	}
	for name, form := range map[string]url.Values{
		"none":            {"name": {"none"}},
		"wrong":           {"csrf": {"wrong"}, "name": {"wrong"}},
		"session hash":    {"csrf": {hashToken(raw)}, "name": {"hash"}},
		"other's derived": {"csrf": {csrfToken("someone-else")}, "name": {"other"}},
		"two csrf values": {"csrf": {csrfToken(raw), "wrong"}, "name": {"two"}},
	} {
		status, _, body := postForm(t, c, fx.u("/apps/new"), form)
		if status != http.StatusForbidden || !strings.Contains(body, "Cross-site request blocked.") {
			t.Fatalf("%s: create app = %d, want 403 Cross-site request blocked.", name, status)
		}
	}
}

// TestStepUpReplayCarriesDerivedCSRF: a step-up-protected POST sent with the
// derived token parks without any token, and the replay after the passkey
// round trip satisfies the CSRF check and lands. That the replay injects the
// derived token, not the raw session, is pinned by TestNoRawSessionAsCSRF
// (the form.Set("csrf", ...) shape).
func TestStepUpReplayCarriesDerivedCSRF(t *testing.T) {
	fx, c, raw := memberFixture(t)
	tok := csrfToken(raw)
	status, loc, _ := postForm(t, c, fx.u("/members/remove"),
		url.Values{"csrf": {tok}, "address": {"kim@keymail.dev"}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("removal = %d -> %q, want a redirect into Keymail", status, loc)
	}
	var leaked int
	fx.st.db.QueryRow(`SELECT COUNT(*) FROM pending_actions WHERE form LIKE ? OR form LIKE ?`, "%"+raw+"%", "%"+tok+"%").Scan(&leaked)
	if leaked != 0 {
		t.Fatal("a pending action stored a CSRF token")
	}
	status, loc, body := completeStepUp(t, fx, c, loc)
	if status != http.StatusSeeOther {
		t.Fatalf("resumed removal = %d -> %q:\n%s", status, loc, body)
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != "" {
		t.Fatalf("kim is still a %q after the replayed removal", role)
	}
}
