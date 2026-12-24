package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

const modOwner = "paul@example.test"

// TestModeratorMint: minted only in the ops account and bound to no app,
// and it lives ModeratorTTL from the mint and again from each rotate.
func TestModeratorMint(t *testing.T) {
	fx := newConsoleFixture(t)
	st := fx.st
	now := time.Now().Truncate(time.Second)
	acct := planAccount(t, fx, 501)
	owner := "owner" + acct.Sqid + "@example.com"
	if _, err := st.NewServicePrincipal(acct.ID, "mod", "", svcrole.Moderator, owner, now); !errors.Is(err, ErrModeratorOpsOnly) {
		t.Errorf("outside the ops account = %v, want ErrModeratorOpsOnly", err)
	}
	defer mintAsOwner(t, st, OpsAccountID, modOwner)()
	if _, err := st.NewServicePrincipal(OpsAccountID, "mod", "kass", svcrole.Moderator, modOwner, now); !errors.Is(err, ErrAppScopedModerator) {
		t.Errorf("bound to an app = %v, want ErrAppScopedModerator", err)
	}
	raw, err := st.NewServicePrincipal(OpsAccountID, "mod", "", svcrole.Moderator, modOwner, now)
	if err != nil {
		t.Fatal(err)
	}
	end := now.Add(ModeratorTTL)
	if p, ok := st.CLIPrincipal(raw, end); !ok || p.Role != svcrole.Moderator || p.AccountID != OpsAccountID || p.App != "" {
		t.Errorf("at its last second = %+v %v, want it to resolve", p, ok)
	}
	if _, ok := st.CLIPrincipal(raw, end.Add(time.Second)); ok {
		t.Error("resolves after ModeratorTTL")
	}

	later := now.Add(80 * 24 * time.Hour)
	fresh, _, err := st.RotateServicePrincipal(OpsAccountID, "mod", later)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.CLIPrincipal(fresh, later.Add(ModeratorTTL)); !ok {
		t.Error("a rotated credential does not live another ModeratorTTL")
	}
	if _, ok := st.CLIPrincipal(fresh, later.Add(ModeratorTTL+time.Second)); ok {
		t.Error("a rotated credential outlives ModeratorTTL")
	}
}

// TestRotateLeavesOtherRolesUnexpiring: only a moderator gets an expiry.
func TestRotateLeavesOtherRolesUnexpiring(t *testing.T) {
	fx := newConsoleFixture(t)
	serviceToken(t, fx.st, OpsAccountID, "ops", "kass", svcrole.Operate)
	raw, _, err := fx.st.RotateServicePrincipal(OpsAccountID, "ops", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fx.st.CLIPrincipal(raw, time.Now().AddDate(10, 0, 0)); !ok {
		t.Error("a rotated operate credential expired")
	}
}

// TestModeratorRowFailsClosed: a row this console would not have written
// does not resolve.
func TestModeratorRowFailsClosed(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	soon := time.Now().Add(time.Hour).Unix()
	role := string(svcrole.Moderator)
	for _, c := range []struct {
		name    string
		account int64
		app     string
		expires int64
		want    bool
	}{
		{"good", OpsAccountID, "", soon, true},
		{"immortal", OpsAccountID, "", 0, false},
		{"other-account", acct.ID, "", soon, false},
		{"app-bound", OpsAccountID, "kass", soon, false},
	} {
		insertTokenRow(t, fx.st, "mod-"+c.name, cliKindService, c.account, c.app, role, c.expires, 0, 0)
		if _, ok := fx.st.CLIPrincipal("mod-"+c.name, time.Now()); ok != c.want {
			t.Errorf("%s resolves = %v, want %v", c.name, ok, c.want)
		}
	}
}

// TestModeratorMintDoors: the services API mints it and names its expiry;
// the browser form neither offers it nor accepts it, before any passkey.
func TestModeratorMintDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-mod-mint")
	mint := fx.ts.URL + "/api/cli/services/" + fx.sqid
	if status, body := postRaw(t, mint, mintBody("mod", "moderator", "kass"), owner); status != http.StatusBadRequest {
		t.Errorf("bound to an app = %d %s, want 400", status, body)
	}
	status, body := postRaw(t, mint, mintBody("mod", "moderator", ""), owner)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %s", status, body)
	}
	at, err := time.Parse(time.RFC3339, jsonField(t, body, "expires"))
	if err != nil || time.Until(at) < ModeratorTTL-time.Hour || time.Until(at) > ModeratorTTL {
		t.Errorf("expires = %v %v, want %v from now", at, err, ModeratorTTL)
	}
	if _, other := postRaw(t, mint, mintBody("shipper", "publish", "kass"), owner); jsonField(t, other, "expires") != "" {
		t.Errorf("a publish credential names an expiry: %s", other)
	}

	acct := planAccount(t, fx, 501)
	acctOwner := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-mod-elsewhere")
	if status, body := postRaw(t, fx.ts.URL+"/api/cli/services/"+acct.Sqid, mintBody("mod", "moderator", ""), acctOwner); status != http.StatusBadRequest {
		t.Errorf("in another account = %d %s, want 400", status, body)
	}

	fx.setUser("paul@keymail.dev")
	b := signInPaul(t, fx)
	p := &page{}
	fx.srv.servicePane(p, &Account{ID: OpsAccountID, Sqid: fx.sqid})
	if slices.Contains(p.ServiceRoles, "moderator") {
		t.Errorf("the browser form offers %v", p.ServiceRoles)
	}
	st, loc, _ := postForm(t, b, fx.u("/services/new"),
		url.Values{"csrf": {sessionToken(t, fx, b)}, "name": {"mod2"}, "role": {"moderator"}})
	if st != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Errorf("a hand-made POST = %d -> %q, want 303 back to the page", st, loc)
	}
	rows, err := fx.st.ServicePrincipals(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Name == "mod2" {
			t.Error("the browser minted a moderator")
		}
	}
}

// TestModeratorSaysItsReachAndEnd: the list, a rotation, the activity entry
// and the settings page all name what a moderator covers and when it stops
// working. A credential that never ends has no end anywhere.
func TestModeratorSaysItsReachAndEnd(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-mod-words")
	serviceToken(t, fx.st, OpsAccountID, "hub", "", svcrole.Publish)
	services := fx.ts.URL + "/api/cli/services/" + fx.sqid
	status, body := postRaw(t, services, mintBody("mod", "moderator", ""), owner)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %s", status, body)
	}
	inTTL := func(what, stamp string) time.Time {
		t.Helper()
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil || time.Until(at) < ModeratorTTL-time.Hour || time.Until(at) > ModeratorTTL {
			t.Errorf("%s expires = %q, want %v from now", what, stamp, ModeratorTTL)
		}
		return at
	}

	minted := inTTL("mint", jsonField(t, body, "expires"))
	_, body = postRaw(t, services+"/mod/rotate", map[string]string{}, owner)
	at := inTTL("rotate", jsonField(t, body, "expires"))
	if _, body := postRaw(t, services+"/hub/rotate", map[string]string{}, owner); jsonField(t, body, "expires") != "" {
		t.Errorf("rotating a publish credential names an end: %s", body)
	}

	_, body = getRaw(t, services, owner)
	var out struct{ Services []serviceView }
	if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Services) != 2 {
		t.Fatalf("list = %v %s", err, body)
	}
	for _, row := range out.Services {
		if row.Name == "mod" {
			inTTL("list", row.Expires)
		} else if row.Expires != "" {
			t.Errorf("list: %s expires %q, want never", row.Name, row.Expires)
		}
	}

	ends := serviceExpires(at)
	events, err := fx.st.Events(OpsAccountID, "mod", 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("activity = %+v %v", events, err)
	}
	for _, e := range events {
		want := ends
		if e.Action == "service-create" {
			want = serviceExpires(minted)
		}
		if !strings.Contains(e.Detail, ", "+want) {
			t.Errorf("activity %s = %q, want its end", e.Action, e.Detail)
		}
		if e.Action == "service-create" && (!strings.Contains(e.Detail, operatorCopy["cred.scope"]) || strings.Contains(e.Detail, "the whole account")) {
			t.Errorf("activity = %q", e.Detail)
		}
	}
	if events, err := fx.st.Events(OpsAccountID, "hub", 10); err != nil || len(events) != 1 || strings.Contains(events[0].Detail, "expires") {
		t.Errorf("a publish credential's activity = %+v %v", events, err)
	}

	_, _, page := get(t, signInPaul(t, fx), fx.u("/settings"))
	cell := func(name, role string) string {
		t.Helper()
		_, rest, ok := strings.Cut(page, "<td>"+name+"</td>\n    <td>"+role+"</td>")
		row, _, end := strings.Cut(rest, "</tr>")
		if !ok || !end {
			t.Fatalf("no row for %s", name)
		}
		return row
	}
	if row := cell("mod", "moderator"); !strings.Contains(row, operatorCopy["cred.scope"]) || !strings.Contains(row, ends) || strings.Contains(row, "account-wide") {
		t.Errorf("moderator row = %s", row)
	}
	word, _, _ := strings.Cut(operatorCopy["cred.expires"], " ")
	if row := cell("hub", "publish"); !strings.Contains(row, "account-wide") || strings.Contains(row, word) {
		t.Errorf("publish row = %s", row)
	}
}

// TestRotateNamesItsEndWithoutTheListing: a rotation answers with the end it
// wrote, and files its activity, even when the account's credentials cannot
// be listed.
func TestRotateNamesItsEndWithoutTheListing(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-mod-unlisted")
	services := fx.ts.URL + "/api/cli/services/" + fx.sqid
	if status, body := postRaw(t, services, mintBody("mod", "moderator", ""), owner); status != http.StatusCreated {
		t.Fatalf("mint = %d %s", status, body)
	}
	serviceToken(t, fx.st, OpsAccountID, "torn", "", svcrole.Publish)
	if _, err := fx.st.db.Exec(`UPDATE cli_tokens SET last_used = 'torn' WHERE name = 'torn'`); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.ServicePrincipals(OpsAccountID); err == nil {
		t.Fatal("the listing still reads")
	}
	status, body := postRaw(t, services+"/mod/rotate", map[string]string{}, owner)
	if status != http.StatusOK || jsonField(t, body, "expires") == "" {
		t.Errorf("rotate = %d %s, want its end", status, body)
	}
}
