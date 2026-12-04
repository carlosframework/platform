package console

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestCanonicalIdentity(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"sam@keymail.dev", "sam@keymail.dev", true},
		{"  Sam@Keymail.DEV ", "sam@keymail.dev", true},
		{"paul@localhost:6245", "paul@localhost:6245", true},
		{"ſam@keymail.dev", "", false},     // U+017F: folds to "s" under EqualFold
		{"Kim@keymail.dev", "", false},     // Kelvin sign: strings.ToLower makes it "k"
		{"sİm@keymail.dev", "", false},     // dotted capital I
		{"sam@keymail.dev\x00", "", false}, // control byte
		{"sam keymail.dev", "", false},
		{"sam@", "", false},
		{"", "", false},
	} {
		got, ok := canonicalIdentity(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("canonicalIdentity(%q) = %q %v, want %q %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if isCanonicalIdentity("Sam@keymail.dev") || !isCanonicalIdentity("sam@keymail.dev") {
		t.Error("isCanonicalIdentity must accept only an already-canonical address")
	}
	if identityListed([]string{"ſam@keymail.dev", "Kim@keymail.dev"}, "sam@keymail.dev") ||
		identityListed([]string{"Kim@keymail.dev"}, "kim@keymail.dev") {
		t.Error("a non-ASCII allowlist entry matched an ASCII identity")
	}
	if !identityListed([]string{" Sam@Keymail.dev "}, "sam@keymail.dev") {
		t.Error("an operator's mixed-case entry no longer names its canonical identity")
	}
}

// Every operator allowlist goes through identityListed: the intended
// principal (the canonical form of a mixed-case entry) passes, and neither a
// fold twin in the list nor a non-canonical principal does.
func TestOperatorAllowlistsUseTheContract(t *testing.T) {
	fx := newConsoleFixture(t)
	list := []string{" Sam@Keymail.dev ", "ſue@keymail.dev", "\u212aim@keymail.dev"}
	fx.srv.cfg.StoreOperators = list
	fx.srv.cfg.RelayOperators = list
	fx.srv.cfg.MailOperators = list
	fx.srv.cfg.SystemOperators = list
	for name, gate := range map[string]func(string) bool{
		"store":  fx.srv.storeOperator,
		"relay":  fx.srv.relayOperator,
		"mail":   fx.srv.mailOperator,
		"system": fx.srv.systemOperator,
	} {
		if !gate("sam@keymail.dev") {
			t.Errorf("%s: the intended operator sam@keymail.dev is refused", name)
		}
		for _, twin := range []string{"Sam@keymail.dev", "sue@keymail.dev", "kim@keymail.dev"} {
			if gate(twin) {
				t.Errorf("%s: %s passed the allowlist", name, twin)
			}
		}
	}
}

// legacyCLIToken is cliToken for an address sign-in now refuses (identity.go):
// a session row made directly, as one from before the contract would be, with
// fresh presence, then the real device-approval flow. Tests use it to keep
// checking the layers BEHIND sign-in (operator allowlists) against principals
// that can no longer be produced through the front door.
func legacyCLIToken(t *testing.T, fx *consoleFixture, address string) string {
	t.Helper()
	browser, raw := legacyBrowser(t, fx, address)
	_, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "test@harness"}, "")
	userCode, deviceCode := str(t, start, "user_code"), str(t, start, "device_code")
	if code, _, body := postGated(t, fx, browser, fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"approve"}, "csrf": {raw}}); code != http.StatusOK {
		t.Fatalf("approve = %d:\n%s", code, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	tok := str(t, poll, "token")
	if tok == "" {
		t.Fatalf("no token from poll: %v", poll)
	}
	return tok
}

// recipientSet is the addresses a run would write to and the ones it could
// not, together: everything the run treats as a recipient. An error is the
// "<error>" key, which no assertion here accepts.
func recipientSet(run *alertRun, err error) map[string]bool {
	if err != nil {
		return map[string]bool{"<error>": true}
	}
	out := map[string]bool{}
	for _, g := range run.to {
		out[g.address] = true
	}
	for _, m := range run.missing {
		out[m] = true
	}
	return out
}

// H4-M11 round 2: stored principals are matched exactly. With a legacy
// operator row Sam@keymail.dev and an ordinary user sam@keymail.dev (who holds
// a grant but no operator bit), no recipient resolution may hand the legacy
// operator's notices to the lower-case twin, and the legacy row itself is
// skipped rather than rewritten.
func TestRecipientsNeverReachALowerCaseTwin(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	const legacy, twin = "Sam@keymail.dev", "sam@keymail.dev"
	if err := fx.st.SetOperator(legacy, true); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{legacy, twin} {
		if err := fx.st.SetGrantToken(a, "tok-"+a, now); err != nil {
			t.Fatal(err)
		}
	}
	if op, _ := fx.st.IsOperator(twin); op {
		t.Fatal("setup: the twin is an operator")
	}

	got := recipientSet(fx.srv.alertRecipients())
	if got[twin] || got[legacy] || got["<error>"] {
		t.Errorf("alert recipients = %v: want neither the twin nor the non-canonical legacy row", got)
	}

	fx.srv.cfg.StoreOperators = []string{legacy, twin}
	got = recipientSet(fx.srv.storeNotificationRecipients())
	if got[twin] || got[legacy] || got["<error>"] {
		t.Errorf("store notification recipients = %v: the twin holds no operator bit", got)
	}

	got = recipientSet(fx.srv.grantRecipients([]string{legacy}))
	if got[twin] || got[legacy] || got["<error>"] {
		t.Errorf("grantRecipients(%s) = %v: want it skipped, never lower-cased", legacy, got)
	}

	// The intended principal still receives: a canonical operator.
	if err := fx.st.SetOperator("kim@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetGrantToken("kim@keymail.dev", "tok-kim", now); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.StoreOperators = []string{" Kim@Keymail.dev "}
	if got := recipientSet(fx.srv.storeNotificationRecipients()); !got["kim@keymail.dev"] {
		t.Errorf("store notification recipients = %v, want kim@keymail.dev", got)
	}
}

// legacyBrowser is a browser holding a session for address made directly, as
// one from before the identity contract would be, with fresh presence.
func legacyBrowser(t *testing.T, fx *consoleFixture, address string) (*http.Client, string) {
	t.Helper()
	now := time.Now()
	raw, err := fx.st.CreateSessionMethod(address, "", MethodKeymail, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordStepUp(raw, address, now, now); err != nil {
		t.Fatal(err)
	}
	browser := newBrowser(t)
	u, _ := url.Parse(fx.ts.URL)
	browser.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: raw, Path: "/"}})
	return browser, raw
}

// H4-M11 final cut: a legacy non-canonical session or CLI token cannot mint
// an account through any console door. Nothing reaches the bucket, so no
// manifest can name the lower-case twin, and materialising the bucket into a
// fresh database never makes the twin an owner.
func TestLegacyOwnerCannotMint(t *testing.T) {
	const legacy, twin = "Sam@keymail.dev", "sam@keymail.dev"
	doors := map[string]func(t *testing.T, fx *consoleFixture){
		"landing": func(t *testing.T, fx *consoleFixture) {
			c, _ := legacyBrowser(t, fx, legacy)
			get(t, c, fx.ts.URL+"/")
		},
		"POST /accounts/new": func(t *testing.T, fx *consoleFixture) {
			c, raw := legacyBrowser(t, fx, legacy)
			postForm(t, c, fx.ts.URL+"/accounts/new", url.Values{"csrf": {raw}, "name": {"shop"}})
		},
		"POST /auth/cli/accounts": func(t *testing.T, fx *consoleFixture) {
			token := legacyCLIToken(t, fx, legacy)
			if st, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "shop"}, token); st == http.StatusOK {
				t.Errorf("legacy CLI token minted an account: %v", out)
			}
		},
	}
	for name, door := range doors {
		t.Run(name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			ctx := t.Context()
			before, err := fx.rel.List(ctx, "accounts/")
			if err != nil {
				t.Fatal(err)
			}
			door(t, fx)
			after, err := fx.rel.List(ctx, "accounts/")
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Errorf("a legacy owner wrote to the bucket: %v -> %v", before, after)
			}
			for _, a := range []string{legacy, twin} {
				if accts, _ := fx.st.AccountsFor(a); len(accts) != 0 {
					t.Errorf("AccountsFor(%s) = %+v, want none", a, accts)
				}
			}
			fresh := openTestStore(t)
			if _, err := MaterializeAccounts(ctx, fx.rel, fresh); err != nil {
				t.Fatal(err)
			}
			if accts, _ := fresh.AccountsFor(twin); len(accts) != 0 {
				t.Errorf("materialising into a fresh database made the twin an owner: %+v", accts)
			}
		})
	}
}
