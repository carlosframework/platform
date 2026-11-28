package console

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
)

func TestHunt_H4_M7_MemberCannotDetachDomain(t *testing.T) {
	fx, member := huntInstanceFixture(t, "hunt-m7")
	owner := huntCLIToken(t, fx, "paul@keymail.dev", "hunt-m7-owner")
	attachDomain(t, fx, owner, "hunt.example.com", "go.tito.io")
	fx.setUser("alice@keymail.dev")
	browser := newBrowser(t)
	signUp(t, fx, browser, "hunt-m7-browser")
	if code, _, _ := postForm(t, browser, fx.u("/apps/titogo/domains/detach"), url.Values{"csrf": {sessionToken(t, fx, browser)}, "host": {"hunt.example.com"}, "confirm": {"hunt.example.com"}}); code != http.StatusNotFound {
		t.Fatalf("browser member control: %d", code)
	}
	code, _, out := rawReq(t, http.MethodDelete, domainsURL(fx, fx.sqid, "titogo")+"/hunt.example.com", member, "")
	claim, err := domains.GetClaim(context.Background(), fx.rel, "hunt.example.com")
	if code != http.StatusForbidden && code != http.StatusNotFound || err != nil || claim == nil {
		t.Errorf("member detached domain: status=%d claim_present=%v read_error=%v; want refusal and original claim; response=%s", code, claim != nil, err, out)
	}
}
