package console

import (
	"net/http"
	"strings"
	"testing"
)

// The legacy gate-pass door on a sign-in app (#852, spec §7; plan Task 13).

const signinLegacyPassMsg409 = "this app has a sign-in gate. update carlos to watch its deploys"

func (fx *signinSetFx) legacyPass(t *testing.T, token string) (int, string) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/instances/"+fx.host+"/gate-pass", token, "{}")
	return code, body
}

// TestSigninLegacyPassDoorRefusesSigninRecord: a record carrying signin,
// with no row on this console, mints no v1 cookie.
func TestSigninLegacyPassDoorRefusesSigninRecord(t *testing.T) {
	fx := newSigninSetFx(t)
	if code, body := fx.legacyPass(t, fx.ownerTok); code != 200 {
		t.Fatalf("a password-gated app's pass = %d %s", code, body)
	}
	fx.rawRecord(t, func(m map[string]any) {
		m["signin"] = map[string]any{"console": "https://console.test", "gen": 1, "gid": strings.Repeat("a", 32)}
	})
	if code, body := fx.legacyPass(t, fx.ownerTok); code != 409 || !strings.Contains(body, signinLegacyPassMsg409) || strings.Contains(body, "value") {
		t.Fatalf("a sign-in record's legacy pass = %d %s", code, body)
	}
}

// TestSigninLegacyPassDoorProtectedBeforeConverge: the row commits before
// the record changes, so the record still reads as a password gate; the SQL
// check refuses it, while on and while switching off.
func TestSigninLegacyPassDoorProtectedBeforeConverge(t *testing.T) {
	fx := newSigninSetFx(t)
	for _, st := range signinProtectedStates {
		setSigninGate(t, fx.st, fx.acctID, fx.app, st.state, st.gen, st.done)
		if code, body := fx.legacyPass(t, fx.ownerTok); code != 409 || !strings.Contains(body, signinLegacyPassMsg409) {
			t.Errorf("%s: legacy pass = %d %s", st.name, code, body)
		}
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
	if code, body := fx.legacyPass(t, fx.ownerTok); code != 200 {
		t.Errorf("a finished off: legacy pass = %d %s", code, body)
	}
}
