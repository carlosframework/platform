package console

// The CLI's read-only API surface (apicli.go): `carlos apps` and `carlos
// channels` reading through the console instead of the bucket directly. The
// properties that matter, in the order they'd hurt if lost: a token only
// ever sees ITS OWN memberships, account resolution never guesses between
// candidates, an unknown account and one you don't belong to are the
// identical 404, and a channel-ladder read mirrors the CLI's own per-row
// ERROR behaviour rather than failing the whole response.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// getRaw is getJSON's plain-text cousin: some answers here (http.NotFound's
// body) are not JSON, and asserting on them byte-for-byte is the point of
// TestAPIChannelsRefusalMatrix.
func getRaw(t *testing.T, u, bearer string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body := make([]byte, 0, 256)
	buf := make([]byte, 256)
	for {
		n, err := res.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	return res.StatusCode, string(body)
}

// TestAPIAppsListsMemberships: a token only ever learns about the accounts
// IT belongs to, and only that account's apps — a second account's OWN app
// (secretapp, claimed in bac) never leaks into bab's list.
func TestAPIAppsListsMemberships(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	// bac: a second account alice is NOT a member of, with its own app.
	if err := fx.st.CreateAccount(2, "bac", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(2, "secretapp", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-apps-alice")

	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps", token)
	if status != http.StatusOK {
		t.Fatalf("apps = %d %v", status, out)
	}
	accts, _ := out["accounts"].([]any)
	if len(accts) != 1 {
		t.Fatalf("accounts = %v, want exactly bab (bac must not appear)", out["accounts"])
	}
	a, _ := accts[0].(map[string]any)
	if str(t, a, "sqid") != "bab" || str(t, a, "name") != "ops" || str(t, a, "role") != "member" {
		t.Fatalf("account = %v", a)
	}
	apps, _ := a["apps"].([]any)
	found := false
	for _, v := range apps {
		if v == "titogo" {
			found = true
		}
		if v == "secretapp" {
			t.Fatalf("bab's apps leaked bac's app: %v", apps)
		}
	}
	if !found {
		t.Fatalf("apps = %v, want titogo among them", apps)
	}
}

// TestAPIAppsNoToken: the same 401 cliUser always gives.
func TestAPIAppsNoToken(t *testing.T) {
	fx := newConsoleFixture(t)
	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("apps with no token = %d %v, want 401", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "not signed in") {
		t.Fatalf("apps 401 body = %v, want the cliUser sentence", out)
	}
}

// TestAPIChannelsHappy: a promoted channel reads back through the API
// exactly as the CLI's own `carlos channels` reads it — the account segment
// works identically whether given as the sqid or the name, `rung` is always
// present (empty for a channel outside the ladder's vocabulary), and
// `promoted_at` is a real RFC3339 timestamp a typed client can parse.
func TestAPIChannelsHappy(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	seedChannel(t, fx, "titogo", "canary/x", "abc1234")
	// A second, non-rung channel — "adhoc" matches no ladder rung, so `rung`
	// must come back "" rather than being omitted.
	shipVersion(t, fx, "titogo", "def5678")
	seedChannel(t, fx, "titogo", "adhoc", "def5678")
	token := cliToken(t, fx, "paul@keymail.dev", "code-channels-paul")

	for _, seg := range []string{"bab", "ops"} {
		status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/"+seg+"/titogo/channels", token)
		if status != http.StatusOK {
			t.Fatalf("channels (%s) = %d %v", seg, status, out)
		}
		chans, _ := out["channels"].([]any)
		if len(chans) != 2 {
			t.Fatalf("channels (%s) = %v, want exactly two entries", seg, out["channels"])
		}
		byName := map[string]map[string]any{}
		for _, c := range chans {
			m, _ := c.(map[string]any)
			byName[str(t, m, "channel")] = m
		}
		canary, ok := byName["canary/x"]
		if !ok {
			t.Fatalf("channels (%s) missing canary/x: %v", seg, chans)
		}
		if str(t, canary, "version") != "abc1234" || str(t, canary, "rung") != "canary" {
			t.Fatalf("canary/x entry (%s) = %v", seg, canary)
		}
		if _, err := time.Parse(time.RFC3339, str(t, canary, "promoted_at")); err != nil {
			t.Fatalf("canary/x promoted_at (%s) = %q, not RFC3339: %v", seg, str(t, canary, "promoted_at"), err)
		}
		adhoc, ok := byName["adhoc"]
		if !ok {
			t.Fatalf("channels (%s) missing adhoc: %v", seg, chans)
		}
		if str(t, adhoc, "version") != "def5678" {
			t.Fatalf("adhoc entry (%s) = %v", seg, adhoc)
		}
		if v, present := adhoc["rung"]; !present || v != "" {
			t.Fatalf("adhoc rung (%s) = %v (present=%v), want present and empty", seg, v, present)
		}
		if _, err := time.Parse(time.RFC3339, str(t, adhoc, "promoted_at")); err != nil {
			t.Fatalf("adhoc promoted_at (%s) = %q, not RFC3339: %v", seg, str(t, adhoc, "promoted_at"), err)
		}
	}
}

// TestAPIChannelsErrorRow: a channel pointer that fails verification becomes
// one erroring ROW, not a failed response — the good channel alongside it
// must still read back intact.
func TestAPIChannelsErrorRow(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	seedChannel(t, fx, "titogo", "canary/x", "abc1234")
	// A garbage pointer at a second channel key — not signed, not even JSON —
	// planted directly in the bucket the way a corrupted or hand-edited
	// object would arrive.
	garbage := []byte("not a valid signed channel pointer")
	if _, err := fx.rel.Put(context.Background(), release.ChannelKey(release.OpsAccount, "titogo", "broken"), garbage, ""); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-channels-error-row")

	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels", token)
	if status != http.StatusOK {
		t.Fatalf("channels = %d %v, want 200 even with one bad pointer", status, out)
	}
	chans, _ := out["channels"].([]any)
	if len(chans) != 2 {
		t.Fatalf("channels = %v, want exactly two rows (one good, one broken)", out["channels"])
	}
	byName := map[string]map[string]any{}
	for _, c := range chans {
		m, _ := c.(map[string]any)
		byName[str(t, m, "channel")] = m
	}
	broken, ok := byName["broken"]
	if !ok {
		t.Fatalf("channels missing the broken row: %v", chans)
	}
	if str(t, broken, "error") == "" {
		t.Fatalf("broken row = %v, want a non-empty error", broken)
	}
	if _, present := broken["version"]; present {
		t.Fatalf("broken row = %v, want no version alongside the error", broken)
	}
	good, ok := byName["canary/x"]
	if !ok {
		t.Fatalf("channels missing the good row: %v", chans)
	}
	if str(t, good, "version") != "abc1234" || str(t, good, "rung") != "canary" {
		t.Fatalf("good row = %v, want it unaffected by the broken one", good)
	}
}

// TestAPIChannelsRefusalMatrix: an unknown account, and an account you belong
// to but an app it hasn't claimed, are the SAME 404 — byte-identical to
// http.NotFound's own output, so a token holder learns nothing by probing.
func TestAPIChannelsRefusalMatrix(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()

	// (a) member of nothing.
	eve := cliToken(t, fx, "eve@keymail.dev", "code-channels-eve")
	statusA, bodyA := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels", eve)
	if statusA != http.StatusNotFound {
		t.Fatalf("member-of-nothing channels = %d, want 404", statusA)
	}

	// (b) member of bab, but the app is unclaimed there.
	if err := fx.st.AddMember(OpsAccountID, "frank@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	frank := cliToken(t, fx, "frank@keymail.dev", "code-channels-frank")
	statusB, bodyB := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/ghost-app/channels", frank)
	if statusB != http.StatusNotFound {
		t.Fatalf("unclaimed-app channels = %d, want 404", statusB)
	}

	if bodyA != bodyB {
		t.Fatalf("the two refusals are not byte-identical:\n(a) %q\n(b) %q", bodyA, bodyB)
	}
	// http.NotFound's own, well-known output — pinned so a future change to
	// either handler is caught even if it stays self-consistent.
	if bodyA != "404 page not found\n" {
		t.Fatalf("refusal body = %q, want the stdlib http.NotFound output", bodyA)
	}
}

// TestAPIAccountSqidBeatsName: a SQID match wins outright, even when the
// segment given also happens to equal ANOTHER of the caller's accounts'
// NAME. Picking that other account here would list (or later, act on) the
// wrong tenant.
func TestAPIAccountSqidBeatsName(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	// bac's NAME is literally "bab" — the sqid of the ops account. Alice
	// belongs to both.
	if err := fx.st.CreateAccount(2, "bac", "bab", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-sqid-beats-name")

	// "bab" as the account segment must resolve to the SQID match (the ops
	// account, which has titogo) and not the NAME match (bac, which doesn't).
	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels", token)
	if status != http.StatusOK {
		t.Fatalf("channels = %d %v, want 200 (sqid match, not bac's name match)", status, out)
	}
}

// TestAPIAccountAmbiguousNameRefused: two of the caller's own accounts
// sharing a name is refused with 409 and both candidate sqids named, never
// silently resolved to one of them.
func TestAPIAccountAmbiguousNameRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	sqidA, sqidB := domains.Sqid(2), domains.Sqid(3)
	if err := fx.st.CreateAccount(2, sqidA, "widgets", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.CreateAccount(3, sqidB, "widgets", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-ambiguous-name")

	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/widgets/anyapp/channels", token)
	if status != http.StatusConflict {
		t.Fatalf("ambiguous-name channels = %d %v, want 409", status, out)
	}
	msg := str(t, out, "error")
	if !strings.Contains(msg, sqidA) || !strings.Contains(msg, sqidB) {
		t.Fatalf("ambiguous-name error = %q, want both %q and %q named", msg, sqidA, sqidB)
	}
}

// TestAPIAccountNameMatchIsCaseInsensitive: a unique name match applies
// EqualFold, matching resolveAccount's own doctrine (accounts.go).
func TestAPIAccountNameMatchIsCaseInsensitive(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	sqid := domains.Sqid(2)
	if err := fx.st.CreateAccount(2, sqid, "Widgets", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(2, "gizmo", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-case-insensitive-name")

	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/widgets/gizmo/channels", token)
	if status != http.StatusOK {
		t.Fatalf("case-insensitive name match = %d %v, want 200", status, out)
	}
}
