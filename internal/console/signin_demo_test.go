package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestSigninDemoAppSentence: an app the console's own table marks as a demo
// is refused by the shared guard, which at the three sign-in doors says the
// reviewed sentence; every other door says what it said.
func TestSigninDemoAppSentence(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.sql(t, `UPDATE apps SET demo_id = 'd1' WHERE app = ?`, fx.app)
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if code, _, a := fx.door(t, m, fx.app, fx.ownerTok); code != 409 || a.Error != "demo apps cannot have a sign-in gate" {
			t.Errorf("%s = %d %q", m, code, a.Error)
		}
	}
	c, csrf := fx.browser(t, fx.owner)
	for _, action := range []string{"on", "off"} {
		if code, _, body := fx.form(t, c, action, csrf); code != 409 || !strings.Contains(body, "demo apps cannot have a sign-in gate") {
			t.Errorf("form %s = %d", action, code)
		}
	}
	fx.wantState(t, "a demo app", "none")
	code, _, body := rawReq(t, http.MethodPatch, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/instances/"+fx.host, fx.ownerTok, `{"steering":"latency"}`)
	if code != 409 || jsonErrorText(t, body) != demoCopy["DEMO-POLICY"] {
		t.Errorf("another API door = %d %s", code, body)
	}
	if code, _, body := postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/gate", url.Values{"csrf": {csrf}, "host": {fx.host}, "action": {"clear"}}); code != 409 || strings.Contains(body, "sign-in gate") {
		t.Errorf("another form = %d", code)
	}
}
