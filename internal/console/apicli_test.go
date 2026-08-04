package console

// The CLI's read-only API surface (apicli.go): `carlos apps` and `carlos
// channels` reading through the console instead of the bucket directly. The
// properties that matter, in the order they'd hurt if lost: a token only
// ever sees ITS OWN memberships, account resolution never guesses between
// candidates, an unknown account and one you don't belong to are the
// identical 404, and a channel-ladder read mirrors the CLI's own per-row
// ERROR behaviour rather than failing the whole response.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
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

// postRaw is postJSON's byte-exact cousin: TestAPIPromoteStableRefused needs
// the raw response body, not a decoded map, to assert two responses are
// IDENTICAL rather than merely equal key-by-key.
func postRaw(t *testing.T, u string, body any, bearer string) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(out)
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

	// (c) the same probe carrying ?exact=sqid — the -account-id transport is
	// not a second, chattier door: a non-member meets the identical refusal
	// whether they name the account exactly or loosely.
	statusC, bodyC := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels?exact=sqid", eve)
	if statusC != http.StatusNotFound || bodyC != bodyA {
		t.Fatalf("exact=sqid member-of-nothing = %d %q, want the identical 404 %q", statusC, bodyC, bodyA)
	}
}

// TestAPIAccountSqidNameCollisionRefused: resolution is SYMMETRIC — a
// segment matching one account's SQID and another's NAME is ambiguous, not a
// sqid win. Precedence is how a reference silently changes meaning the day a
// colliding account appears; here the API refuses and names the flag that
// settles it, and -account-id (?exact=sqid) then answers unambiguously.
func TestAPIAccountSqidNameCollisionRefused(t *testing.T) {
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
	token := cliToken(t, fx, "alice@keymail.dev", "code-sqid-name-collision")

	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels", token)
	if status != http.StatusConflict {
		t.Fatalf("collision channels = %d %v, want 409 (bab is both a sqid and a name here)", status, out)
	}
	msg := str(t, out, "error")
	if !strings.Contains(msg, "bab") || !strings.Contains(msg, "bac") || !strings.Contains(msg, "-account-id") {
		t.Fatalf("collision error = %q, want both candidates and -account-id named", msg)
	}

	// -account-id settles it: as a sqid, "bab" is the ops account alone.
	status, out = getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels?exact=sqid", token)
	if status != http.StatusOK {
		t.Fatalf("exact=sqid channels = %d %v, want 200 (the ops account, which holds titogo)", status, out)
	}
}

// TestAPIAccountAmbiguousNameRefused: two of the caller's own accounts
// sharing a name is refused with 409 and both candidates named — never
// silently resolved to one of them — and the refusal names -account-id,
// which is the only thing the caller can do about it.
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
	if !strings.Contains(msg, "-account-id") {
		t.Fatalf("ambiguous-name error = %q, want it to name the -account-id flag", msg)
	}
}

// TestAPIAccountExactSqid: the ?exact=sqid contract the CLI's -account-id
// flag rides on. It matches the segment as a SQID only — a name, however
// unique to this caller, never answers — so the reference a person reaches
// for when the pretty one is ambiguous can never itself become ambiguous.
func TestAPIAccountExactSqid(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	sqidA, sqidB := domains.Sqid(2), domains.Sqid(3)
	// Two of alice's own accounts named "amadan"; only the first holds web.
	if err := fx.st.CreateAccount(2, sqidA, "amadan", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.CreateAccount(3, sqidB, "amadan", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(2, "web", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-exact-sqid")

	// The bare name is ambiguous — and says so, in the words a caller can act on.
	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/amadan/web/channels", token)
	if status != http.StatusConflict {
		t.Fatalf("ambiguous amadan = %d %v, want 409", status, out)
	}
	msg := str(t, out, "error")
	if !strings.Contains(msg, sqidA) || !strings.Contains(msg, sqidB) || !strings.Contains(msg, "-account-id") {
		t.Fatalf("ambiguous error = %q, want both sqids and -account-id named", msg)
	}

	// The sqid, exactly, resolves to the account that holds the app.
	status, out = getJSON(t, fx.ts.URL+"/api/cli/apps/"+sqidA+"/web/channels?exact=sqid", token)
	if status != http.StatusOK {
		t.Fatalf("exact=sqid %s = %d %v, want 200", sqidA, status, out)
	}

	// A NAME under exact=sqid does not match at all — the same 404 an unknown
	// account gets, byte-identical to http.NotFound's own output.
	st, body := getRaw(t, fx.ts.URL+"/api/cli/apps/amadan/web/channels?exact=sqid", token)
	if st != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("exact=sqid with a name = %d %q, want the stdlib 404", st, body)
	}

	// The caller's OTHER account, named exactly, simply hasn't claimed web:
	// the identical 404, so exact mode leaks nothing either.
	st, body2 := getRaw(t, fx.ts.URL+"/api/cli/apps/"+sqidB+"/web/channels?exact=sqid", token)
	if st != http.StatusNotFound || body2 != body {
		t.Fatalf("exact=sqid unclaimed app = %d %q, want the identical 404 %q", st, body2, body)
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

// ---- promote + rollback (apicli.go) -----------------------------------------
//
// The CLI's write doors: `carlos promote` and `carlos rollback` through the
// same browser doors as the console UI (handlePromote/handleRollback,
// server.go), minus CSRF (a JSON bearer request has no session cookie to
// forge) and minus the passkey step-up (there is no browser here to redirect
// into Keymail) — stable is refused outright instead.

// TestAPIPromoteHappy: a shipped version reaches a fresh channel, the pointer
// reads back the new version, and the audit trail names it a CLI action.
func TestAPIPromoteHappy(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-happy")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "canary/x"}, token)
	if status != http.StatusOK {
		t.Fatalf("promote = %d %v", status, out)
	}
	if str(t, out, "result") != "promoted" || str(t, out, "to") != "canary" {
		t.Fatalf("promote body = %v", out)
	}
	if v, present := out["noop"]; !present || v != false {
		t.Fatalf("promote noop = %v (present=%v), want false", v, present)
	}
	cp := fx.channelVersion(t, "titogo", "canary/x")
	if cp.Version != "abc1234" {
		t.Fatalf("channel after promote = %q, want abc1234", cp.Version)
	}
	events, err := fx.st.Events(OpsAccountID, "titogo", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Action == "promote" && strings.Contains(e.Detail, "(cli)") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %v, want a promote row whose detail names the CLI", events)
	}
}

// TestAPIPromoteStableRefused: stable cannot be reached over the API at all —
// there is no passkey to step up to — and the refusal is byte-identical for a
// member token and an owner token, so a token holder learns nothing about
// their own role from this door (spec §3).
func TestAPIPromoteStableRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-stable-owner")
	member := cliToken(t, fx, "alice@keymail.dev", "code-stable-member")

	body := map[string]string{"version": "abc1234", "channel": "stable"}
	statusO, outO := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote", body, owner)
	statusM, outM := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote", body, member)
	if statusO != http.StatusForbidden || statusM != http.StatusForbidden {
		t.Fatalf("stable promote = owner %d, member %d, want both 403", statusO, statusM)
	}
	if outO != outM {
		t.Fatalf("stable refusal not byte-identical:\nowner:  %q\nmember: %q", outO, outM)
	}
	wantURL := fx.ts.URL + "/a/bab/apps/titogo"
	if !strings.Contains(outO, wantURL) {
		t.Fatalf("stable refusal = %q, want console_url %q", outO, wantURL)
	}
	if !strings.Contains(outO, "passkey") {
		t.Fatalf("stable refusal = %q, want it to name the passkey requirement", outO)
	}
	// The refusal must be true, not just spoken: neither call may have moved
	// the rung gate to a spot where PromoteOnLadder ran first and the 403 was
	// merely decorative. If a future edit reordered the gate below
	// PromoteOnLadder, this is what would catch it — the test above would
	// still pass on status and body alone.
	if _, err := release.Channel(context.Background(), fx.rel, fx.pub, release.OpsAccount, "titogo", "stable"); err == nil {
		t.Fatalf("stable channel exists after two refused promotions, want it absent")
	}
}

// TestAPIPromoteNoKey: a read-only deployment (no signing key) refuses every
// promotion with 503, the same as the browser door.
func TestAPIPromoteNoKey(t *testing.T) {
	fx := newConsoleFixtureKeyed(t, false)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-nokey")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "canary/x"}, token)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("promote with no key = %d %v, want 503", status, out)
	}
}

// TestAPIPromoteBadVersion: a version that fails release.ValidVersion is a
// 400 naming the problem, before anything touches the release store.
func TestAPIPromoteBadVersion(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-badversion")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "../etc/passwd", "channel": "canary/x"}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("bad version promote = %d %v, want 400", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "version") {
		t.Fatalf("bad version error = %q, want it to name the version", str(t, out, "error"))
	}
}

// TestAPIPromoteBadChannel: an invalid channel name is a 400 naming the
// problem.
func TestAPIPromoteBadChannel(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-badchannel")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "bad channel"}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("bad channel promote = %d %v, want 400", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "channel") {
		t.Fatalf("bad channel error = %q, want it to name the channel", str(t, out, "error"))
	}
}

// TestAPIPromoteUnshippedVersion: a well-formed version that was never
// shipped is a 404 naming the app, the same sentence the browser door uses.
func TestAPIPromoteUnshippedVersion(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-unshipped")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "ghost999", "channel": "canary/x"}, token)
	if status != http.StatusNotFound {
		t.Fatalf("unshipped version promote = %d %v, want 404", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "not a shipped release") {
		t.Fatalf("unshipped version error = %q, want the browser door's sentence", str(t, out, "error"))
	}
}

// TestAPIPromoteNoHotfix: the request struct has no hotfix field at all —
// encoding/json silently ignores the unknown key, and the ladder gate still
// refuses a skip exactly as it would with no such key present. There is no
// way, from this door, to bypass the ladder.
func TestAPIPromoteNoHotfix(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-nohotfix")

	// abc1234 is on no rung yet (nothing has promoted it there), so promoting
	// straight to "beta" is the ladder-ORDERING refusal (beta is entered from
	// edge only) — not the "not a rung" arm a nested non-canary segment like
	// "beta/x" would hit instead. hotfix:true rides along and must be inert.
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]any{"version": "abc1234", "channel": "beta", "hotfix": true}, token)
	if status != http.StatusConflict {
		t.Fatalf("ladder-skip promote with hotfix:true = %d %v, want 409 (hotfix must be inert)", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "beta is entered from edge only") {
		t.Fatalf("ladder-skip error = %q, want the ladder-ordering refusal text", str(t, out, "error"))
	}
	// And the pointer must not exist — the promotion truly never happened.
	if _, err := release.Channel(context.Background(), fx.rel, fx.pub, release.OpsAccount, "titogo", "beta"); err == nil {
		t.Fatalf("beta channel exists after a refused promotion, want it absent")
	}
}

// TestAPIRollbackHappy: two promotions to the same channel, then a rollback,
// return the pointer to the first version.
func TestAPIRollbackHappy(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	shipVersion(t, fx, "titogo", "def5678")
	token := cliToken(t, fx, "paul@keymail.dev", "code-rollback-happy")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "canary/x"}, token)
	if status != http.StatusOK {
		t.Fatalf("first promote = %d %v", status, out)
	}
	status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "def5678", "channel": "canary/x"}, token)
	if status != http.StatusOK {
		t.Fatalf("second promote = %d %v", status, out)
	}
	if cp := fx.channelVersion(t, "titogo", "canary/x"); cp.Version != "def5678" {
		t.Fatalf("channel before rollback = %q, want def5678", cp.Version)
	}

	status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/rollback",
		map[string]string{"channel": "canary/x"}, token)
	if status != http.StatusOK {
		t.Fatalf("rollback = %d %v", status, out)
	}
	if str(t, out, "result") != "rolled back" {
		t.Fatalf("rollback body = %v", out)
	}
	if cp := fx.channelVersion(t, "titogo", "canary/x"); cp.Version != "abc1234" {
		t.Fatalf("channel after rollback = %q, want abc1234 (back to the first version)", cp.Version)
	}
	events, err := fx.st.Events(OpsAccountID, "titogo", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Action == "rollback" && strings.Contains(e.Detail, "(cli)") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %v, want a rollback row whose detail names the CLI", events)
	}
}

// TestAPIRollbackStableRefused: Paul's ruling (2026-08-03) — a rollback that
// would land on stable is refused with the SAME byte-identical 403 as a
// stable promote, for a member token and an owner token alike, and the
// pointer it would have touched is left exactly as it was.
func TestAPIRollbackStableRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	shipVersion(t, fx, "titogo", "def5678")
	// A stable channel with a real history to roll back to — so a refusal
	// that let the rollback through would be visible in what "stable" points
	// at afterwards, not just in a channel that never existed.
	seedChannel(t, fx, "titogo", "stable", "abc1234")
	seedChannel(t, fx, "titogo", "stable", "def5678")
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-rollback-stable-owner")
	member := cliToken(t, fx, "alice@keymail.dev", "code-rollback-stable-member")

	body := map[string]string{"channel": "stable"}
	statusO, outO := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/rollback", body, owner)
	statusM, outM := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/rollback", body, member)
	if statusO != http.StatusForbidden || statusM != http.StatusForbidden {
		t.Fatalf("stable rollback = owner %d, member %d, want both 403", statusO, statusM)
	}
	if outO != outM {
		t.Fatalf("stable rollback refusal not byte-identical:\nowner:  %q\nmember: %q", outO, outM)
	}
	wantURL := fx.ts.URL + "/a/bab/apps/titogo"
	if !strings.Contains(outO, wantURL) {
		t.Fatalf("stable rollback refusal = %q, want console_url %q", outO, wantURL)
	}
	if !strings.Contains(outO, "passkey") {
		t.Fatalf("stable rollback refusal = %q, want it to name the passkey requirement", outO)
	}
	if cp := fx.channelVersion(t, "titogo", "stable"); cp.Version != "def5678" {
		t.Fatalf("stable channel after two refused rollbacks = %q, want def5678 (unchanged)", cp.Version)
	}
}

// ---- ship (apicli.go) -------------------------------------------------------
//
// `carlos ship`'s door: a multipart upload whose bytes are hashed and sized
// HERE, server-side, from what actually arrived on the wire — never from a
// field a caller could set, because there is no such field on this wire
// shape (the meta part carries only version and kind).

// shipPart is one part of a multipart ship request, in the order it should
// be written — order matters, since the handler insists "meta" come first.
type shipPart struct {
	name string
	body []byte
}

// metaPart builds the JSON "meta" part every ship request starts with.
func metaPart(t *testing.T, version, kind string) shipPart {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"version": version, "kind": kind})
	if err != nil {
		t.Fatal(err)
	}
	return shipPart{name: "meta", body: raw}
}

// randomBytes is a stand-in artifact payload: real bytes, not a fixed
// string, so a hash mismatch would actually be caught rather than a lucky
// coincidence.
func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// postShip POSTs a multipart/form-data ship request built from parts, in
// the order given, and decodes whatever JSON comes back (a refusal that
// never reaches the handler's own JSON responses — e.g. a body cut short by
// MaxBytesReader — decodes to an empty map, which the caller only inspects
// via the status code).
func postShip(t *testing.T, u, bearer string, parts []shipPart) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		fw, err := mw.CreateFormFile(p.name, p.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(p.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, u, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

// TestAPIShipHappy: a fresh binary release ships through the multipart
// door, lands at the exact bucket key the direct-to-bucket path would use,
// and the manifest the server writes carries hashes/sizes it computed
// itself — matching what the artifact bytes actually hash to, and BuiltBy
// naming the console API as the shipper.
func TestAPIShipHappy(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-happy")
	payload := randomBytes(t, 1024)

	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: payload}})
	if status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	if str(t, out, "result") != "shipped" || str(t, out, "version") != "abc1234" {
		t.Fatalf("ship body = %v", out)
	}
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	arts, _ := out["artifacts"].(map[string]any)
	arm64, _ := arts["linux-arm64"].(map[string]any)
	if arm64 == nil {
		t.Fatalf("ship artifacts = %v, want linux-arm64", arts)
	}
	if str(t, arm64, "sha256") != wantSHA {
		t.Fatalf("artifact sha256 = %v, want %s (computed from the bytes sent)", arm64["sha256"], wantSHA)
	}
	if sz, _ := arm64["size"].(float64); int64(sz) != int64(len(payload)) {
		t.Fatalf("artifact size = %v, want %d", arm64["size"], len(payload))
	}

	ctx := context.Background()
	stored, _, err := fx.rel.Get(ctx, release.ArtifactKey(release.OpsAccount, "titogo", "abc1234", "linux-arm64"))
	if err != nil {
		t.Fatalf("stored artifact bytes: %v", err)
	}
	if !bytes.Equal(stored, payload) {
		t.Fatalf("stored artifact bytes differ from what was shipped")
	}
	m, err := release.GetManifest(ctx, fx.rel, release.OpsAccount, "titogo", "abc1234")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	a, ok := m.Artifacts["linux-arm64"]
	if !ok {
		t.Fatalf("manifest artifacts = %v, want linux-arm64", m.Artifacts)
	}
	if a.SHA256 != wantSHA || a.Size != int64(len(payload)) {
		t.Fatalf("manifest artifact = %+v, want sha256=%s size=%d", a, wantSHA, len(payload))
	}
	if !strings.HasPrefix(m.BuiltBy, "console-api ") {
		t.Fatalf("manifest built_by = %q, want prefix %q", m.BuiltBy, "console-api ")
	}

	events, err := fx.st.Events(OpsAccountID, "titogo", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Action == "ship" && strings.Contains(e.Detail, "(cli)") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %v, want a ship row whose detail names the CLI", events)
	}
}

// TestAPIShipStatic: a static site release ships under the single
// "site.tar.gz" artifact name the static kind requires.
func TestAPIShipStatic(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "website", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-static")
	payload := randomBytes(t, 512)

	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/website/releases", token,
		[]shipPart{metaPart(t, "def5678", "static"), {name: "site.tar.gz", body: payload}})
	if status != http.StatusCreated {
		t.Fatalf("ship static = %d %v", status, out)
	}
	arts, _ := out["artifacts"].(map[string]any)
	if _, ok := arts["site.tar.gz"]; !ok {
		t.Fatalf("ship static artifacts = %v, want site.tar.gz", arts)
	}
}

// TestAPIShipRefusals: every malformed shape of a ship request is a 400,
// and none of them reach release.Ship.
func TestAPIShipRefusals(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-refusals")
	payload := randomBytes(t, 128)

	cases := []struct {
		name  string
		parts []shipPart
	}{
		{"bad version chars", []shipPart{
			metaPart(t, "../etc/passwd", "binary"), {name: "linux-arm64", body: payload}}},
		{"bad kind", []shipPart{
			metaPart(t, "abc1234", "weird"), {name: "linux-arm64", body: payload}}},
		{"binary part not a target name", []shipPart{
			metaPart(t, "abc1234", "binary"), {name: "not-a-target", body: payload}}},
		{"static part not site.tar.gz", []shipPart{
			metaPart(t, "abc1234", "static"), {name: "linux-arm64", body: payload}}},
		{"no file parts", []shipPart{
			metaPart(t, "abc1234", "binary")}},
		{"meta not first part", []shipPart{
			{name: "linux-arm64", body: payload}, metaPart(t, "abc1234", "binary")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token, c.parts)
			if status != http.StatusBadRequest {
				t.Fatalf("%s = %d %v, want 400", c.name, status, out)
			}
		})
	}
}

// TestAPIShipTooBig: apiShipMaxBytes bounds the WHOLE request, not any one
// part — lowered here to 4KiB, an 8KiB artifact part is refused with 413
// before it is ever handed to release.Ship.
func TestAPIShipTooBig(t *testing.T) {
	old := apiShipMaxBytes
	apiShipMaxBytes = 4 << 10
	defer func() { apiShipMaxBytes = old }()

	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-toobig")
	payload := randomBytes(t, 8<<10)

	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: payload}})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized ship = %d %v, want 413", status, out)
	}
}

// TestAPIShipMemberGate: a non-member token gets the identical 404 every
// other CLI-API door gives an unknown or someone-else's account — apiAccountApp
// runs before any multipart parsing, so a garbage body never matters here.
func TestAPIShipMemberGate(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "eve@keymail.dev", "code-ship-gate")

	status, body := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", map[string]string{}, token)
	if status != http.StatusNotFound {
		t.Fatalf("ship as non-member = %d, want 404", status)
	}
	if body != "404 page not found\n" {
		t.Fatalf("ship as non-member body = %q, want the stdlib http.NotFound output", body)
	}
}

// TestAPIShipTooManyParts: apiShipMaxBytes bounds bytes, not COUNT — a body
// of nothing but tiny, validly-named parts would otherwise fit millions of
// them in one small request. The ninth binary part (max is
// apiShipMaxPartsBinary=8) is refused before it is ever read, and nothing
// from this request reaches release.Ship: no manifest for this version
// exists afterward.
func TestAPIShipTooManyParts(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-toomanyparts")

	parts := []shipPart{metaPart(t, "abc1234", "binary")}
	for i := 0; i < 9; i++ {
		parts = append(parts, shipPart{name: fmt.Sprintf("part-%d", i), body: []byte("x")})
	}
	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token, parts)
	if status != http.StatusBadRequest {
		t.Fatalf("9-part ship = %d %v, want 400", status, out)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, release.OpsAccount, "titogo", "abc1234"); err == nil {
		t.Fatalf("manifest exists after a refused too-many-parts ship, want none — nothing should reach release.Ship")
	}
}

// TestAPIShipDuplicatePart: two parts claiming the same artifact name are
// refused rather than letting the second silently win — both would
// otherwise be charged against the byte and part-count budgets while only
// the last one's bytes ever reached the manifest.
func TestAPIShipDuplicatePart(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-duplicate")

	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{
			metaPart(t, "abc1234", "binary"),
			{name: "linux-arm64", body: randomBytes(t, 32)},
			{name: "linux-arm64", body: randomBytes(t, 32)},
		})
	if status != http.StatusBadRequest {
		t.Fatalf("duplicate-named ship = %d %v, want 400", status, out)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, release.OpsAccount, "titogo", "abc1234"); err == nil {
		t.Fatalf("manifest exists after a refused duplicate-part ship, want none")
	}
}

// TestAPIShipTraversalRefusals: every part name that reads like an attempt
// to escape the artifact's bucket-key segment is refused with 400, and — the
// point of this test, not just its status code — none of them leave any
// trace in the release store. Part names become bucket key segments via the
// manifest (release.ArtifactKey joins them straight into the object path),
// so this is path-traversal defense, not tidiness.
func TestAPIShipTraversalRefusals(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-traversal")
	payload := randomBytes(t, 64)

	cases := []struct {
		name    string
		version string
		kind    string
		part    string
	}{
		{"dotdot slash etc passwd", "trv00001", "binary", "../../etc/passwd"},
		{"nested traversal under a valid-looking prefix", "trv00002", "binary", "linux-arm64/../../x"},
		{"bare dotdot", "trv00003", "binary", ".."},
		{"empty part name", "trv00004", "binary", ""},
		{"static traversal", "trv00005", "static", "../site.tar.gz"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
				[]shipPart{metaPart(t, c.version, c.kind), {name: c.part, body: payload}})
			if status != http.StatusBadRequest {
				t.Fatalf("%s = %d %v, want 400", c.name, status, out)
			}
			if _, err := release.GetManifest(context.Background(), fx.rel, release.OpsAccount, "titogo", c.version); err == nil {
				t.Fatalf("%s: manifest exists for version %s, want none — release.Ship must never have been reached",
					c.name, c.version)
			}
		})
	}
}

// TestAPIShipImmutableConflict: re-shipping an already-shipped version with
// DIFFERENT bytes is a permanent 409, not the generic 502 every other
// release.Ship failure gets — a caller retrying a 502 would re-upload
// forever and never learn this can't succeed. Re-shipping the exact same
// bytes, by contrast, must stay a success: it is the one case release.Ship
// itself calls idempotent, and a caller retrying a dropped connection needs
// that retry to actually land.
func TestAPIShipImmutableConflict(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-immutable")
	payload := randomBytes(t, 256)

	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: payload}})
	if status != http.StatusCreated {
		t.Fatalf("first ship = %d %v", status, out)
	}

	different := randomBytes(t, 256)
	status, out = postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: different}})
	if status != http.StatusConflict {
		t.Fatalf("re-ship with different bytes = %d %v, want 409", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "immutable") {
		t.Fatalf("conflict error = %q, want it to name immutability", str(t, out, "error"))
	}

	status, out = postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: payload}})
	if status != http.StatusOK {
		t.Fatalf("re-ship with identical bytes = %d %v, want 200 (idempotent, nothing created)", status, out)
	}
	if str(t, out, "result") != "shipped" || str(t, out, "version") != "abc1234" {
		t.Fatalf("idempotent re-ship body = %v", out)
	}
}

// TestAPIShipConcurrencyLimit: the rate limiter bounds requests over TIME,
// but says nothing about how many run AT ONCE. Two ships already in flight
// (each holding the server's ship semaphore while its body trickles in,
// via an io.Pipe under the test's control) leave a third concurrent
// request no room — it must be refused immediately with 429, not queued
// behind either of the first two.
func TestAPIShipConcurrencyLimit(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-concurrency")

	// A hook (same shape as cliNotified): signalled once a request has
	// actually acquired shipSem, so this test waits on a real fact instead
	// of racing the two background goroutines below with a sleep.
	fx.srv.shipStarted = make(chan struct{}, 2)

	var wg sync.WaitGroup
	statuses := make([]int, 2)
	var closers []func() error
	for i := 0; i < 2; i++ {
		pr, pw := io.Pipe()
		closers = append(closers, pw.Close)
		req, err := http.NewRequest(http.MethodPost, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "multipart/form-data; boundary=xshipboundaryx")
		req.Header.Set("Authorization", "Bearer "+token)
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				statuses[idx] = -1
				return
			}
			defer res.Body.Close()
			io.Copy(io.Discard, res.Body)
			statuses[idx] = res.StatusCode
		}()
	}

	for i := 0; i < 2; i++ {
		select {
		case <-fx.srv.shipStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the first two ships to start (acquire shipSem)")
		}
	}

	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: randomBytes(t, 64)}})
	if status != http.StatusTooManyRequests {
		t.Fatalf("third concurrent ship = %d %v, want 429", status, out)
	}
	if !strings.Contains(str(t, out, "error"), "in progress") {
		t.Fatalf("third concurrent ship error = %q, want it to name the concurrency limit", str(t, out, "error"))
	}

	// Unblock the two held-open requests (each now sees an immediately-EOF
	// body and is refused as an empty upload) so the test doesn't leak
	// goroutines, and confirm they actually finish.
	for _, c := range closers {
		c()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the held-open ships to finish after closing their bodies")
	}
	for i, st := range statuses {
		if st != http.StatusBadRequest {
			t.Fatalf("held-open ship %d finished with status %d, want 400 (empty upload, once unblocked)", i, st)
		}
	}
}

// TestAPICreateAppHappy: `carlos apps create` claims a name through the same
// claimApp the browser form uses — the row exists afterwards (so every other
// API route's HasAppIn gate opens), the audit row carries the parent spec's
// "(cli)" suffix, and the name is normalized exactly as the browser door
// normalizes it.
func TestAPICreateAppHappy(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-create-alice")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "  Paul "}, token)
	if status != http.StatusOK {
		t.Fatalf("create = %d %v", status, out)
	}
	if str(t, out, "account") != "bab" || str(t, out, "app") != "paul" {
		t.Fatalf("create body = %v", out)
	}
	if got, want := str(t, out, "url"), fx.ts.URL+"/a/bab/apps/paul"; got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}
	if has, err := fx.st.HasAppIn(OpsAccountID, "paul"); err != nil || !has {
		t.Fatalf("HasAppIn(paul) = %v %v, want true", has, err)
	}
	events, err := fx.st.Events(OpsAccountID, "paul", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %v %v, want exactly one", events, err)
	}
	if e := events[0]; e.Action != "create" || e.Address != "alice@keymail.dev" ||
		e.Detail != "created app paul (cli)" {
		t.Fatalf("audit row = %+v", e)
	}
	// A second claim of the same name is the ordinary duplicate refusal.
	status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "paul"}, token)
	if status != http.StatusConflict {
		t.Fatalf("duplicate create = %d %v, want 409", status, out)
	}
}

// TestAPICreateAppRefusalMatrix: the doors that must NOT open, and the shapes
// of their refusals. The one that matters most is byte-identical 404s — an
// account that doesn't exist and an account the token's holder doesn't belong
// to must be indistinguishable, exactly as they are on every other API route.
func TestAPICreateAppRefusalMatrix(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	// bac: somebody else's account.
	if err := fx.st.CreateAccount(2, "bac", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-create-refusals")

	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "x"}, ""); status != http.StatusUnauthorized {
		t.Fatalf("no token = %d %v, want 401", status, out)
	}
	stTheirs, bodyTheirs := postRaw(t, fx.ts.URL+"/api/cli/apps/bac/new", map[string]string{"name": "fresh"}, token)
	stUnknown, bodyUnknown := postRaw(t, fx.ts.URL+"/api/cli/apps/zzz/new", map[string]string{"name": "fresh"}, token)
	if stTheirs != http.StatusNotFound || stUnknown != http.StatusNotFound {
		t.Fatalf("someone-else's = %d, unknown = %d, want 404 and 404", stTheirs, stUnknown)
	}
	if bodyTheirs != bodyUnknown {
		t.Fatalf("404 bodies differ:\n%q\n%q", bodyTheirs, bodyUnknown)
	}
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "9lives"}, token); status != http.StatusBadRequest {
		t.Fatalf("invalid name = %d %v, want 400", status, out)
	}
	// kass is the fixture's already-claimed app.
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "kass"}, token); status != http.StatusConflict {
		t.Fatalf("claimed name = %d %v, want 409", status, out)
	}
	// A CLI-granted app stays claim-proof in the ops account.
	if err := fx.st.Grant("bob@keymail.dev", "granted"); err != nil {
		t.Fatal(err)
	}
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "granted"}, token); status != http.StatusConflict {
		t.Fatalf("granted name = %d %v, want 409", status, out)
	}
	// So does a name whose objects already sit in the release store.
	if _, err := fx.rel.Put(context.Background(),
		release.AppPrefix("bab", "shipped")+"releases/0.0.1/manifest.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "shipped"}, token); status != http.StatusConflict {
		t.Fatalf("bucket-held name = %d %v, want 409", status, out)
	}
	// An ambiguous account NAME is refused, not guessed at — the same 409
	// every other route gives, via the shared apiAccount.
	if err := fx.st.CreateAccount(3, "bad", "ops", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/ops/new", map[string]string{"name": "fresh"}, token)
	if status != http.StatusConflict || !strings.Contains(str(t, out, "error"), "ambiguous") {
		t.Fatalf("ambiguous account = %d %v, want 409 naming the ambiguity", status, out)
	}
}

// TestAPICreateAppRateLimit: the create budget is its own (not `write`'s),
// keyed by address, and spent per ATTEMPT — refused probes count, or the
// limiter would bound nothing an attacker cares about.
func TestAPICreateAppRateLimit(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-create-limit")

	for i := 0; i < 3; i++ { // refused probes spend budget too
		if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "9bad"}, token); status != http.StatusBadRequest {
			t.Fatalf("probe %d = %d %v, want 400", i, status, out)
		}
	}
	for i := 0; i < cliCreateBurst-3; i++ {
		name := fmt.Sprintf("app-%d", i)
		if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": name}, token); status != http.StatusOK {
			t.Fatalf("create %s = %d %v", name, status, out)
		}
	}
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "one-too-many"}, token)
	if status != http.StatusTooManyRequests {
		t.Fatalf("over budget = %d %v, want 429", status, out)
	}
	if has, err := fx.st.HasAppIn(OpsAccountID, "one-too-many"); err != nil || has {
		t.Fatalf("over-budget name claimed anyway: %v %v", has, err)
	}
	// The budget belongs to the ADDRESS, not the token: a second token for
	// the same address inherits the spent budget — re-minting tokens must
	// not be a reset button.
	token2 := cliToken(t, fx, "alice@keymail.dev", "code-create-limit-2")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "second-token"}, token2); status != http.StatusTooManyRequests {
		t.Fatalf("second token, same address = %d %v, want 429", status, out)
	}
	// ...while a different address's budget is its own.
	if err := fx.st.AddMember(OpsAccountID, "bob@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bobToken := cliToken(t, fx, "bob@keymail.dev", "code-create-limit-bob")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new", map[string]string{"name": "bob-fresh"}, bobToken); status != http.StatusOK {
		t.Fatalf("fresh address = %d %v, want 200", status, out)
	}
	// The browser door is NOT behind this budget: the same address, its
	// budget spent, still claims through the console form.
	browser := newBrowser(t)
	fx.setUser("alice@keymail.dev")
	signUp(t, fx, browser, "code-create-limit-browser")
	postForm(t, browser, fx.u("/apps/new"),
		url.Values{"name": {"via-browser"}, "csrf": {sessionToken(t, fx, browser)}})
	if has, err := fx.st.HasAppIn(OpsAccountID, "via-browser"); err != nil || !has {
		t.Fatalf("browser claim after CLI budget spent = %v %v, want true", has, err)
	}
}
