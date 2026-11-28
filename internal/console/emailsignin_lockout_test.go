package console

// Review round 1 on H4-M5/H4-M6 (Astra): an unauthenticated requester must
// not exhaust another browser's authentication budget, nor learn whether the
// console knows an address.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// skewLimits moves fx's limit clock (only) forward on demand, so a test can
// step past the 60-second resend gap without sleeping. Challenges keep real
// time, so nothing expires.
func skewLimits(fx *consoleFixture) (advance func(time.Duration)) {
	var off atomic.Int64
	fx.srv.limits.now = func() time.Time { return time.Now().Add(time.Duration(off.Load())) }
	return func(d time.Duration) { off.Add(int64(d)) }
}

// postAs posts form to path through the production router from ip, holding
// only its own flow cookie, as a script would.
func postAs(t *testing.T, fx *consoleFixture, ip, flow, path string, form url.Values) (int, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.RemoteAddr = ip
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: flowCookie, Value: flow})
	w := httptest.NewRecorder()
	fx.srv.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// Astra's scenario: the attacker waits out the resend gap twice, so both of
// its flows get SENT challenges (two real emails to the victim), and spends
// five wrong codes on each. The victim's own code, in its own flow, still
// signs in.
func TestSentFlowsCannotLockTheOwnersCode(t *testing.T) {
	fx, m := newEmailFixture(t, true)
	advance := skewLimits(fx)
	const addr = "victim@example.com"
	lookupAnswers(fx, addr, http.StatusNotFound)
	victim := newBrowser(t)
	code, _ := askSignin(t, fx, m, victim, addr, "")

	for i, flow := range []string{
		"attacker-sent-flow-one-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"attacker-sent-flow-two-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	} {
		advance(emailResendGap + time.Second)
		before := len(m.sentCopy())
		if status, _ := postAs(t, fx, huntM6AttackerAddr, flow, "/auth/continue", url.Values{"address": {addr}}); status != http.StatusOK {
			t.Fatalf("attacker continue %d = %d", i+1, status)
		}
		waitChallengeSent(t, fx, 1)
		if len(m.sentCopy()) != before+1 {
			t.Fatalf("attacker flow %d was not sent an email; the scenario needs sent challenges", i+1)
		}
		for j := 1; j <= emailCodeAttempts; j++ {
			want := "check.code_wrong"
			if j == emailCodeAttempts {
				want = "check.code_used_up"
			}
			status, body := postAs(t, fx, huntM6AttackerAddr, flow, "/auth/email/code", url.Values{"code": {"zzzzzz"}})
			if status != http.StatusOK || !strings.Contains(body, esc(copyText(want))) {
				t.Fatalf("attacker junk code %d in flow %d = %d, want %s", j, i+1, status, want)
			}
		}
	}
	status, loc, body := postCode(t, fx, victim, code)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("victim's right code after ten wrong codes on two sent attacker flows = %d -> %q (throttled: %v); want 303 into an account",
			status, loc, strings.Contains(body, esc(copyText("check.code_throttled"))))
	}
}

// Astra's oracle: with the console-wide stranger budget full and the
// attacker's IP out of sends, a third flow from a fresh IP is SENT for a
// known address and HELD for an unknown one. Every response the attacker
// sees, at every step, must be byte-identical either way.
func TestKnownAndUnknownAddressAnswerAlike(t *testing.T) {
	const target = "target@example.com"
	run := func(known bool) []string {
		fx, _ := newEmailFixture(t, true)
		lookupAnswers(fx, target, http.StatusNotFound)
		if known {
			if err := fx.st.CreateAccount(42, "cdef", "target", target, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		const attackerIP, freshIP = "203.0.113.66:40000", "198.51.100.7:40000"
		// Spend the attacker IP's sends, then the rest of the stranger budget.
		for i := 0; i < signinPerIPHour; i++ {
			if !fx.srv.limits.signinSend(fmt.Sprintf("a%d@example.org", i), "203.0.113.66") {
				t.Fatal("setup: attacker send refused")
			}
		}
		for i := signinPerIPHour; i < signinGlobalHour; i++ {
			if !fx.srv.limits.signinSend(fmt.Sprintf("g%d@example.org", i), fmt.Sprintf("10.1.%d.%d", i/250, i%250)) {
				t.Fatal("setup: filler send refused")
			}
		}
		var seen []string
		step := func(ip, flow, path string, form url.Values) {
			status, body := postAs(t, fx, ip, flow, path, form)
			seen = append(seen, fmt.Sprintf("%s %s %d\n%s", ip, path, status, strings.ReplaceAll(body, fx.ts.URL, "ORIGIN")))
		}
		flows := []struct{ ip, flow string }{
			{attackerIP, "oracle-flow-one-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			{attackerIP, "oracle-flow-two-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			{freshIP, "oracle-flow-three-ccccccccccccccccccccccccccccccccccc"},
		}
		for _, f := range flows {
			step(f.ip, f.flow, "/auth/continue", url.Values{"address": {target}})
			for j := 0; j <= emailCodeAttempts; j++ { // one past the burn
				step(f.ip, f.flow, "/auth/email/code", url.Values{"code": {"zzzzzz"}, "address": {target}})
			}
		}
		if known {
			waitChallengeSent(t, fx, 1) // flow three's email to the known address
		}
		return seen
	}
	known, unknown := run(true), run(false)
	if len(known) != len(unknown) {
		t.Fatalf("%d steps known, %d unknown", len(known), len(unknown))
	}
	for i := range known {
		if known[i] != unknown[i] {
			t.Errorf("step %d differs between a known and an unknown address:\nknown:\n%s\nunknown:\n%s", i+1, known[i], unknown[i])
		}
	}
}

// fillStrangerCap spends the console-wide send budget on strangers from
// filler IPs, as a flood of unrelated requests would.
func fillStrangerCap(t *testing.T, fx *consoleFixture, tag string) {
	t.Helper()
	for i := 0; ; i++ {
		if !fx.srv.limits.signinSend(fmt.Sprintf("fill-%s-%d@example.net", tag, i), fmt.Sprintf("10.%d.%d.%d", 100+i/65000, i/250%250, i%250)) {
			return
		}
		if i > 10*signinGlobalHour {
			t.Fatal("console-wide cap never filled")
		}
	}
}

// Astra's review-2 sequence: with the stranger budget full, one flow asks
// for an unknown seed address, spends four wrong codes, then asks for the
// target, and types one more wrong code. Known or not, the last answer is
// the same (both replace the challenge and reset its attempts).
func TestR2ReplacementDoesNotRevealAKnownAddress(t *testing.T) {
	const target, seedAddr = "target@example.com", "seed@example.org"
	run := func(known bool) []string {
		fx, _ := newEmailFixture(t, true)
		lookupAnswers(fx, target, http.StatusNotFound)
		lookupAnswers(fx, seedAddr, http.StatusNotFound)
		if known {
			if err := fx.st.CreateAccount(42, "cdef", "target", target, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		fillStrangerCap(t, fx, "r2")
		const ip, flow = "198.51.100.9:40000", "r2-flow-dddddddddddddddddddddddddddddddddddddddd"
		var seen []string
		step := func(path string, form url.Values) {
			status, body := postAs(t, fx, ip, flow, path, form)
			seen = append(seen, fmt.Sprintf("%s %d\n%s", path, status, strings.ReplaceAll(body, fx.ts.URL, "ORIGIN")))
		}
		step("/auth/continue", url.Values{"address": {seedAddr}})
		for i := 0; i < emailCodeAttempts-1; i++ {
			step("/auth/email/code", url.Values{"code": {"zzzzzz"}})
		}
		step("/auth/continue", url.Values{"address": {target}})
		step("/auth/email/code", url.Values{"code": {"zzzzzz"}})
		if known {
			waitChallengeSent(t, fx, 1)
		}
		return seen
	}
	known, unknown := run(true), run(false)
	for i := range known {
		if known[i] != unknown[i] {
			t.Errorf("step %d differs between a known and an unknown target:\nknown:\n%s\nunknown:\n%s", i+1, known[i], unknown[i])
		}
	}
	if last := known[len(known)-1]; !strings.Contains(last, esc(copyText("check.code_wrong"))) {
		t.Errorf("the code after asking for the target = %s; want a wrong code on a fresh challenge", last)
	}
}
