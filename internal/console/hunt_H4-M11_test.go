package console

// Hunt H4-M11 (verifier, opus): the passkey step-up's identity gate
// (stepup.go handleStepUpCallback) compares the fresh grant's address with
// the session's using strings.EqualFold, whose Unicode simple folding equates
// U+017F LATIN SMALL LETTER LONG S with "s" (the homoglyph this package's own
// operator gates refuse EqualFold for: apirelay.go, apisystemupdate.go). Keymail
// returns the address verbatim (keymail.go ExchangeGrant), so a fresh
// authentication by a DIFFERENT Keymail identity whose address folds to the
// session's records presence for the session.
//
// Production wiring: real router, real store, real OAuth sign-in and step-up
// callbacks against the fake Keymail. The only thing the fake decides is
// which address Keymail vouches for, which is exactly the trust the finding
// is about. The assertions are the SECURE behaviour.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHunt_H4_M11_StepUpAcceptsFoldEquivalentIdentity(t *testing.T) {
	for name, other := range map[string]string{
		"long-s homoglyph": "ſam@keymail.dev", // ſam@keymail.dev
		"ascii case":       "SAM@keymail.dev",
	} {
		t.Run(name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			const victim = "sam@keymail.dev"
			if err := fx.st.AddMember(OpsAccountID, victim, RoleOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
				t.Fatal(err)
			}
			// The victim's Keymail session (a sign-in records no step-up, so it
			// is non-fresh: the stolen-session starting point).
			fx.setUser(victim)
			c := newBrowser(t)
			signUp(t, fx, c, "code-hunt-m11")
			raw := sessionToken(t, fx, c)
			if got, _, ok := fx.st.SessionInfo(raw, time.Now()); !ok || got != victim {
				t.Fatalf("session = %q %v, want %s", got, ok, victim)
			}

			status, loc, _ := postForm(t, c, fx.u("/members/remove"),
				url.Values{"csrf": {raw}, "address": {"kim@keymail.dev"}})
			if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
				t.Fatalf("gated removal = %d -> %q, want a redirect into Keymail", status, loc)
			}

			// The fresh gesture is made by a different Keymail identity.
			fx.setUser(other)
			fx.fk.mu.Lock()
			fx.fk.authTime = time.Now()
			fx.fk.mu.Unlock()
			status, _, _ = completeStepUp(t, fx, c, loc)

			if status != http.StatusForbidden {
				t.Errorf("H4-M11: step-up callback with a fresh grant for %q on %q's session = %d, want 403", other, victim, status)
			}
			if fx.st.FreshStepUp(raw, victim, time.Now(), StepUpWindow) {
				t.Errorf("H4-M11: a grant for %q recorded a fresh step-up for %q's session", other, victim)
			}
			if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
				t.Errorf("H4-M11: the held owner-only removal ran on %q's step-up (kim's role now %q)", other, role)
			}
		})
	}
}

// The denial half. The hunt's original pin here asserted that a mixed-case
// Keymail sign-in produced a session under the verbatim address. Coordinator
// ruling, review round 1: the console's identity contract (identity.go)
// REFUSES a Keymail address that is not already canonical (Keymail's mailbox
// names are lowercase ASCII, so on a deployment whose KEYMAIL_HOST is
// lowercase ASCII every real address is canonical), so that premise is now false by design. The
// pin's security assertion is kept unchanged: a mixed-case Keymail sign-in
// never reaches the lower-case user row. Added: it is refused, and leaves no
// session and no row of its own.
func TestHunt_H4_M11_MixedCaseKeymailAddressIsRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.setUser("Bob@keymail.dev")
	c := newBrowser(t)
	status, loc, _ := get(t, c, fx.ts.URL+"/auth/signin")
	if status != http.StatusSeeOther {
		t.Fatalf("signin = %d, want 303", status)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	fx.fk.mu.Lock()
	fx.fk.challenge = q.Get("code_challenge")
	fx.fk.expectCode = "code-hunt-m11-case"
	fx.fk.mu.Unlock()
	status, _, _ = get(t, c, fx.ts.URL+"/auth/callback?code=code-hunt-m11-case&state="+url.QueryEscape(q.Get("state")))
	if status != http.StatusForbidden {
		t.Errorf("mixed-case Keymail sign-in = %d, want 403", status)
	}
	for _, cookie := range c.Jar.Cookies(u) {
		if cookie.Name == sessionCookie {
			t.Errorf("a refused sign-in left a session cookie")
		}
	}
	if userRows(t, fx, "bob@keymail.dev") != 0 {
		t.Errorf("a mixed-case Keymail sign-in reached the lower-case user row")
	}
	if userRows(t, fx, "Bob@keymail.dev") != 0 {
		t.Errorf("a refused mixed-case Keymail sign-in created a user row")
	}
}
