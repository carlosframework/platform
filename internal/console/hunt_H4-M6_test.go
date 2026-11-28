package console

// Hunt H4-M6 (verifier, opus): an unauthenticated client that knows only a
// victim's address opens its own sign-in flows for that address and spends
// the address-wide wrong-code budget (10 a day) with junk codes. The victim's
// own correct code, in its own flow from another IP, is then refused.
//
// The assertions are the SECURE behaviour (the victim's right code still signs
// in / still confirms the step-up). They fail on current code.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const huntM6AttackerAddr = "203.0.113.66:40000"

// huntM6Attacker posts form to path through the production router from a
// non-loopback client holding only its own flow cookie. It sends neither
// Origin nor Sec-Fetch-Site, as a script would (sameOrigin lets that pass).
func huntM6Attacker(t *testing.T, fx *consoleFixture, flow, path string, form url.Values) (int, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.RemoteAddr = huntM6AttackerAddr
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: flowCookie, Value: flow})
	w := httptest.NewRecorder()
	fx.srv.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// huntM6Burn is the attack: two attacker flows for addr, five junk codes in
// each. Twelve requests from one IP.
func huntM6Burn(t *testing.T, fx *consoleFixture, addr string) {
	t.Helper()
	for _, flow := range []string{
		"attacker-flow-one-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"attacker-flow-two-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	} {
		status, body := huntM6Attacker(t, fx, flow, "/auth/continue", url.Values{"address": {addr}})
		if status != http.StatusOK || !strings.Contains(body, esc(copyText("check.sent", "address", addr))) {
			t.Fatalf("attacker continue = %d:\n%s", status, body)
		}
		for i := 1; i <= emailCodeAttempts; i++ {
			status, body := huntM6Attacker(t, fx, flow, "/auth/email/code", url.Values{"code": {"zzzzzz"}})
			want := "check.code_wrong"
			if i == emailCodeAttempts {
				want = "check.code_used_up"
			}
			if status != http.StatusOK || !strings.Contains(body, esc(copyText(want))) {
				t.Fatalf("attacker junk code %d = %d, want %s:\n%s", i, status, want, body)
			}
		}
	}
}

func TestHunt_H4_M6_SigninCodeLockout(t *testing.T) {
	fx, m := newEmailFixture(t, true)
	const addr = "victim@example.com"
	lookupAnswers(fx, addr, http.StatusNotFound)
	victim := newBrowser(t)
	code, link := askSignin(t, fx, m, victim, addr, "")

	huntM6Burn(t, fx, addr)
	if n := len(m.sentCopy()); n != 1 {
		t.Logf("console mailer sent %d messages (the attacker's flows were held, not sent)", n)
	}

	// SECURE: the victim's own right code, in the victim's own flow and from
	// the victim's own IP, signs the victim in.
	status, loc, body := postCode(t, fx, victim, code)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/a/") {
		throttled := strings.Contains(body, esc(copyText("check.code_throttled")))
		t.Errorf("H4-M6: victim's correct sign-in code after an attacker's 10 junk codes from %s = %d -> %q (throttled page: %v); want 303 into an account",
			huntM6AttackerAddr, status, loc, throttled)
	}

	// Residual (not the assertion under test): the emailed link still works.
	if signedOut(t, fx, victim) {
		other := newBrowser(t)
		_, _, nonce := openLink(t, fx, other, link)
		if status, loc, _ := postLink(t, fx, other, link, nonce); status != http.StatusSeeOther || !strings.HasPrefix(loc, "/a/") {
			t.Errorf("link after lockout = %d -> %q", status, loc)
		} else {
			t.Log("the emailed link still signs in after the lockout")
		}
	}
}

func TestHunt_H4_M6_StepUpCodeLockout(t *testing.T) {
	fx, m := newEmailFixture(t, true)
	c := newBrowser(t)
	raw, base := emailOwnerWorld(t, fx, m, c)
	code, _ := askStepUp(t, fx, m, c, raw, base)

	huntM6Burn(t, fx, "bob@example.com")

	// SECURE: bob's right step-up code confirms the held removal.
	status, loc, body := postStepUpCode(t, fx, c, code)
	if status != http.StatusSeeOther || loc != base+"/team" {
		throttled := strings.Contains(body, esc(copyText("check.code_throttled")))
		t.Errorf("H4-M6: victim's correct step-up code after an attacker's 10 junk sign-in codes = %d -> %q (throttled page: %v); want 303 -> %s/team",
			status, loc, throttled, base)
	}
}
