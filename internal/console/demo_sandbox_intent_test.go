package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// TestDemoSandboxIntentMigration (gVisor flagship plan, slice 2.3): the
// demo settings row carries the boxes' sandbox intent. A new database and
// one from before the column both read systemd, reopening keeps a set
// value, and nothing but systemd or gvisor can be stored.
func TestDemoSandboxIntentMigration(t *testing.T) {
	ctx := context.Background()
	st, path := demoTestStore(t)
	if got, err := st.DemoSandboxIntent(ctx); err != nil || got != "systemd" {
		t.Fatalf("new database: %q %v; want systemd", got, err)
	}
	if err := st.SetDemoSandboxIntent(ctx, "gvisor", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got, err := again.DemoSandboxIntent(ctx); err != nil || got != "gvisor" {
		t.Fatalf("reopened: %q %v; want gvisor", got, err)
	}
	for _, bad := range []string{"", "auto", "GVISOR", "runsc"} {
		if err := st.SetDemoSandboxIntent(ctx, bad, "owner@example.com", time.Now()); err == nil {
			t.Fatalf("stored %q", bad)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE demo_settings SET sandbox_intent=? WHERE id=1`, bad); err == nil {
			t.Fatalf("the column took %q", bad)
		}
	}

	// A database from before the column: the settings table as it was,
	// with its salt row, then opened by this console.
	old := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE demo_settings (id INTEGER PRIMARY KEY CHECK(id=1), ip_salt BLOB NOT NULL CHECK(length(ip_salt)=32));
INSERT INTO demo_settings(id,ip_salt) VALUES(1,zeroblob(32));`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	migrated, err := Open(old)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if got, err := migrated.DemoSandboxIntent(ctx); err != nil || got != "systemd" {
		t.Fatalf("migrated: %q %v; want systemd", got, err)
	}
}

// TestDemoSandboxIntentDoor: PUT /api/cli/system/demos/sandbox-intent sets
// the intent for an ops account owner whose CLI sign-in is fresh, and
// audits it. A listed system operator, a member, a service or app
// credential gets the operator doors' 404; a stale sign-in gets the
// step-up refusal and changes nothing; a value other than gvisor or
// systemd is refused.
func TestDemoSandboxIntentDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	unsigned := httptest.NewRecorder()
	fx.srv.cliNotSignedIn(unsigned)
	fx.srv.cfg.Demo = demoTestConfig(t)
	fx.srv.cfg.SystemOperators = []string{"operator@example.com"}
	owner := cliToken(t, fx, "owner@example.com", "intent-owner")
	if err := fx.st.AddMember(OpsAccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	listed := cliToken(t, fx, "operator@example.com", "intent-listed")
	member := cliToken(t, fx, "member@example.com", "intent-member")
	if err := fx.st.AddMember(OpsAccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "intent-admin", "shop", svcrole.Admin)
	app, err := fx.st.NewAppToken(OpsAccountID, "shop", "owner@example.com", "intent-app", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/cli/system/demos/sandbox-intent"
	intent := func() string {
		t.Helper()
		got, err := fx.st.DemoSandboxIntent(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	for _, token := range []string{listed, member, svc, app, "forged", ""} {
		st, _, body := rawReq(t, "PUT", fx.ts.URL+path, token, `{"intent":"gvisor"}`)
		wantStatus, want := http.StatusNotFound, "404 page not found\n"
		if token == "" || token == "forged" {
			wantStatus, want = unsigned.Code, unsigned.Body.String()
		}
		if st != wantStatus || body != want {
			t.Fatalf("authority: %d %q want %d %q", st, body, wantStatus, want)
		}
	}
	for _, body := range []string{`{"intent":"auto"}`, `{"intent":""}`, `{}`, `{"intent":"gvisor","extra":1}`} {
		if st, _, out := rawReq(t, "PUT", fx.ts.URL+path, owner, body); st != http.StatusNotFound {
			t.Fatalf("body %s: %d %s", body, st, out)
		}
	}
	if intent() != "systemd" {
		t.Fatal("a refused request changed the intent")
	}

	st, _, out := rawReq(t, "PUT", fx.ts.URL+path, owner, `{"intent":"gvisor"}`)
	var set struct {
		Intent string `json:"intent"`
	}
	if st != http.StatusOK || json.Unmarshal([]byte(out), &set) != nil || set.Intent != "gvisor" || intent() != "gvisor" {
		t.Fatalf("owner, fresh: %d %s; intent %s", st, out, intent())
	}
	events, err := fx.st.Events(OpsAccountID, "platform", 10)
	if err != nil {
		t.Fatal(err)
	}
	audited := false
	for _, e := range events {
		audited = audited || e.Action == "demo-sandbox-intent" && e.Detail == "gvisor" && e.Address == "owner@example.com"
	}
	if !audited {
		t.Fatalf("no audit row for the change: %+v", events)
	}

	// The same owner's sign-in, its gesture no longer fresh: refused after
	// the owner check, with nothing changed.
	fx.srv.opNow = func() time.Time { return time.Now().Add(StepUpWindow + time.Minute) }
	st, _, out = rawReq(t, "PUT", fx.ts.URL+path, owner, `{"intent":"systemd"}`)
	fx.srv.opNow = nil
	if st != http.StatusForbidden || jsonErrorText(t, out) != demoSandboxCopy["stepup"] || intent() != "gvisor" {
		t.Fatalf("owner, stale: %d %s; intent %s", st, out, intent())
	}

	// Off a demo console the door is not there.
	fx.srv.cfg.Demo.Fleet, fx.srv.cfg.Demo.Account, fx.srv.cfg.Demo.Domain = "", "", ""
	if st, _, out := rawReq(t, "PUT", fx.ts.URL+path, owner, `{"intent":"systemd"}`); st != http.StatusNotFound {
		t.Fatalf("no demo fleet: %d %s", st, out)
	}
}

// intentOwnerFixture is a demo console whose ops owner signs in at the
// browser, with the door's PUT and the intent's read.
func intentOwnerFixture(t *testing.T) (fx *consoleFixture, browser *http.Client, put func(token, intent string) (int, string), intent func() string) {
	t.Helper()
	fx = newConsoleFixture(t)
	fx.srv.cfg.Demo = demoTestConfig(t)
	if err := fx.st.AddMember(OpsAccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	browser = newBrowser(t)
	fx.setUser("owner@example.com")
	signUp(t, fx, browser, "intent-gesture")
	put = func(token, intent string) (int, string) {
		t.Helper()
		st, _, out := rawReq(t, "PUT", fx.ts.URL+"/api/cli/system/demos/sandbox-intent", token, `{"intent":"`+intent+`"}`)
		return st, out
	}
	intent = func() string {
		t.Helper()
		got, err := fx.st.DemoSandboxIntent(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	return fx, browser, put, intent
}

// TestDemoSandboxIntentGestureClock (round 1, step-up): the door's
// freshness is the authentication gesture's, carried from the approval
// that verified it into the token collected for it, not the token's
// collection. A gesture almost five minutes old at the approval gives a
// token that works only until five minutes after the gesture, however
// soon after collection it is used; a token collected late is as old as
// its gesture.
func TestDemoSandboxIntentGestureClock(t *testing.T) {
	fx, browser, put, intent := intentOwnerFixture(t)
	session := sessionToken(t, fx, browser)

	// Production wiring: the gesture recorded 4m50s ago, approved at the
	// browser (requireFreshAuth passes), collected by the CLI's poll.
	gesture := time.Now().Add(-(StepUpWindow - 10*time.Second))
	if err := fx.st.RecordStepUp(session, "owner@example.com", gesture, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "test@harness"}, "")
	userCode, deviceCode := str(t, start, "user_code"), str(t, start, "device_code")
	if code, _, body := postForm(t, browser, fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"approve"}, "csrf": {csrfToken(session)}}); code != http.StatusOK {
		t.Fatalf("approve = %d:\n%s", code, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	token := str(t, poll, "token")
	var bound int64
	if err := fx.st.db.QueryRow(`SELECT gesture_at FROM cli_tokens WHERE token_hash=?`, hashToken(token)).Scan(&bound); err != nil || bound != gesture.Unix() {
		t.Errorf("token's gesture %d %v; want the approval's %d", bound, err, gesture.Unix())
	}

	// Fifteen seconds after collection, but 5m05s after the gesture.
	fx.srv.opNow = func() time.Time { return gesture.Add(StepUpWindow + 5*time.Second) }
	if st, out := put(token, "gvisor"); st != http.StatusForbidden || jsonErrorText(t, out) != demoSandboxCopy["stepup"] || intent() != "systemd" {
		t.Errorf("past the gesture's window: %d %s; intent %s", st, out, intent())
	}
	// Inside the gesture's window it works.
	fx.srv.opNow = func() time.Time { return gesture.Add(StepUpWindow - 5*time.Second) }
	if st, out := put(token, "gvisor"); st != http.StatusOK || intent() != "gvisor" {
		t.Errorf("inside the gesture's window: %d %s; intent %s", st, out, intent())
	}

	// Delayed collection: gesture at 0, approval at 4, collection at 9,
	// the call at 13. The token is four minutes old; its gesture thirteen.
	g0 := time.Now().Add(-time.Hour)
	userCode, deviceCode, err := fx.st.NewCLIAuth("late@harness", "", g0)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.ApproveCLIAuthGesture(context.Background(), userCode, "owner@example.com", g0, g0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	status, late, _, err := fx.st.PollCLIAuth(deviceCode, g0.Add(9*time.Minute))
	if err != nil || status != CLIAuthApproved {
		t.Fatalf("collect: %s %v", status, err)
	}
	fx.srv.opNow = func() time.Time { return g0.Add(13 * time.Minute) }
	if st, out := put(late, "systemd"); st != http.StatusForbidden || jsonErrorText(t, out) != demoSandboxCopy["stepup"] || intent() != "gvisor" {
		t.Fatalf("delayed collection: %d %s; intent %s", st, out, intent())
	}
}

// TestDemoSandboxIntentLegacyToken: a person's token with no gesture
// bound to it (one collected before the column, or approved without a
// verified gesture) fails closed, even the moment it is minted.
func TestDemoSandboxIntentLegacyToken(t *testing.T) {
	fx, _, put, intent := intentOwnerFixture(t)
	now := time.Now()
	userCode, deviceCode, err := fx.st.NewCLIAuth("legacy@harness", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.ApproveCLIAuth(userCode, "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	status, legacy, _, err := fx.st.PollCLIAuth(deviceCode, now)
	if err != nil || status != CLIAuthApproved {
		t.Fatalf("collect: %s %v", status, err)
	}
	if st, out := put(legacy, "gvisor"); st != http.StatusForbidden || jsonErrorText(t, out) != demoSandboxCopy["stepup"] || intent() != "systemd" {
		t.Fatalf("legacy token: %d %s; intent %s", st, out, intent())
	}
}

// TestDemoSandboxIntentAuditAtomic (round 1, audit): the intent and its
// audit row are one write. An audit row that cannot be written leaves the
// intent as it was and the caller refused.
func TestDemoSandboxIntentAuditAtomic(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.Demo = demoTestConfig(t)
	if err := fx.st.AddMember(OpsAccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "owner@example.com", "intent-audit")
	if _, err := fx.st.db.Exec(`CREATE TRIGGER audit_refuses BEFORE INSERT ON audit WHEN NEW.action = 'demo-sandbox-intent'
BEGIN SELECT RAISE(ABORT, 'audit refused'); END`); err != nil {
		t.Fatal(err)
	}
	st, _, out := rawReq(t, "PUT", fx.ts.URL+"/api/cli/system/demos/sandbox-intent", owner, `{"intent":"gvisor"}`)
	got, err := fx.st.DemoSandboxIntent(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st != http.StatusServiceUnavailable || got != "systemd" {
		t.Fatalf("audit refused: %d %s; intent %s, want 503 and systemd", st, out, got)
	}
}
