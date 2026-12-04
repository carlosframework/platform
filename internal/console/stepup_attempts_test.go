package console

// Step-up attempts (stepup_attempts.go, spec §7.4.1): a verified Keymail
// callback replays exactly the action the console started that step-up for,
// once, in the browser session that started it. These run against the real
// callback handler with the fake Keymail, which enforces PKCE
// (TestFakeKeymailEnforcesPKCE), so a callback exchanged with the wrong
// attempt's verifier cannot pass by accident.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// stepUpAttemptCookies is every per-attempt step-up cookie c holds for the
// console.
func stepUpAttemptCookies(t *testing.T, fx *consoleFixture, c *http.Client) []*http.Cookie {
	t.Helper()
	u, _ := url.Parse(fx.ts.URL)
	var out []*http.Cookie
	for _, ck := range c.Jar.Cookies(u) {
		if strings.HasPrefix(ck.Name, stepUpCookiePrefix) || strings.HasPrefix(ck.Name, "__Host-"+stepUpCookiePrefix) {
			out = append(out, ck)
		}
	}
	return out
}

// gateRedirect POSTs a gated form and returns the Keymail redirect the gate
// answered with, failing the test on anything else.
func gateRedirect(t *testing.T, fx *consoleFixture, c *http.Client, path string, form url.Values) string {
	t.Helper()
	status, loc, body := postForm(t, c, fx.u(path), form)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("POST %s = %d -> %q, want a redirect into Keymail:\n%s", path, status, loc, body)
	}
	return loc
}

// redirectState is the state a gate redirect carries.
func redirectState(t *testing.T, loc string) string {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	s := u.Query().Get("state")
	if s == "" {
		t.Fatalf("no state in %q", loc)
	}
	return s
}

// landStepUpCallback arms the fake Keymail to honor code for the PKCE
// challenge of verifier, then lands the callback for state in c.
func landStepUpCallback(t *testing.T, fx *consoleFixture, c *http.Client, state, verifier, code string) (int, string, string) {
	t.Helper()
	fx.fk.mu.Lock()
	fx.fk.challenge = ChallengeS256(verifier)
	fx.fk.expectCode = code
	if fx.fk.authTime.IsZero() {
		fx.fk.authTime = time.Now()
	}
	fx.fk.mu.Unlock()
	return get(t, c, fx.ts.URL+"/auth/stepup/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state))
}

// setJarCookie puts one cookie for the console into c's jar.
func setJarCookie(fx *consoleFixture, c *http.Client, name, value string) {
	u, _ := url.Parse(fx.ts.URL)
	c.Jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: "/"}})
}

// withLee adds a third member, so two different gated actions can be parked
// in one session.
func withLee(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if err := fx.st.AddMember(OpsAccountID, "lee@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func removeForm(csrf, addr string) url.Values {
	return url.Values{"csrf": {csrf}, "address": {addr}}
}

func wantRole(t *testing.T, fx *consoleFixture, addr, role string) {
	t.Helper()
	if got, _ := fx.st.Role(OpsAccountID, addr); got != role {
		t.Fatalf("%s's role = %q, want %q", addr, got, role)
	}
}

func countRows(t *testing.T, fx *consoleFixture, q string, args ...any) int {
	t.Helper()
	var n int
	if err := fx.st.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func exchanges(fx *consoleFixture) int {
	fx.fk.mu.Lock()
	defer fx.fk.mu.Unlock()
	return fx.fk.exchanges
}

// TestStepUpCookieCarriesStateOnly: the browser holds the state and nothing
// else. The verifier and the parked action's token stay in the attempt row.
func TestStepUpCookieCarriesStateOnly(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	loc := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev"))
	state := redirectState(t, loc)

	cks := stepUpAttemptCookies(t, fx, c)
	if len(cks) != 1 {
		t.Fatalf("%d step-up cookies after one gate, want 1", len(cks))
	}
	// The fixture's origin is plain http, where a browser would drop a
	// __Host- cookie (it cannot be Secure): the name is unprefixed.
	if want := stepUpCookiePrefix + hashToken(state)[:12]; cks[0].Name != want || cks[0].Value != state ||
		strings.Contains(cks[0].Value, ".") || cks[0].Secure {
		t.Fatalf("step-up cookie %s=%q (secure %v), want %s=<state only>, not Secure", cks[0].Name, cks[0].Value, cks[0].Secure, want)
	}
	u, _ := url.Parse(fx.ts.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == legacyStepUpCookie {
			t.Fatal("the gate still sets the old three-part cookie")
		}
	}

	var verifier, pendingHash, binding, sessionHash string
	if err := fx.st.db.QueryRow(`SELECT verifier, pending_hash, binding, session_hash FROM step_up_attempts WHERE state_hash = ?`,
		hashToken(state)).Scan(&verifier, &pendingHash, &binding, &sessionHash); err != nil {
		t.Fatalf("no attempt row for the state: %v", err)
	}
	lu, _ := url.Parse(loc)
	if ChallengeS256(verifier) != lu.Query().Get("code_challenge") {
		t.Fatal("the attempt's verifier does not match the challenge sent to Keymail")
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM pending_actions WHERE token_hash = ?`, pendingHash); n != 1 {
		t.Fatal("the attempt does not name the parked action")
	}
	if binding != "" || sessionHash != hashToken(csrf) {
		t.Fatalf("attempt binding %q session %q, want an ordinary attempt for this session", binding, sessionHash)
	}

	// On an https console the cookie takes the __Host- prefix and its
	// attributes: Secure, HttpOnly, SameSite=Lax, path /, the flow's TTL.
	t.Run("https", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.srv.secure = true
		raw, err := fx.st.CreateSessionMethod("paul@keymail.dev", "", MethodKeymail, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, fx.path("/members/remove"),
			strings.NewReader(removeForm(raw, "kim@keymail.dev").Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: raw})
		w := httptest.NewRecorder()
		fx.srv.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("gate = %d:\n%s", w.Code, w.Body)
		}
		state := redirectState(t, w.Header().Get("Location"))
		var got *http.Cookie
		for _, ck := range w.Result().Cookies() {
			if strings.Contains(ck.Name, stepUpCookiePrefix) {
				got = ck
			}
		}
		if got == nil {
			t.Fatal("no step-up cookie set")
		}
		want := "__Host-" + stepUpCookiePrefix + hashToken(state)[:12]
		if got.Name != want || got.Value != state || !got.Secure || !got.HttpOnly ||
			got.SameSite != http.SameSiteLaxMode || got.Path != "/" || got.Domain != "" ||
			got.MaxAge != int(stepUpFlowTTL.Seconds()) {
			t.Fatalf("cookie = %+v, want %s=<state>, Secure, HttpOnly, Lax, path /, no domain, max age %d",
				got, want, int(stepUpFlowTTL.Seconds()))
		}
	})
}

// TestStepUpOldThreePartCookieRefused: a step-up started before the upgrade
// carries state.verifier.pending under the old name. It is cleared and
// refused as expired, and nothing is exchanged or replayed.
func TestStepUpOldThreePartCookieRefused(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	now := time.Now()
	pending, err := fx.st.StashPendingAction(csrf, "paul@keymail.dev", http.MethodPost,
		fx.path("/members/remove"), "address=kim%40keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := NewVerifier()
	verifier, _ := NewVerifier()
	setJarCookie(fx, c, legacyStepUpCookie, state+"."+verifier+"."+pending)
	before := exchanges(fx)

	status, _, body := landStepUpCallback(t, fx, c, state, verifier, "old-cookie")
	if status != http.StatusBadRequest || !strings.Contains(body, "Confirmation expired") {
		t.Fatalf("callback on the old cookie = %d, want 400 Confirmation expired:\n%s", status, body)
	}
	if exchanges(fx) != before {
		t.Fatal("the old cookie's verifier was exchanged")
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)
	u, _ := url.Parse(fx.ts.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == legacyStepUpCookie {
			t.Fatal("the old cookie was not cleared")
		}
	}
	if fx.st.FreshStepUp(csrf, "paul@keymail.dev", time.Now(), StepUpWindow) {
		t.Fatal("the old cookie recorded presence")
	}
}

// TestStepUpSwappedPendingRefused: a client rewrites A's cookie to carry B's
// state and lands A's callback. The cookie no longer matches the query state,
// so neither action runs and nothing is exchanged.
func TestStepUpSwappedPendingRefused(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	withLee(t, fx)
	locA := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev"))
	locB := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "lee@keymail.dev"))
	stateA, stateB := redirectState(t, locA), redirectState(t, locB)

	setJarCookie(fx, c, fx.srv.stepUpCookieName(stateA), stateB)
	before := exchanges(fx)
	status, _, body := completeStepUp(t, fx, c, locA)
	if status != http.StatusBadRequest || !strings.Contains(body, "Confirmation mismatch") {
		t.Fatalf("swapped cookie = %d, want 400 Confirmation mismatch:\n%s", status, body)
	}
	if exchanges(fx) != before {
		t.Fatal("a mismatched callback reached the code exchange")
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)
	wantRole(t, fx, "lee@keymail.dev", RoleMember)
	if fx.st.FreshStepUp(csrf, "paul@keymail.dev", time.Now(), StepUpWindow) {
		t.Fatal("a mismatched callback recorded presence")
	}

	// A's Keymail code landed under B's state: B's attempt is redeemed and
	// exchanged with B's verifier, which does not answer A's challenge. B's
	// action is burned, A's does not run.
	lu, _ := url.Parse(locA)
	fx.fk.mu.Lock()
	fx.fk.challenge = lu.Query().Get("code_challenge")
	fx.fk.expectCode = "code-for-a"
	fx.fk.authTime = time.Now()
	fx.fk.mu.Unlock()
	status, _, _ = get(t, c, fx.ts.URL+"/auth/stepup/callback?code=code-for-a&state="+url.QueryEscape(stateB))
	if status != http.StatusBadGateway {
		t.Fatalf("A's code under B's state = %d, want the failed exchange (502)", status)
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)
	wantRole(t, fx, "lee@keymail.dev", RoleMember)
	if n := countRows(t, fx, `SELECT COUNT(*) FROM pending_actions`); n != 1 {
		t.Fatalf("%d actions parked, want A's alone (B's burned by the failed exchange)", n)
	}
}

// TestStepUpCallbackReplaysOwnActionOnly: two attempts in one session; each
// callback replays its own parked action and leaves the other parked.
func TestStepUpCallbackReplaysOwnActionOnly(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	withLee(t, fx)
	locA := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev"))
	locB := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "lee@keymail.dev"))

	if status, loc, body := completeStepUp(t, fx, c, locB); status != http.StatusSeeOther {
		t.Fatalf("B's callback = %d -> %q:\n%s", status, loc, body)
	}
	wantRole(t, fx, "lee@keymail.dev", "")
	wantRole(t, fx, "kim@keymail.dev", RoleMember)
	if n := countRows(t, fx, `SELECT COUNT(*) FROM pending_actions`); n != 1 {
		t.Fatalf("%d actions parked after B's callback, want A's alone", n)
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM step_up_attempts WHERE state_hash = ? AND used_at IS NULL`,
		hashToken(redirectState(t, locA))); n != 1 {
		t.Fatal("B's callback spent A's attempt")
	}

	if status, loc, body := completeStepUp(t, fx, c, locA); status != http.StatusSeeOther {
		t.Fatalf("A's callback = %d -> %q:\n%s", status, loc, body)
	}
	wantRole(t, fx, "kim@keymail.dev", "")
	if n := countRows(t, fx, `SELECT COUNT(*) FROM pending_actions`); n != 0 {
		t.Fatalf("%d actions still parked", n)
	}
}

// TestStepUpTwoTabsBothOrders: one cookie jar, two attempts, completed in
// either order; each callback runs its own action only.
func TestStepUpTwoTabsBothOrders(t *testing.T) {
	for _, order := range []string{"first then second", "second then first"} {
		t.Run(order, func(t *testing.T) {
			fx, c, csrf := memberFixture(t)
			withLee(t, fx)
			locs := []string{
				gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev")),
				gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "lee@keymail.dev")),
			}
			who := []string{"kim@keymail.dev", "lee@keymail.dev"}
			seq := []int{0, 1}
			if order == "second then first" {
				seq = []int{1, 0}
			}
			for i, k := range seq {
				if status, loc, body := completeStepUp(t, fx, c, locs[k]); status != http.StatusSeeOther {
					t.Fatalf("callback %d = %d -> %q:\n%s", k, status, loc, body)
				}
				wantRole(t, fx, who[k], "")
				if i == 0 {
					wantRole(t, fx, who[1-k], RoleMember)
				}
			}
			if n := len(stepUpAttemptCookies(t, fx, c)); n != 0 {
				t.Fatalf("%d step-up cookies left after both callbacks", n)
			}
		})
	}
}

// TestStepUpCallbackRedeemedOnce: the same callback landed twice runs its
// action once. The second is refused before the exchange, whether the
// browser still has the cookie or not.
func TestStepUpCallbackRedeemedOnce(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	loc := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev"))
	state := redirectState(t, loc)
	if status, _, body := completeStepUp(t, fx, c, loc); status != http.StatusSeeOther {
		t.Fatalf("first callback = %d:\n%s", status, body)
	}
	wantRole(t, fx, "kim@keymail.dev", "")
	if n := len(stepUpAttemptCookies(t, fx, c)); n != 0 {
		t.Fatal("the redeemed attempt's cookie was not cleared")
	}
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	before := exchanges(fx)
	for _, withCookie := range []bool{false, true} {
		if withCookie {
			setJarCookie(fx, c, fx.srv.stepUpCookieName(state), state)
		}
		status, _, body := completeStepUp(t, fx, c, loc)
		if status != http.StatusBadRequest || !strings.Contains(body, "Confirmation expired") {
			t.Fatalf("second callback (cookie %v) = %d, want 400 Confirmation expired:\n%s", withCookie, status, body)
		}
	}
	if exchanges(fx) != before {
		t.Fatal("a redeemed attempt reached the code exchange again")
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)
}

// TestStepUpAttemptOtherSessionRefused: another browser session that has
// somehow got the attempt's cookie cannot land its callback; the attempt is
// not spent by that, and the browser that started it still can.
func TestStepUpAttemptOtherSessionRefused(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	withLee(t, fx)
	loc := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "lee@keymail.dev"))
	state := redirectState(t, loc)

	other := newBrowser(t)
	signUp(t, fx, other, "code-other-paul") // the same person, another browser
	setJarCookie(fx, other, fx.srv.stepUpCookieName(state), state)
	before := exchanges(fx)
	status, _, body := completeStepUp(t, fx, other, loc)
	if status != http.StatusBadRequest || !strings.Contains(body, "Confirmation expired") {
		t.Fatalf("callback in another session = %d, want 400 Confirmation expired:\n%s", status, body)
	}
	if exchanges(fx) != before {
		t.Fatal("another session's callback reached the code exchange")
	}
	wantRole(t, fx, "lee@keymail.dev", RoleMember)

	if status, _, body := completeStepUp(t, fx, c, loc); status != http.StatusSeeOther {
		t.Fatalf("the starting browser's callback = %d:\n%s", status, body)
	}
	wantRole(t, fx, "lee@keymail.dev", "")
}

// TestStepUpCancelAtKeymailBurnsAttempt: an error= return spends the attempt
// and burns its parked action; a fresh POST starts a new attempt that works.
func TestStepUpCancelAtKeymailBurnsAttempt(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	loc := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev"))
	state := redirectState(t, loc)
	status, _, body := get(t, c, fx.ts.URL+"/auth/stepup/callback?error=access_denied&state="+url.QueryEscape(state))
	if status != http.StatusOK || !strings.Contains(body, "Not confirmed") {
		t.Fatalf("cancelled callback = %d, want 200 Not confirmed:\n%s", status, body)
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM step_up_attempts WHERE state_hash = ? AND used_at IS NOT NULL`, hashToken(state)); n != 1 {
		t.Fatal("a cancelled callback left its attempt unused")
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM pending_actions`); n != 0 {
		t.Fatal("a cancelled callback left its action parked")
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)

	// Landing the same state again, now with a real code, is refused.
	setJarCookie(fx, c, fx.srv.stepUpCookieName(state), state)
	if status, _, _ := completeStepUp(t, fx, c, loc); status != http.StatusBadRequest {
		t.Fatalf("a cancelled attempt landed again = %d, want 400", status)
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)

	if status, _, body := postGated(t, fx, c, fx.u("/members/remove"), removeForm(csrf, "kim@keymail.dev")); status != http.StatusSeeOther {
		t.Fatalf("a new try = %d:\n%s", status, body)
	}
	wantRole(t, fx, "kim@keymail.dev", "")
}

// TestStepUpFourthAttemptRetiresOldest: a browser session holds at most
// three outstanding attempts. A fourth start retires the oldest: its cookie
// is cleared, its callback is refused and its action never runs, while the
// other three still complete. A used or expired attempt does not count, and
// each session has its own three.
func TestStepUpFourthAttemptRetiresOldest(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	withLee(t, fx)
	oldest := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "lee@keymail.dev"))
	var locs []string
	for i := 0; i < stepUpAttemptsMax; i++ {
		locs = append(locs, gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "kim@keymail.dev")))
	}
	oldState := redirectState(t, oldest)
	for _, ck := range stepUpAttemptCookies(t, fx, c) {
		if ck.Name == fx.srv.stepUpCookieName(oldState) {
			t.Fatal("the retired attempt's cookie was not cleared")
		}
	}
	if n := len(stepUpAttemptCookies(t, fx, c)); n != stepUpAttemptsMax {
		t.Fatalf("%d step-up cookies, want %d", n, stepUpAttemptsMax)
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM step_up_attempts WHERE used_at IS NULL`); n != stepUpAttemptsMax {
		t.Fatalf("%d live attempts, want %d", n, stepUpAttemptsMax)
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM pending_actions`); n != stepUpAttemptsMax {
		t.Fatalf("%d actions parked, want %d (the retired one burned)", n, stepUpAttemptsMax)
	}

	// The retired attempt's callback is refused before the exchange, even
	// with its cookie put back, and lee is never removed.
	setJarCookie(fx, c, fx.srv.stepUpCookieName(oldState), oldState)
	before := exchanges(fx)
	status, _, body := completeStepUp(t, fx, c, oldest)
	if status != http.StatusBadRequest || !strings.Contains(body, "Confirmation expired") {
		t.Fatalf("retired attempt's callback = %d, want 400 Confirmation expired:\n%s", status, body)
	}
	if exchanges(fx) != before {
		t.Fatal("a retired attempt reached the code exchange")
	}
	wantRole(t, fx, "lee@keymail.dev", RoleMember)

	// The three that stayed still complete.
	if status, _, body := completeStepUp(t, fx, c, locs[0]); status != http.StatusSeeOther {
		t.Fatalf("a kept attempt's callback = %d:\n%s", status, body)
	}
	wantRole(t, fx, "kim@keymail.dev", "")
	wantRole(t, fx, "lee@keymail.dev", RoleMember)

	// At the store: the fourth start retires exactly the oldest; another
	// session is untouched; an expired attempt is not counted, so a start
	// after the others lapsed retires nothing.
	ctx := context.Background()
	now := time.Now()
	var states []string
	for i := 0; i < stepUpAttemptsMax; i++ {
		st, retired, err := fx.st.StartStepUpAttempt(ctx, "sess-x", "paul@keymail.dev", "v", "p", stepUpBinding{}, now)
		if err != nil || len(retired) != 0 {
			t.Fatalf("start %d: retired %v, err %v", i, retired, err)
		}
		states = append(states, st)
	}
	if _, retired, err := fx.st.StartStepUpAttempt(ctx, "sess-y", "paul@keymail.dev", "v", "p", stepUpBinding{}, now); err != nil || len(retired) != 0 {
		t.Fatalf("another session's first: retired %v, err %v", retired, err)
	}
	_, retired, err := fx.st.StartStepUpAttempt(ctx, "sess-x", "paul@keymail.dev", "v", "p", stepUpBinding{}, now)
	if err != nil || len(retired) != 1 || retired[0] != hashToken(states[0]) {
		t.Fatalf("fourth start retired %v (err %v), want the oldest alone", retired, err)
	}
	if _, err := fx.st.RedeemStepUpAttempt(ctx, states[0], "sess-x", now); err != errStepUpAttemptGone {
		t.Fatalf("redeeming the retired attempt = %v, want errStepUpAttemptGone", err)
	}
	if _, retired, err := fx.st.StartStepUpAttempt(ctx, "sess-x", "paul@keymail.dev", "v", "p", stepUpBinding{},
		now.Add(stepUpFlowTTL+time.Second)); err != nil || len(retired) != 0 {
		t.Fatalf("a start after the others expired: retired %v, err %v", retired, err)
	}
}

// TestStepUpSignInGestureSpent: the sign-in callback records its auth_time
// too, so a gesture first seen at sign-in is not first for a later bound
// attempt.
func TestStepUpSignInGestureSpent(t *testing.T) {
	fx := newConsoleFixture(t)
	gesture := time.Now().Truncate(time.Second)
	fx.fk.mu.Lock()
	fx.fk.authTime = gesture
	fx.fk.mu.Unlock()
	c := newBrowser(t)
	signUp(t, fx, c, "code-signin-gesture")
	raw := sessionToken(t, fx, c)
	if n := countRows(t, fx, `SELECT COUNT(*) FROM spent_gestures WHERE address = ? AND auth_time = ?`,
		"paul@keymail.dev", gesture.Unix()); n != 1 {
		t.Fatal("the sign-in callback recorded no gesture")
	}
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	state, verifier := startBoundAttempt(t, fx, c, raw, stepUpBinding{ApprovalHash: hashToken("approval-a"), Stage: "requester"})
	landStepUpCallback(t, fx, c, state, verifier, "bound-after-signin")
	if at, first, _, err := fx.st.AttemptGesture(context.Background(), hashToken(state)); err != nil || first || !at.Equal(gesture) {
		t.Fatalf("bound attempt on the sign-in gesture: (%v, first %v, err %v), want (%v, not first)", at, first, err, gesture)
	}
}

// startBoundAttempt parks a removal of kim and starts a bound attempt for it
// directly at the store (the approve page that does this is a later task),
// with its cookie in c. It returns the state and verifier.
func startBoundAttempt(t *testing.T, fx *consoleFixture, c *http.Client, raw string, b stepUpBinding) (string, string) {
	t.Helper()
	now := time.Now()
	pending, err := fx.st.StashPendingAction(raw, "paul@keymail.dev", http.MethodPost,
		fx.path("/members/remove"), "address=kim%40keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	verifier, _ := NewVerifier()
	state, _, err := fx.st.StartStepUpAttempt(context.Background(), raw, "paul@keymail.dev", verifier, pending, b, now)
	if err != nil {
		t.Fatal(err)
	}
	setJarCookie(fx, c, fx.srv.stepUpCookieName(state), state)
	return state, verifier
}

// TestStepUpGestureRecordedForOrdinary: every verified callback records its
// gesture. An auth_time first seen on an ordinary action's callback is not
// first for a bound attempt, and of two bound attempts presenting one
// auth_time only the first is.
func TestStepUpGestureRecordedForOrdinary(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	withLee(t, fx)
	gesture := time.Now().Truncate(time.Second)
	fx.fk.mu.Lock()
	fx.fk.authTime = gesture
	fx.fk.mu.Unlock()

	loc := gateRedirect(t, fx, c, "/members/remove", removeForm(csrf, "lee@keymail.dev"))
	if status, _, body := completeStepUp(t, fx, c, loc); status != http.StatusSeeOther {
		t.Fatalf("ordinary callback = %d:\n%s", status, body)
	}
	var stateHash string
	if err := fx.st.db.QueryRow(`SELECT state_hash FROM spent_gestures WHERE address = ? AND auth_time = ?`,
		"paul@keymail.dev", gesture.Unix()).Scan(&stateHash); err != nil {
		t.Fatalf("the ordinary callback recorded no gesture: %v", err)
	}
	if stateHash != hashToken(redirectState(t, loc)) {
		t.Fatal("the gesture names another attempt")
	}

	// The same gesture presented on a bound attempt's callback is not first.
	b := stepUpBinding{ApprovalHash: hashToken("approval-a"), Stage: "requester"}
	state, verifier := startBoundAttempt(t, fx, c, csrf, b)
	landStepUpCallback(t, fx, c, state, verifier, "bound-a")
	at, first, gotB, err := fx.st.AttemptGesture(context.Background(), hashToken(state))
	if err != nil {
		t.Fatal(err)
	}
	if first || !at.Equal(gesture) || gotB != b {
		t.Fatalf("bound attempt gesture = (%v, first %v, %v), want (%v, not first, %v)", at, first, gotB, gesture, b)
	}

	// A new gesture on a bound attempt is first; the same one on a second
	// bound attempt is not.
	fresh := gesture.Add(time.Second)
	fx.fk.mu.Lock()
	fx.fk.authTime = fresh
	fx.fk.mu.Unlock()
	b2 := stepUpBinding{ApprovalHash: hashToken("approval-b"), Stage: "requester"}
	b3 := stepUpBinding{ApprovalHash: hashToken("approval-c"), Stage: "owner"}
	s2, v2 := startBoundAttempt(t, fx, c, csrf, b2)
	landStepUpCallback(t, fx, c, s2, v2, "bound-b")
	s3, v3 := startBoundAttempt(t, fx, c, csrf, b3)
	landStepUpCallback(t, fx, c, s3, v3, "bound-c")
	if _, first, _, err := fx.st.AttemptGesture(context.Background(), hashToken(s2)); err != nil || !first {
		t.Fatalf("first bound use of a new gesture: first %v, err %v; want first", first, err)
	}
	if _, first, gotB, err := fx.st.AttemptGesture(context.Background(), hashToken(s3)); err != nil || first || gotB != b3 {
		t.Fatalf("second bound use of one gesture: first %v, binding %v, err %v; want not first", first, gotB, err)
	}

	// An ordinary callback presenting an already spent gesture still works:
	// insert-or-ignore, the five-minute window as before.
	if err := fx.st.ClearStepUp(csrf); err != nil {
		t.Fatal(err)
	}
	if status, _, body := postGated(t, fx, c, fx.u("/members/remove"), removeForm(csrf, "kim@keymail.dev")); status != http.StatusSeeOther {
		t.Fatalf("ordinary callback with a spent gesture = %d:\n%s", status, body)
	}
	wantRole(t, fx, "kim@keymail.dev", "")
}

// TestStepUpBoundAttemptWritesNoStepUps: a bound attempt's callback does not
// make the browser fresh for other gated actions. Its replay meets the
// ordinary gate, which asks Keymail again.
func TestStepUpBoundAttemptWritesNoStepUps(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	b := stepUpBinding{ApprovalHash: hashToken("approval-a"), Stage: "requester"}
	state, verifier := startBoundAttempt(t, fx, c, csrf, b)
	status, loc, body := landStepUpCallback(t, fx, c, state, verifier, "bound-a")
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("bound replay of an ordinary gated action = %d -> %q, want the gate to ask Keymail again:\n%s", status, loc, body)
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM step_ups`); n != 0 {
		t.Fatalf("a bound attempt wrote %d step_ups rows", n)
	}
	if fx.st.FreshStepUp(csrf, "paul@keymail.dev", time.Now(), StepUpWindow) {
		t.Fatal("a bound attempt made the session fresh")
	}
	wantRole(t, fx, "kim@keymail.dev", RoleMember)
	// It did record its gesture, as first, with the auth_time on the attempt.
	if _, first, _, err := fx.st.AttemptGesture(context.Background(), hashToken(state)); err != nil || !first {
		t.Fatalf("bound attempt gesture: first %v, err %v; want first", first, err)
	}
}

// TestStepUpAttemptFromReplayOnly: the attempt's binding and state hash reach
// a handler only through the replay context, which a browser cannot send.
func TestStepUpAttemptFromReplayOnly(t *testing.T) {
	plain := httptest.NewRequest(http.MethodPost, "/sessions/approve", nil)
	if _, ok := stepUpAttemptFrom(plain); ok {
		t.Fatal("a plain request carries a step-up attempt")
	}
	if h := stepUpAttemptHash(plain); h != "" {
		t.Fatal("a plain request carries a step-up attempt hash")
	}
	b := stepUpBinding{ApprovalHash: "ab", Stage: "owner"}
	r := plain.WithContext(withStepUpAttempt(plain.Context(), "hash-1", b))
	if got, ok := stepUpAttemptFrom(r); !ok || got != b {
		t.Fatalf("stepUpAttemptFrom = %v %v, want %v", got, ok, b)
	}
	if stepUpAttemptHash(r) != "hash-1" {
		t.Fatal("the replay context lost the attempt's state hash")
	}
	if (stepUpBinding{}).String() != "" || b.String() != "ab:owner" {
		t.Fatalf("binding strings %q %q", (stepUpBinding{}).String(), b.String())
	}
	if got, err := parseStepUpBinding(b.String()); err != nil || got != b {
		t.Fatalf("parse(%q) = %v %v", b.String(), got, err)
	}
	if got, err := parseStepUpBinding(""); err != nil || got != (stepUpBinding{}) {
		t.Fatalf("parse(\"\") = %v %v", got, err)
	}
}

// TestStepUpAttemptsPruned: attempts and spent gestures older than a day go
// on the next start.
func TestStepUpAttemptsPruned(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	old := time.Now().Add(-25 * time.Hour)
	state, _, err := fx.st.StartStepUpAttempt(ctx, "sess-old", "paul@keymail.dev", "v", "p", stepUpBinding{}, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RecordGesture(ctx, state, "paul@keymail.dev", old, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.st.StartStepUpAttempt(ctx, "sess-new", "paul@keymail.dev", "v", "p", stepUpBinding{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM step_up_attempts WHERE state_hash = ?`, hashToken(state)); n != 0 {
		t.Fatal("a day-old attempt survived")
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM spent_gestures`); n != 0 {
		t.Fatal("a day-old spent gesture survived")
	}
}

// TestStepUpPurgeExpiredPrunes: the write-path housekeeping (PurgeExpired)
// prunes expired attempts and day-old spent gestures on its own, with no
// further step-up started, so a console whose people only sign in still
// sheds them (Astra Task 1 review).
func TestStepUpPurgeExpiredPrunes(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now()
	const addr = "paul@keymail.dev"
	// The live attempt first: each start prunes by its own clock, so the
	// older starts after it cannot have pruned it, and nothing starts after
	// the old rows exist.
	live, _, err := fx.st.StartStepUpAttempt(ctx, "sess-live", addr, "v", "p", stepUpBinding{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RecordGesture(ctx, live, addr, now, false); err != nil {
		t.Fatal(err)
	}
	// Expired more than one flow TTL ago (the grace a replay in flight
	// needs); a day old would be pruned by the older rule anyway.
	lapsed, _, err := fx.st.StartStepUpAttempt(ctx, "sess-lapsed", addr, "v", "p", stepUpBinding{}, now.Add(-2*stepUpFlowTTL-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// Expired a minute ago: inside the grace, kept.
	justExpired, _, err := fx.st.StartStepUpAttempt(ctx, "sess-grace", addr, "v", "p", stepUpBinding{}, now.Add(-stepUpFlowTTL-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	old := now.Add(-25 * time.Hour)
	ancient, _, err := fx.st.StartStepUpAttempt(ctx, "sess-old", addr, "v", "p", stepUpBinding{}, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RecordGesture(ctx, ancient, addr, old, false); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeExpired(now); err != nil {
		t.Fatal(err)
	}
	for name, state := range map[string]string{"expired": lapsed, "day-old": ancient} {
		if n := countRows(t, fx, `SELECT COUNT(*) FROM step_up_attempts WHERE state_hash = ?`, hashToken(state)); n != 0 {
			t.Fatalf("PurgeExpired kept the %s attempt", name)
		}
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM spent_gestures WHERE auth_time = ?`, old.Unix()); n != 0 {
		t.Fatal("PurgeExpired kept a day-old spent gesture")
	}
	for name, state := range map[string]string{"live": live, "just-expired": justExpired} {
		if n := countRows(t, fx, `SELECT COUNT(*) FROM step_up_attempts WHERE state_hash = ?`, hashToken(state)); n != 1 {
			t.Fatalf("PurgeExpired removed the %s attempt", name)
		}
	}
	if n := countRows(t, fx, `SELECT COUNT(*) FROM spent_gestures WHERE auth_time = ?`, now.Unix()); n != 1 {
		t.Fatal("PurgeExpired removed a recent spent gesture")
	}
}

// TestStepUpBoundReplayCarriesAttempt: a bound attempt completed through the
// real callback (fake Keymail, handleStepUpCallback, resume) reaches the
// replayed handler as a replay that carries exactly the redeemed attempt's
// state hash and the binding set at start. It fails if the callback stops
// attaching the attempt to the replay's context (Astra Task 1 review).
func TestStepUpBoundReplayCarriesAttempt(t *testing.T) {
	fx, c, raw := memberFixture(t)
	const route = "/test/bound-replay"
	type seen struct {
		replay  bool
		hash    string
		binding stepUpBinding
		ok      bool
	}
	got := make(chan seen, 1)
	router := fx.srv.handler
	fx.srv.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != route {
			router.ServeHTTP(w, r)
			return
		}
		b, ok := stepUpAttemptFrom(r)
		got <- seen{replay: stepUpReplay(r), hash: stepUpAttemptHash(r), binding: b, ok: ok}
		w.WriteHeader(http.StatusNoContent)
	})
	b := stepUpBinding{ApprovalHash: hashToken("approval-a"), Stage: "owner"}
	now := time.Now()
	pending, err := fx.st.StashPendingAction(raw, "paul@keymail.dev", http.MethodPost, route, "x=1", now)
	if err != nil {
		t.Fatal(err)
	}
	verifier, _ := NewVerifier()
	state, _, err := fx.st.StartStepUpAttempt(context.Background(), raw, "paul@keymail.dev", verifier, pending, b, now)
	if err != nil {
		t.Fatal(err)
	}
	setJarCookie(fx, c, fx.srv.stepUpCookieName(state), state)
	status, _, body := landStepUpCallback(t, fx, c, state, verifier, "bound-replay")
	var s seen
	select {
	case s = <-got:
	default:
		t.Fatalf("the callback never replayed into the parked route: %d\n%s", status, body)
	}
	if !s.replay {
		t.Fatal("the replayed request is not marked as a step-up replay")
	}
	if s.hash != hashToken(state) {
		t.Fatalf("replay carries attempt hash %q, want the redeemed attempt's %q", s.hash, hashToken(state))
	}
	if !s.ok || s.binding != b {
		t.Fatalf("replay carries binding %v (ok %v), want %v", s.binding, s.ok, b)
	}
}
