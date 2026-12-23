package console

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

func personURL(fx *consoleFixture, addr string) string {
	return fx.ts.URL + "/api/cli/ops/people/" + url.PathEscape(addr)
}

func TestPersonLookupIsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := "owner" + acct.Sqid + "@example.com"
	token := cliToken(t, fx, owner, "code-person-owner")
	// Even about themselves: the door does not exist for them.
	if status, body := getRaw(t, personURL(fx, owner), token); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("= %d %q, want the stdlib 404", status, body)
	}
}

func TestPersonLookupNamesAccountsAndApps(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := "owner" + acct.Sqid + "@example.com"
	if _, err := fx.st.CreateAppIn(acct.ID, "shop", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	cliToken(t, fx, owner, "code-person-signin") // they have signed in
	token := planOperatorToken(t, fx, "ops@keymail.dev", "code-person-ops")
	// Typed in capitals, it is still the same person.
	status, out := getJSON(t, personURL(fx, "OWNER"+acct.Sqid+"@Example.com"), token)
	if status != http.StatusOK || out["address"] != owner {
		t.Fatalf("= %d %v", status, out)
	}
	accts, _ := out["accounts"].([]any)
	if len(accts) != 1 {
		t.Fatalf("accounts = %v", out["accounts"])
	}
	a := accts[0].(map[string]any)
	apps, _ := a["apps"].([]any)
	if a["account"] != acct.Sqid || a["role"] != RoleOwner || len(apps) != 1 || apps[0] != "shop" {
		t.Fatalf("account = %v", a)
	}
	status, out = getJSON(t, personURL(fx, "nobody@example.com"), token)
	if status != http.StatusNotFound || out["code"] != "no_person" {
		t.Fatalf("a stranger = %d %v, want 404 no_person", status, out)
	}
}
