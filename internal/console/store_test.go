package console

import (
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

// testAccountID hands out distinct account ids for fixtures that just need an
// account to exist. Real minting is a bucket operation now
// (domains.MintAccount, which allocates the next free integer with a
// create-only manifest write) and most of these tests have no bucket in play;
// they only care that two fixture accounts differ. Starts well above the
// built-in ops id and any hand-written literal in these tests.
var testIDs atomic.Int64

func testAccountID() int64 { return 1000 + testIDs.Add(1) }

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOwnersRoundTrip(t *testing.T) {
	s := openTestStore(t)
	for _, g := range [][2]string{
		{"paul@keymail.dev", "kass"},
		{"paul@keymail.dev", "kass"}, // idempotent
		{"paul@keymail.dev", "aria"},
		{"bob@keymail.dev", "kass"},
	} {
		if err := s.Grant(g[0], g[1]); err != nil {
			t.Fatal(err)
		}
	}
	apps, err := s.AppsFor("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(apps, []string{"aria", "kass"}) {
		t.Fatalf("AppsFor = %v, want [aria kass]", apps)
	}
	owners, err := s.Owners()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"paul@keymail.dev": {"aria", "kass"},
		"bob@keymail.dev":  {"kass"},
	}
	if !reflect.DeepEqual(owners, want) {
		t.Fatalf("Owners = %v, want %v", owners, want)
	}
	if err := s.Revoke("paul@keymail.dev", "kass"); err != nil {
		t.Fatal(err)
	}
	apps, _ = s.AppsFor("paul@keymail.dev")
	if !reflect.DeepEqual(apps, []string{"aria"}) {
		t.Fatalf("after revoke AppsFor = %v, want [aria]", apps)
	}
	if apps, _ := s.AppsFor("nobody@keymail.dev"); len(apps) != 0 {
		t.Fatalf("AppsFor unknown = %v, want empty", apps)
	}
}

func TestSessions(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	raw, err := s.CreateSession("paul@keymail.dev", "paul.km-token", now)
	if err != nil {
		t.Fatal(err)
	}
	if raw == "" {
		t.Fatal("empty raw session token")
	}
	if addr, ok := s.SessionAddress(raw, now.Add(time.Hour)); !ok || addr != "paul@keymail.dev" {
		t.Fatalf("SessionAddress = %q %v, want paul@keymail.dev true", addr, ok)
	}
	if _, ok := s.SessionAddress("not-a-token", now); ok {
		t.Fatal("bogus token resolved")
	}
	if _, ok := s.SessionAddress(raw, now.Add(SessionTTL+time.Minute)); ok {
		t.Fatal("expired session resolved")
	}
	if err := s.DeleteSession(raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.SessionAddress(raw, now); ok {
		t.Fatal("deleted session resolved")
	}
}

func TestPurgeExpired(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	raw, err := s.CreateSession("paul@keymail.dev", "", now)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := s.CreateConfirmation("paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeExpired(now.Add(SessionTTL + time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.SessionAddress(raw, now); ok {
		t.Fatal("purged session still resolves at an in-window time")
	}
	if _, ok := s.TakeConfirmation(conf, now); ok {
		t.Fatal("purged confirmation still takeable")
	}
}

func TestEnsureUser(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	created, err := s.EnsureUser("paul@keymail.dev", now)
	if err != nil || !created {
		t.Fatalf("first EnsureUser = %v %v, want true nil", created, err)
	}
	created, err = s.EnsureUser("paul@keymail.dev", now.Add(time.Hour))
	if err != nil || created {
		t.Fatalf("second EnsureUser = %v %v, want false nil", created, err)
	}
}

func TestGrantToken(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	if tok, err := s.GrantToken("paul@keymail.dev"); err != nil || tok != "" {
		t.Fatalf("GrantToken unknown = %q %v, want empty nil", tok, err)
	}
	if err := s.SetGrantToken("paul@keymail.dev", "paul.tok1", now); err != nil {
		t.Fatal(err)
	}
	if tok, _ := s.GrantToken("paul@keymail.dev"); tok != "paul.tok1" {
		t.Fatalf("GrantToken = %q, want paul.tok1", tok)
	}
	// Re-authorizing rotates the token.
	if err := s.SetGrantToken("paul@keymail.dev", "paul.tok2", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if tok, _ := s.GrantToken("paul@keymail.dev"); tok != "paul.tok2" {
		t.Fatalf("rotated GrantToken = %q, want paul.tok2", tok)
	}
}

func TestConfirmationSingleUse(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	raw, err := s.CreateConfirmation("paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	addr, ok := s.TakeConfirmation(raw, now.Add(time.Minute))
	if !ok || addr != "paul@keymail.dev" {
		t.Fatalf("TakeConfirmation = %q %v, want paul@keymail.dev true", addr, ok)
	}
	if _, ok := s.TakeConfirmation(raw, now.Add(time.Minute)); ok {
		t.Fatal("confirmation token worked twice")
	}
}

func TestConfirmationExpiresAndBurns(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	raw, err := s.CreateConfirmation("paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.TakeConfirmation(raw, now.Add(ConfirmationTTL+time.Minute)); ok {
		t.Fatal("expired confirmation accepted")
	}
	// Burn-then-check: even at a valid time it is now gone.
	if _, ok := s.TakeConfirmation(raw, now); ok {
		t.Fatal("expired take did not burn the token")
	}
}

func TestSigningKeyStableAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := s.SigningKey()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := s.SigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if !k1.Equal(k2) {
		t.Fatal("two SigningKey calls returned different keys")
	}
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	k3, err := s2.SigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if !k1.Equal(k3) {
		t.Fatal("signing key changed across reopen")
	}
}

func TestReopenMigrationIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Grant("paul@keymail.dev", "kass"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	apps, err := s2.AppsFor("paul@keymail.dev")
	if err != nil || len(apps) != 1 {
		t.Fatalf("after reopen AppsFor = %v %v", apps, err)
	}
}

func TestAuditEvents(t *testing.T) {
	s := openTestStore(t)
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	for i, ev := range []Event{
		{App: "kass", Address: "paul@keymail.dev", Action: "promote", Detail: "promoted v1 to stable"},
		{App: "kass", Address: "paul@keymail.dev", Action: "canary-create", Detail: "created canary rc at v2"},
		{App: "aria", Address: "bob@keymail.dev", Action: "promote", Detail: "promoted z1 to stable"},
	} {
		if err := s.RecordEvent(OpsAccountID, ev.App, ev.Address, ev.Action, ev.Detail, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	events, err := s.Events(OpsAccountID, "kass", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("Events(kass) = %+v, want 2 rows", events)
	}
	// Newest first, and no cross-app leakage.
	if events[0].Action != "canary-create" || events[1].Action != "promote" {
		t.Fatalf("order = %s, %s — want canary-create first", events[0].Action, events[1].Action)
	}
	if events[0].Address != "paul@keymail.dev" || events[0].Detail != "created canary rc at v2" {
		t.Fatalf("event = %+v", events[0])
	}
	if !events[0].CreatedAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("CreatedAt = %v, want %v", events[0].CreatedAt, base.Add(time.Minute))
	}
	// The cap trims oldest-first.
	if events, _ := s.Events(OpsAccountID, "kass", 1); len(events) != 1 || events[0].Action != "canary-create" {
		t.Fatalf("Events(kass, 1) = %+v", events)
	}
	if events, _ := s.Events(OpsAccountID, "ghost", 10); len(events) != 0 {
		t.Fatalf("Events(ghost) = %+v, want empty", events)
	}
}

func TestOperatorRoundTrip(t *testing.T) {
	s := openTestStore(t)
	if op, err := s.IsOperator("paul@keymail.dev"); err != nil || op {
		t.Fatalf("IsOperator before any grant = %v %v, want false nil", op, err)
	}
	// Box-side only: SetOperator works even though this address has never
	// signed in (no users row from EnsureUser), exactly like an app grant.
	if err := s.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if op, err := s.IsOperator("paul@keymail.dev"); err != nil || !op {
		t.Fatalf("IsOperator after grant = %v %v, want true nil", op, err)
	}
	if op, err := s.IsOperator("bob@keymail.dev"); err != nil || op {
		t.Fatalf("IsOperator(bob) = %v %v, want false nil", op, err)
	}
	// A real sign-up (EnsureUser) after the operator bit was set must not
	// clobber it back to 0.
	if _, err := s.EnsureUser("paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if op, err := s.IsOperator("paul@keymail.dev"); err != nil || !op {
		t.Fatalf("IsOperator after EnsureUser = %v %v, want true nil (grant survives sign-up)", op, err)
	}
	if err := s.SetOperator("paul@keymail.dev", false); err != nil {
		t.Fatal(err)
	}
	if op, err := s.IsOperator("paul@keymail.dev"); err != nil || op {
		t.Fatalf("IsOperator after revoke = %v %v, want false nil", op, err)
	}
}

func TestOperatorMigrationIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// Re-running migrate (every Open) must not fail on the operator column
	// already existing, and the bit must survive the reopen.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if op, err := s2.IsOperator("paul@keymail.dev"); err != nil || !op {
		t.Fatalf("IsOperator after reopen = %v %v, want true nil", op, err)
	}
}

// TestOperatorsList: the alert watcher's recipient list is exactly the
// addresses holding the operator bit, sorted, and revoking removes you.
func TestOperatorsList(t *testing.T) {
	s := openTestStore(t)
	if ops, err := s.Operators(); err != nil || len(ops) != 0 {
		t.Fatalf("Operators on an empty store = %v %v, want none", ops, err)
	}
	for _, a := range []string{"zoe@keymail.dev", "amy@keymail.dev"} {
		if err := s.SetOperator(a, true); err != nil {
			t.Fatal(err)
		}
	}
	// A plain user (never an operator) is not on the list.
	if _, err := s.EnsureUser("bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	ops, err := s.Operators()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ops, []string{"amy@keymail.dev", "zoe@keymail.dev"}) {
		t.Fatalf("Operators = %v", ops)
	}
	if err := s.SetOperator("zoe@keymail.dev", false); err != nil {
		t.Fatal(err)
	}
	if ops, _ := s.Operators(); !reflect.DeepEqual(ops, []string{"amy@keymail.dev"}) {
		t.Fatalf("Operators after revoke = %v", ops)
	}
}

// TestAlertSeenRoundTrip: the watcher's memory, one row per recipient.
// "Never told them" and "told them it was quiet" are different answers —
// the first is news on a fire, the second is what makes the second pass
// quiet — and one operator's row must never answer for another's.
func TestAlertSeenRoundTrip(t *testing.T) {
	s := openTestStore(t)
	const amy, zoe = "amy@keymail.dev", "zoe@keymail.dev"
	if firing, known, err := s.AlertSeen("box-a", "disk", amy); err != nil || known || firing {
		t.Fatalf("AlertSeen before anything = %v %v %v, want false false nil", firing, known, err)
	}
	if err := s.SetAlertSeen("box-a", "disk", amy, true); err != nil {
		t.Fatal(err)
	}
	if firing, known, err := s.AlertSeen("box-a", "disk", amy); err != nil || !known || !firing {
		t.Fatalf("AlertSeen after fire = %v %v %v, want true true nil", firing, known, err)
	}
	// Same (box, rule, address) upserts rather than duplicating.
	if err := s.SetAlertSeen("box-a", "disk", amy, false); err != nil {
		t.Fatal(err)
	}
	if firing, known, err := s.AlertSeen("box-a", "disk", amy); err != nil || !known || firing {
		t.Fatalf("AlertSeen after clear = %v %v %v, want false true nil", firing, known, err)
	}
	// Rules, boxes and addresses are all independent parts of the key.
	if _, known, _ := s.AlertSeen("box-a", "mem", amy); known {
		t.Fatal("AlertSeen(box-a, mem) is known — the rule key is not being used")
	}
	if _, known, _ := s.AlertSeen("box-b", "disk", amy); known {
		t.Fatal("AlertSeen(box-b, disk) is known — the box key is not being used")
	}
	if _, known, _ := s.AlertSeen("box-a", "disk", zoe); known {
		t.Fatal("AlertSeen(box-a, disk, zoe) is known — amy's row is answering for zoe")
	}
	// The synthetic "nobody was mailable" recipient is its own row.
	if err := s.SetAlertSeen("box-a", "disk", "", true); err != nil {
		t.Fatal(err)
	}
	if firing, known, err := s.AlertSeen("box-a", "disk", ""); err != nil || !known || !firing {
		t.Fatalf("AlertSeen for the empty address = %v %v %v, want true true nil", firing, known, err)
	}
	if firing, _, _ := s.AlertSeen("box-a", "disk", amy); firing {
		t.Fatal("the synthetic row overwrote amy's")
	}
}

func TestCreateAppClaimOnce(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	created, err := s.CreateApp("zephyr", "paul@keymail.dev", now)
	if err != nil || !created {
		t.Fatalf("first CreateApp = %v %v, want true nil", created, err)
	}
	created, err = s.CreateApp("zephyr", "bob@keymail.dev", now)
	if err != nil || created {
		t.Fatalf("second CreateApp = %v %v, want false nil", created, err)
	}
	if has, _ := s.HasApp("zephyr"); !has {
		t.Fatal("HasApp(zephyr) = false after claim")
	}
	if has, _ := s.HasApp("ghost"); has {
		t.Fatal("HasApp(ghost) = true")
	}
	// HasOwners sees CLI-style grants independently of the apps table.
	if has, _ := s.HasOwners("kass"); has {
		t.Fatal("HasOwners before any grant")
	}
	if err := s.Grant("paul@keymail.dev", "kass"); err != nil {
		t.Fatal(err)
	}
	if has, _ := s.HasOwners("kass"); !has {
		t.Fatal("HasOwners(kass) = false after grant")
	}
}
