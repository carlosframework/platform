package console

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

var alertT0 = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

func alertTestIncident(rule string, members ...string) alertIncident {
	return alertIncident{
		Scope: "fleet", Rule: rule, Level: "warning",
		OpenedAt: alertT0, NotifyAt: alertT0.Add(5 * time.Minute), LastSeenAt: alertT0,
		Members: members,
	}
}

func alertTestConnector(t *testing.T, s *Store, kind string) int64 {
	t.Helper()
	c := alertConnector{Scope: "fleet", Kind: kind, Name: kind, TargetHint: "…XYZ"}
	var sealed []byte
	plain := ""
	if kind == alertConnectorEmail {
		plain = "ops@example.com"
	} else {
		sealed = []byte("sealed-target")
	}
	id, err := s.AddAlertConnector(c, sealed, plain)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func alertCount(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAlertTablesMigrateTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id := alertTestConnector(t, s, alertConnectorEmail)
	if err := s.migrateAlerts(); err != nil {
		t.Fatalf("second migrate on a live store: %v", err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	cs, err := s.AlertConnectors("fleet")
	if err != nil || len(cs) != 1 || cs[0].ID != id {
		t.Fatalf("connectors after reopen = %+v, %v", cs, err)
	}
	for _, table := range []string{"alert_connectors", "alert_rules", "alert_subscriptions", "alert_incidents",
		"alert_fires", "alert_outbox", "alert_tokens", "alert_snoozes", "alert_meta",
		"alert_copy_listings", "alert_app_rules"} {
		alertCount(t, s, table)
	}
}

// The told column (app alerts R2) is added to a database made before it:
// an open incident it had reads not told, a migrate run again is a no-op,
// and a fire, update or reminder row queued for an incident sets it in the
// commit that queues the row, while a clear or a row for no incident does
// not.
func TestAlertIncidentsToldMigratesAndIsSet(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec(`ALTER TABLE alert_incidents DROP COLUMN told`); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAlertStep([]alertIncident{alertTestIncident("disk", "box-a"), alertTestIncident("mem", "box-a")}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.migrateAlerts(); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	open, _, err := s.AlertStepInputs(alertT0)
	if err != nil || len(open) != 2 || open[0].Told || open[1].Told {
		t.Fatalf("open after migrate = %+v, %v; want two, neither told", open, err)
	}
	conn := alertTestConnector(t, s, alertConnectorSlack)
	rows := []alertOutboxRow{{IncidentID: open[1].ID, ConnectorID: conn, Kind: alertKindClear, NextAt: alertT0},
		{ConnectorID: conn, Kind: alertKindFire, NextAt: alertT0}}
	if err := s.CommitAlertStep(nil, nil, rows); err != nil {
		t.Fatal(err)
	}
	if open, _, _ = s.AlertStepInputs(alertT0); open[0].Told || open[1].Told {
		t.Fatalf("told set by a clear or an unbound row: %+v", open)
	}
	for _, kind := range []string{alertKindFire, alertKindUpdate, alertKindReminder} {
		if _, err := s.db.Exec(`UPDATE alert_incidents SET told = 0`); err != nil {
			t.Fatal(err)
		}
		if err := s.CommitAlertStep(nil, nil, []alertOutboxRow{{IncidentID: open[0].ID, ConnectorID: conn, Kind: kind, NextAt: alertT0}}); err != nil {
			t.Fatal(err)
		}
		got, _, _ := s.AlertStepInputs(alertT0)
		if !got[0].Told || got[1].Told {
			t.Fatalf("after a %s row: %+v, want the first incident told alone", kind, got)
		}
		// A later write of the incident keeps the flag.
		if err := s.CommitAlertStep([]alertIncident{got[0]}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if again, _, _ := s.AlertStepInputs(alertT0); !again[0].Told {
			t.Fatalf("after rewriting the incident with a %s queued, told was lost", kind)
		}
	}
}

// Email's update clock is added to a database made before it: it starts from
// the last update email was sent, and not from a reminder.
func TestAlertEmailClockMigrates(t *testing.T) {
	s := openTestStore(t)
	updated, reminded := alertTestIncident("disk", "box-a"), alertTestIncident("disk_eta", "box-a")
	updated.LastReminderAt, updated.LastUpdateAt = alertT0, alertT0.Add(time.Hour)
	reminded.LastReminderAt, reminded.LastUpdateAt = alertT0, alertT0
	if err := s.CommitAlertStep([]alertIncident{updated, reminded}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE alert_incidents DROP COLUMN last_email_update_at`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.migrateAlerts(); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		open, _, err := s.AlertStepInputs(alertT0)
		if err != nil || len(open) != 2 || !open[0].LastEmailUpdateAt.Equal(alertT0.Add(time.Hour)) || !open[1].LastEmailUpdateAt.IsZero() {
			t.Fatalf("open after migrate = %+v, %v; want the update's time, then none", open, err)
		}
	}
}

// Every write of a step is one transaction: when the outbox insert fails,
// the incident changes and fires written before it in the same call are
// gone too, so a crash or error can never leave a transition without its
// messages (spec §6.1).
func TestCommitAlertStepAtomic(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorSlack)
	if err := s.CommitAlertStep([]alertIncident{alertTestIncident("disk", "box-a")}, nil, nil); err != nil {
		t.Fatal(err)
	}
	open, _, err := s.AlertStepInputs(alertT0)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	before := open[0]

	if _, err := s.db.Exec(`CREATE TRIGGER alert_outbox_fail BEFORE INSERT ON alert_outbox BEGIN SELECT RAISE(ABORT, 'forced'); END`); err != nil {
		t.Fatal(err)
	}
	changed := before
	changed.Notified = true
	changed.Members = []string{"box-a", "box-b"}
	changed.LastSeenAt = alertT0.Add(5 * time.Minute)
	err = s.CommitAlertStep(
		[]alertIncident{changed, alertTestIncident("mem", "box-c")},
		[]alertFire{{Key: alertKey{"fleet", "disk", "box-b"}, At: alertT0.Add(5 * time.Minute)}},
		[]alertOutboxRow{{IncidentID: before.ID, ConnectorID: conn, Kind: "fire", Body: []byte(`{}`)}},
	)
	if err == nil {
		t.Fatal("commit succeeded through a failing outbox insert")
	}
	if _, err := s.db.Exec(`DROP TRIGGER alert_outbox_fail`); err != nil {
		t.Fatal(err)
	}

	open, fires, err := s.AlertStepInputs(alertT0.Add(5 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || !reflect.DeepEqual(open[0], before) {
		t.Fatalf("incidents after failed commit = %+v, want only %+v", open, before)
	}
	if len(fires) != 0 || alertCount(t, s, "alert_outbox") != 0 {
		t.Fatalf("fires %v or outbox rows survived a failed commit", fires)
	}
}

func TestCommitAlertStepSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	conn := alertTestConnector(t, s, alertConnectorWebhook)
	inc := alertTestIncident("disk_eta", "box-a", "box-b")
	inc.Flapping = true
	key := alertKey{"fleet", "disk_eta", "box-a"}
	if err := s.CommitAlertStep([]alertIncident{inc}, []alertFire{{Key: key, At: alertT0}}, nil); err != nil {
		t.Fatal(err)
	}
	open, _, _ := s.AlertStepInputs(alertT0)
	if len(open) != 1 || open[0].ID == 0 {
		t.Fatalf("open = %+v", open)
	}
	inc = open[0]
	inc.Notified = true
	inc.LastUpdateAt = alertT0.Add(5 * time.Minute)
	row := alertOutboxRow{IncidentID: inc.ID, ConnectorID: conn, Kind: "fire", Body: []byte(`{"rule":"disk_eta"}`), NextAt: alertT0.Add(5 * time.Minute)}
	if err := s.CommitAlertStep([]alertIncident{inc}, nil, []alertOutboxRow{row}); err != nil {
		t.Fatal(err)
	}
	inc.Told = true // the fire row's commit sets it
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := alertT0.Add(6 * time.Minute)
	open, fires, err := s.AlertStepInputs(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || !reflect.DeepEqual(open[0], inc) {
		t.Fatalf("after reopen open = %+v, want %+v", open, inc)
	}
	if got := fires[key]; len(got) != 1 || !got[0].Equal(alertT0) {
		t.Fatalf("fires after reopen = %v", fires)
	}
	due, err := s.DueOutbox(now, 50)
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %+v, %v", due, err)
	}
	d := due[0]
	if d.DeliveryID == "" || d.IncidentID != inc.ID || d.ConnectorID != conn || d.Kind != "fire" ||
		string(d.Body) != string(row.Body) || d.Attempts != 0 || !d.NextAt.Equal(row.NextAt) {
		t.Fatalf("due row = %+v", d)
	}

	// Closing it is an update of the same row, and it leaves the open set.
	inc.ClosedAt, inc.CloseReason = now, "cleared"
	if err := s.CommitAlertStep([]alertIncident{inc}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if open, _, _ := s.AlertStepInputs(now); len(open) != 0 {
		t.Fatalf("closed incident still open: %+v", open)
	}
	// An update of an incident that is not there is refused, not dropped.
	ghost := inc
	ghost.ID = inc.ID + 100
	if err := s.CommitAlertStep([]alertIncident{ghost}, nil, nil); err == nil {
		t.Fatal("update of a missing incident succeeded")
	}
}

func TestOutboxDeliveryIDUnique(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorWebhook)
	rows := []alertOutboxRow{
		{ConnectorID: conn, Kind: "clear", Body: []byte(`{}`)},
		{ConnectorID: conn, Kind: "clear", Body: []byte(`{}`)},
		{DeliveryID: "d-1", ConnectorID: conn, Kind: "verify", Body: []byte(`{}`)},
	}
	if err := s.CommitAlertStep(nil, nil, rows); err != nil {
		t.Fatal(err)
	}
	due, _ := s.DueOutbox(alertT0, 50)
	if len(due) != 3 || due[0].DeliveryID == "" || due[0].DeliveryID == due[1].DeliveryID || due[2].DeliveryID != "d-1" {
		t.Fatalf("delivery ids = %+v", due)
	}
	// A repeated delivery id refuses the whole step.
	err := s.CommitAlertStep([]alertIncident{alertTestIncident("disk", "box-a")}, nil,
		[]alertOutboxRow{{DeliveryID: "d-1", ConnectorID: conn, Kind: "fire", Body: []byte(`{}`)}})
	if err == nil {
		t.Fatal("a repeated delivery id was accepted")
	}
	if open, _, _ := s.AlertStepInputs(alertT0); len(open) != 0 {
		t.Fatalf("incident committed beside a refused outbox row: %+v", open)
	}
	if err := s.CommitAlertStep(nil, nil, []alertOutboxRow{{ConnectorID: conn, Kind: "page", Body: []byte(`{}`)}}); err == nil {
		t.Fatal("an unknown outbox kind was accepted")
	}
}

func TestFinishOutboxBackoff(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorSlack)
	if err := s.CommitAlertStep(nil, nil, []alertOutboxRow{{ConnectorID: conn, Kind: "fire", Body: []byte(`{}`), NextAt: alertT0}}); err != nil {
		t.Fatal(err)
	}
	due, _ := s.DueOutbox(alertT0, 10)
	id := due[0].ID
	now := alertT0
	want := []time.Duration{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 720, 720}
	for i, w := range want {
		if err := s.FinishOutbox(id, "timeout", false, now); err != nil {
			t.Fatal(err)
		}
		if due, _ := s.DueOutbox(now.Add(w*time.Minute-time.Second), 10); len(due) != 0 {
			t.Fatalf("failure %d: due before its %v backoff", i+1, w*time.Minute)
		}
		due, _ := s.DueOutbox(now.Add(w*time.Minute), 10)
		if len(due) != 1 || due[0].Attempts != i+1 || !due[0].NextAt.Equal(now.Add(w*time.Minute)) {
			t.Fatalf("failure %d: due = %+v, want next_at +%v", i+1, due, w*time.Minute)
		}
		now = now.Add(w * time.Minute)
	}
	var cat string
	if err := s.db.QueryRow(`SELECT err_category FROM alert_outbox WHERE id = ?`, id).Scan(&cat); err != nil || cat != "timeout" {
		t.Fatalf("err_category = %q, %v", cat, err)
	}
	if err := s.FinishOutbox(id, "", true, now); err != nil {
		t.Fatal(err)
	}
	if due, _ := s.DueOutbox(now.Add(48*time.Hour), 10); len(due) != 0 {
		t.Fatalf("a sent row is still due: %+v", due)
	}
}

func TestMarkConnectorNeedsReentryLeavesEmail(t *testing.T) {
	s := openTestStore(t)
	email := alertTestConnector(t, s, alertConnectorEmail)
	slack := alertTestConnector(t, s, alertConnectorSlack)
	hook := alertTestConnector(t, s, alertConnectorWebhook)
	targets, err := s.SealedAlertTargets()
	if err != nil || len(targets) != 2 || targets[email] != nil || string(targets[slack]) != "sealed-target" {
		t.Fatalf("sealed targets = %v, %v; want Slack's and the webhook's", targets, err)
	}
	for _, id := range []int64{email, slack, hook} {
		marked, err := s.MarkConnectorNeedsReentry(id)
		if err != nil || marked != (id != email) {
			t.Fatalf("mark %d = %v, %v", id, marked, err)
		}
	}
	cs, _ := s.AlertConnectors("fleet")
	got := map[int64]bool{}
	for _, c := range cs {
		got[c.ID] = c.NeedsReentry
	}
	if got[email] || !got[slack] || !got[hook] {
		t.Fatalf("needs re-entry = %v (email %d, slack %d, webhook %d)", got, email, slack, hook)
	}
	if marked, _ := s.MarkConnectorNeedsReentry(slack); marked {
		t.Fatal("a second mark counted again")
	}
	if targets, _ := s.SealedAlertTargets(); len(targets) != 0 {
		t.Fatalf("marked connectors are tried again: %v", targets)
	}
	sealed, plain, err := s.AlertConnectorTarget(email)
	if err != nil || sealed != nil || plain != "ops@example.com" {
		t.Fatalf("email target = %q %q %v", sealed, plain, err)
	}
	sealed, plain, err = s.AlertConnectorTarget(slack)
	if err != nil || string(sealed) != "sealed-target" || plain != "" {
		t.Fatalf("slack target = %q %q %v", sealed, plain, err)
	}

	// Each kind keeps its target in its own column only.
	if _, err := s.AddAlertConnector(alertConnector{Scope: "fleet", Kind: alertConnectorEmail}, []byte("x"), ""); err == nil {
		t.Fatal("email with a sealed target accepted")
	}
	if _, err := s.AddAlertConnector(alertConnector{Scope: "fleet", Kind: alertConnectorSlack}, nil, "https://hooks.slack.com/x"); err == nil {
		t.Fatal("slack with a plain target accepted")
	}
	if _, err := s.AddAlertConnector(alertConnector{Scope: "fleet", Kind: "sms"}, nil, "+447700900000"); err == nil {
		t.Fatal("an unknown kind accepted")
	}
}

func TestAlertConnectorLifecycle(t *testing.T) {
	s := openTestStore(t)
	id, err := s.AddAlertConnector(alertConnector{Scope: "fleet", Kind: alertConnectorEmail, Name: "Paul",
		TargetHint: "paul@…", OwnerAddress: "paul@example.com", Confirmed: true, CreatedBy: "paul@example.com"}, nil, "paul@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// One seeded personal connector per operator and scope.
	if _, err := s.AddAlertConnector(alertConnector{Scope: "fleet", Kind: alertConnectorEmail, OwnerAddress: "paul@example.com"}, nil, "paul@example.com"); err == nil {
		t.Fatal("a second seeded connector for one operator accepted")
	}
	other := alertTestConnector(t, s, alertConnectorSlack)
	cs, _ := s.AlertConnectors("fleet")
	if len(cs) != 2 || !cs[0].Confirmed || cs[0].OwnerAddress != "paul@example.com" || cs[0].TargetHint != "paul@…" || cs[1].Confirmed {
		t.Fatalf("connectors = %+v", cs)
	}
	if err := s.ConfirmAlertConnector(other); err != nil {
		t.Fatal(err)
	}
	if cs, _ := s.AlertConnectors("fleet"); !cs[1].Confirmed {
		t.Fatalf("confirm did not stick: %+v", cs[1])
	}

	// Subscriptions name connectors of the rule's own scope only.
	acct := alertConnector{Scope: "account:abc", Kind: alertConnectorEmail}
	foreign, err := s.AddAlertConnector(acct, nil, "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	th := 20.0
	if err := s.SetAlertRule("fleet", "box_silent", alertRuleSetting{Enabled: true, Threshold: &th, ConnectorIDs: []int64{id, foreign}}); err == nil {
		t.Fatal("a subscription to another scope's connector accepted")
	}
	if err := s.SetAlertRule("fleet", "box_silent", alertRuleSetting{Enabled: true, Threshold: &th, ConnectorIDs: []int64{other, id}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertRule("fleet", "mem", alertRuleSetting{}); err != nil {
		t.Fatal(err)
	}
	rules, err := s.AlertRuleSettings("fleet")
	if err != nil {
		t.Fatal(err)
	}
	bs := rules["box_silent"]
	if !bs.Enabled || bs.Threshold == nil || *bs.Threshold != 20 || !reflect.DeepEqual(bs.ConnectorIDs, []int64{id, other}) {
		t.Fatalf("box_silent = %+v", bs)
	}
	if m := rules["mem"]; m.Enabled || m.Threshold != nil || len(m.ConnectorIDs) != 0 {
		t.Fatalf("mem = %+v", m)
	}

	// Deleting is scoped, and takes the connector's subscriptions, queued
	// rows and tokens with it.
	if _, err := s.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: "fleet", ConnectorID: other}); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAlertStep(nil, nil, []alertOutboxRow{{ConnectorID: other, Kind: "fire", Body: []byte(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAlertConnector("account:abc", other); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete from the wrong scope = %v", err)
	}
	if err := s.DeleteAlertConnector("fleet", other); err != nil {
		t.Fatal(err)
	}
	if rules, _ := s.AlertRuleSettings("fleet"); !reflect.DeepEqual(rules["box_silent"].ConnectorIDs, []int64{id}) {
		t.Fatalf("subscriptions after delete = %+v", rules["box_silent"])
	}
	if n := alertCount(t, s, "alert_outbox") + alertCount(t, s, "alert_tokens"); n != 0 {
		t.Fatalf("%d outbox or token rows outlived their connector", n)
	}
	// Ids are never reused, so an old token or row can't reach a newcomer.
	if next := alertTestConnector(t, s, alertConnectorSlack); next <= foreign {
		t.Fatalf("connector id %d reused (highest was %d)", next, foreign)
	}
}

func TestSetConnectorHealthSuspendsOnce(t *testing.T) {
	s := openTestStore(t)
	id := alertTestConnector(t, s, alertConnectorWebhook)
	get := func() alertConnector {
		cs, _ := s.AlertConnectors("fleet")
		return cs[0]
	}
	if now, err := s.SetConnectorHealth(id, false, alertT0); err != nil || now {
		t.Fatalf("first failure suspended = %v, %v", now, err)
	}
	if c := get(); !c.FailingSince.Equal(alertT0) || c.Suspended {
		t.Fatalf("after first failure %+v", c)
	}
	// A success inside the 24 hours resets the clock.
	s.SetConnectorHealth(id, true, alertT0.Add(time.Hour))
	if c := get(); !c.FailingSince.IsZero() {
		t.Fatalf("success left failing_since %v", c.FailingSince)
	}
	start := alertT0.Add(2 * time.Hour)
	s.SetConnectorHealth(id, false, start)
	if now, _ := s.SetConnectorHealth(id, false, start.Add(24*time.Hour-time.Second)); now {
		t.Fatal("suspended before 24 hours of failing")
	}
	if now, _ := s.SetConnectorHealth(id, false, start.Add(24*time.Hour)); !now {
		t.Fatal("not suspended at 24 hours of failing")
	}
	if c := get(); !c.Suspended || !c.FailingSince.Equal(start) {
		t.Fatalf("after suspension %+v", c)
	}
	if now, _ := s.SetConnectorHealth(id, false, start.Add(30*time.Hour)); now {
		t.Fatal("suspension reported twice")
	}
}

func TestAlertTokenActionBound(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorSlack)
	raw, err := s.NewAlertToken(alertToken{Action: alertTokenConfirm, Scope: "fleet", ConnectorID: conn, ExpiresAt: alertT0.Add(7 * 24 * time.Hour)})
	if err != nil || len(raw) != 43 {
		t.Fatalf("token %q, %v", raw, err)
	}
	var stored int
	s.db.QueryRow(`SELECT COUNT(*) FROM alert_tokens WHERE hash = ?`, raw).Scan(&stored)
	if stored != 0 {
		t.Fatal("the raw token is stored")
	}
	if _, err := s.UseAlertToken(raw, alertTokenUnsubscribe, alertT0); !errors.Is(err, errAlertTokenInvalid) {
		t.Fatalf("confirm token used as unsubscribe = %v", err)
	}
	if _, err := s.UseAlertToken("not-a-token", alertTokenConfirm, alertT0); !errors.Is(err, errAlertTokenInvalid) {
		t.Fatalf("unknown token = %v", err)
	}
	tok, err := s.UseAlertToken(raw, alertTokenConfirm, alertT0)
	if err != nil || tok.Action != alertTokenConfirm || tok.Scope != "fleet" || tok.ConnectorID != conn {
		t.Fatalf("confirm = %+v, %v", tok, err)
	}

	// Each action carries its target.
	for _, bad := range []alertToken{
		{Action: alertTokenConfirm, Scope: "fleet"},
		{Action: alertTokenUnsubscribe, Scope: "fleet"},
		{Action: alertTokenSnooze, Scope: "fleet", Subject: "box-a"},
		{Action: "delete", Scope: "fleet", ConnectorID: conn},
		{Action: alertTokenSnooze, Rule: "disk", Subject: "box-a"},
	} {
		if _, err := s.NewAlertToken(bad); err == nil {
			t.Errorf("token %+v minted", bad)
		}
	}
}

func TestAlertTokenConfirmOneUse(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorEmail)
	raw, _ := s.NewAlertToken(alertToken{Action: alertTokenConfirm, Scope: "fleet", ConnectorID: conn, ExpiresAt: alertT0.Add(time.Hour)})
	if _, err := s.UseAlertToken(raw, alertTokenConfirm, alertT0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UseAlertToken(raw, alertTokenConfirm, alertT0.Add(time.Minute)); !errors.Is(err, errAlertTokenInvalid) {
		t.Fatalf("second confirm = %v", err)
	}

	// Unsubscribe (idempotent) and snooze (reusable) are not one-use.
	unsub, _ := s.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: "fleet", ConnectorID: conn})
	snooze, _ := s.NewAlertToken(alertToken{Action: alertTokenSnooze, Scope: "fleet", Rule: "disk", Subject: "box-a", ExpiresAt: alertT0.Add(30 * 24 * time.Hour)})
	for i := 0; i < 2; i++ {
		if _, err := s.UseAlertToken(unsub, alertTokenUnsubscribe, alertT0); err != nil {
			t.Fatalf("unsubscribe use %d: %v", i+1, err)
		}
		tok, err := s.UseAlertToken(snooze, alertTokenSnooze, alertT0)
		if err != nil || tok.Rule != "disk" || tok.Subject != "box-a" || tok.ConnectorID != 0 {
			t.Fatalf("snooze use %d = %+v, %v", i+1, tok, err)
		}
	}
}

func TestAlertTokenExpired(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorEmail)
	exp := alertT0.Add(7 * 24 * time.Hour)
	raw, _ := s.NewAlertToken(alertToken{Action: alertTokenConfirm, Scope: "fleet", ConnectorID: conn, ExpiresAt: exp})
	if _, err := s.UseAlertToken(raw, alertTokenConfirm, exp); !errors.Is(err, errAlertTokenInvalid) {
		t.Fatalf("token used at its expiry = %v", err)
	}
	if _, err := s.UseAlertToken(raw, alertTokenConfirm, exp.Add(-time.Second)); err != nil {
		t.Fatalf("token refused before its expiry: %v", err)
	}
	// No expiry: the unsubscribe link in an old email still works.
	unsub, _ := s.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: "fleet", ConnectorID: conn})
	if _, err := s.UseAlertToken(unsub, alertTokenUnsubscribe, alertT0.Add(5*365*24*time.Hour)); err != nil {
		t.Fatalf("unexpiring token refused: %v", err)
	}
}

func TestSnoozeExpires(t *testing.T) {
	s := openTestStore(t)
	if err := s.Snooze("fleet", "disk", "box-a", alertT0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check := func(subject string, at time.Time, want bool) {
		t.Helper()
		got, err := s.Snoozed("fleet", "disk", subject, at)
		if err != nil || got != want {
			t.Fatalf("snoozed(%s, %v) = %v, %v; want %v", subject, at, got, err, want)
		}
	}
	check("box-a", alertT0, true)
	check("box-b", alertT0, false)
	check("box-a", alertT0.Add(time.Hour), false)
	// A second snooze replaces the first and never adds to it.
	s.Snooze("fleet", "disk", "box-a", alertT0.Add(10*time.Minute))
	check("box-a", alertT0.Add(30*time.Minute), false)
}

func TestFlapHistoryPrunedAfterHour(t *testing.T) {
	s := openTestStore(t)
	key := alertKey{"fleet", "disk", "box-a"}
	other := alertKey{"fleet", "disk", "box-b"}
	fires := []alertFire{
		{Key: key, At: alertT0},
		{Key: key, At: alertT0.Add(20 * time.Minute)},
		{Key: other, At: alertT0.Add(40 * time.Minute)},
	}
	if err := s.CommitAlertStep(nil, fires, nil); err != nil {
		t.Fatal(err)
	}
	_, recent, err := s.AlertStepInputs(alertT0.Add(40 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(recent[key]) != 2 || !recent[key][0].Equal(alertT0) || len(recent[other]) != 1 {
		t.Fatalf("recent = %v", recent)
	}
	_, recent, _ = s.AlertStepInputs(alertT0.Add(70 * time.Minute))
	if len(recent[key]) != 1 || !recent[key][0].Equal(alertT0.Add(20*time.Minute)) {
		t.Fatalf("recent past the hour = %v", recent)
	}
	if n := alertCount(t, s, "alert_fires"); n != 2 {
		t.Fatalf("%d fire rows kept, want the 2 inside the hour", n)
	}
}

func TestAlertCutoverOnce(t *testing.T) {
	s := openTestStore(t)
	conn := alertTestConnector(t, s, alertConnectorEmail)
	queue := func(tx *sql.Tx) error {
		return insertAlertOutbox(context.Background(), tx, alertOutboxRow{ConnectorID: conn, Kind: "clear", Body: []byte(`{}`)})
	}
	// A failing cutover leaves no marker and no rows.
	if ran, err := s.AlertCutover(func(tx *sql.Tx) error {
		if err := queue(tx); err != nil {
			return err
		}
		return errors.New("boom")
	}); err == nil || ran {
		t.Fatalf("failing cutover = %v, %v", ran, err)
	}
	if n := alertCount(t, s, "alert_outbox"); n != 0 {
		t.Fatalf("%d rows from a failed cutover", n)
	}
	if ran, err := s.AlertCutover(queue); err != nil || !ran {
		t.Fatalf("cutover = %v, %v", ran, err)
	}
	if ran, err := s.AlertCutover(queue); err != nil || ran {
		t.Fatalf("second cutover = %v, %v", ran, err)
	}
	if n := alertCount(t, s, "alert_outbox"); n != 1 {
		t.Fatalf("%d cutover rows, want 1", n)
	}
}

// The alert tables are classified for the claim SQL gate, so an armed
// console opens with them.
func TestClaimSQLTablesClassified(t *testing.T) {
	s := openGatedStore(t)
	present, err := claimSQLCensus(s.bootDB(), claimSQLTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alert_connectors", "alert_rules", "alert_subscriptions", "alert_incidents",
		"alert_fires", "alert_outbox", "alert_tokens", "alert_snoozes", "alert_meta"} {
		if sp, ok := present[name]; !ok || sp.NonApp == "" {
			t.Errorf("%s classified as %+v (present %v), want NonApp", name, sp, ok)
		}
	}
	// The per-app tables name apps by account sqid and are refused there.
	for _, name := range []string{"alert_copy_listings", "alert_app_rules"} {
		if sp, ok := present[name]; !ok || sp.NonApp != "" || sp.Sqid != "account" || sp.App != "app" || sp.Refuse == "" {
			t.Errorf("%s classified as %+v (present %v), want {Sqid: account, App: app, Refuse}", name, sp, ok)
		}
	}
}
