package console

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

// alertT0 is 12:00 UTC, so the first digest after it is due at +19h.
const firstDigest = 19 * time.Hour

func firingState(box string, rules ...string) metrics.AlertState {
	st := boxAlert(box, rules[0], metrics.RuleState{Firing: true, Value: 0.97, FiredAt: alertT0})
	for _, r := range rules[1:] {
		st.Rules[r] = metrics.RuleState{Firing: true, Value: 0.97, FiredAt: alertT0}
	}
	return st
}

// A warning is not emailed as it fires or clears; Slack still gets both. An
// incident and the disk forecast are emailed at once, and so are their
// clears.
func TestAlertEmailOnlyTheUrgentAtOnce(t *testing.T) {
	for _, c := range []struct {
		rule  string
		mails int
	}{{"mem", 0}, {"verify_coverage", 0}, {"disk", 1}, {"disk_eta", 1}} {
		t.Run(c.rule, func(t *testing.T) {
			ef := newEngineFixture(t, nil)
			ef.operator(t, opA)
			ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)
			publishAlert(t, ef.rel, firingState("box-1", c.rule))
			ef.passesTo(t, 0, 5*time.Minute)
			if got := ef.mailsTo(opA); len(got) != c.mails {
				t.Fatalf("fire: mails = %v, want %d", got, c.mails)
			}
			if n := len(ef.hook.requests()); n != 1 {
				t.Fatalf("fire: %d Slack posts, want 1", n)
			}
			publishAlert(t, ef.rel, boxAlert("box-1", c.rule, metrics.RuleState{}))
			ef.passAt(t, 6*time.Minute)
			if got := ef.mailsTo(opA); len(got) != 2*c.mails {
				t.Fatalf("clear: mails = %v, want %d", got, 2*c.mails)
			}
			if n := len(ef.hook.requests()); n != 2 {
				t.Fatalf("clear: %d Slack posts, want 2", n)
			}
		})
	}
}

// The copy rule is off until an operator asks for it, so it is emailed at
// once although it is a warning.
func TestAlertEmailNowCopyRule(t *testing.T) {
	in := alertIncident{Rule: copyUnhealthyKind + "@r10r/b1", Level: alertRuleLevel(copyUnhealthyKind)}
	if !alertEmailNow(alertEmit{Incident: in, Kind: alertKindFire}) {
		t.Error("a stopped copy's fire waits for the digest")
	}
	if alertEmailNow(alertEmit{Incident: in, Kind: alertKindReminder}) {
		t.Error("a reminder is emailed")
	}
}

// An incident open for days sends no "Still open" email; a webhook's
// reminder is unchanged.
func TestAlertEmailHasNoReminder(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	publishAlert(t, ef.rel, firingState("box-1", "disk"))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.passAt(t, 24*time.Hour+6*time.Minute)
	for _, subject := range ef.mail.subjectsCopy() {
		if strings.Contains(subject, "Still open") {
			t.Errorf("emailed %q", subject)
		}
	}
	reqs := ef.hook.requests()
	if len(reqs) != 2 || !strings.Contains(string(reqs[1].body), `"kind":"reminder"`) {
		t.Fatalf("%d webhook posts, want the fire and the reminder", len(reqs))
	}
}

// The digest goes once a day at 07:00 UTC, lists every open alert with the
// incidents first, and stops when nothing is open. A console that has never
// sent one waits for the next 07:00.
func TestAlertDigestDaily(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	publishAlert(t, ef.rel, firingState("box-1", "mem"))
	publishAlert(t, ef.rel, firingState("box-2", "mem"))
	ef.passesTo(t, 0, 5*time.Minute)
	publishAlert(t, ef.rel, firingState("box-3", "disk"))
	ef.passesTo(t, 6*time.Minute, 11*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 {
		t.Fatalf("mails = %v, want the disk fire alone", got)
	}
	ef.passAt(t, firstDigest-time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 {
		t.Fatalf("%d mails before 07:00", len(got))
	}
	posts := len(ef.hook.requests())
	ef.passAt(t, firstDigest)
	got, subjects := ef.mailsTo(opA), ef.mail.subjectsCopy()
	if len(got) != 2 {
		t.Fatalf("%d mails at 07:00, want the digest", len(got))
	}
	if want := "[carlos] 2 alerts open on the CARLOS platform"; subjects[1] != want {
		t.Errorf("subject %q, want %q", subjects[1], want)
	}
	body := got[1]
	disk, mem := strings.Index(body, "1. Disk nearly full on box-3"), strings.Index(body, "2. ")
	if disk < 0 || mem < disk || !strings.Contains(body[mem:], "Affected: box-1, box-2\n") {
		t.Errorf("the digest does not list the incident and then the warning with both boxes:\n%s", body)
	}
	for _, want := range []string{"Incident, open for 18 hours\n", "Warning, open for 19 hours\n", "/fleet/alerts/history?incident="} {
		if !strings.Contains(body, want) {
			t.Errorf("the digest lacks %q:\n%s", want, body)
		}
	}
	links := alertLinks(body)
	if len(links["snooze"]) != 2 || len(links["unsubscribe"]) != 1 {
		t.Fatalf("links = %v, want a snooze for each alert and one unsubscribe", links)
	}
	for i, want := range [][2]string{{"disk", "box-3"}, {"mem", "box-1"}} {
		tok, err := ef.st.UseAlertToken(links["snooze"][i], alertTokenSnooze, ef.now)
		if err != nil || tok.Rule != want[0] || tok.Subject != want[1] {
			t.Errorf("snooze %d is %+v (%v), want %v", i+1, tok, err, want)
		}
	}
	if n := len(ef.hook.requests()); n != posts {
		t.Errorf("the webhook was sent a digest")
	}

	ef.restart()
	ef.passAt(t, firstDigest+time.Minute)
	ef.passAt(t, firstDigest+10*time.Hour)
	if n := len(ef.mailsTo(opA)); n != 2 {
		t.Fatalf("%d mails later the same day, want no second digest", n)
	}
	ef.passAt(t, firstDigest+25*time.Hour) // the console was down at 07:00
	if n := len(ef.mailsTo(opA)); n != 3 {
		t.Fatalf("%d mails the next day, want its digest", n)
	}

	for _, b := range []string{"box-1", "box-2"} {
		publishAlert(t, ef.rel, boxAlert(b, "mem", metrics.RuleState{}))
	}
	publishAlert(t, ef.rel, boxAlert("box-3", "disk", metrics.RuleState{}))
	ef.passAt(t, firstDigest+26*time.Hour)
	n := len(ef.mailsTo(opA)) // the disk clear
	ef.passAt(t, firstDigest+48*time.Hour)
	if got := ef.mailsTo(opA); len(got) != n {
		t.Fatalf("a digest with nothing open: %s", got[len(got)-1])
	}
}

// The digest keeps to what each connector would be told: a snoozed member, a
// rule that is off and a rule sent elsewhere are left out, and a connector
// left with nothing, unconfirmed or suspended gets none.
func TestAlertDigestHonoursSettings(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	other := ef.addEmail(t, alertScopeFleet, "other@example.com", "", true)
	unconfirmed := ef.addEmail(t, alertScopeFleet, "new@example.com", "", false)
	suspended := ef.addEmail(t, alertScopeFleet, "suspended@example.com", "", true)
	gone := ef.addEmail(t, alertScopeFleet, "unsubscribed@example.com", "", true)
	ef.addEmail(t, alertScopeFleet, "nothing@example.com", "", true)
	publishAlert(t, ef.rel, firingState("box-1", "mem", "cpu", "lag", "geoip"))
	publishAlert(t, ef.rel, firingState("box-2", "mem"))
	ef.passesTo(t, 0, 5*time.Minute)
	if err := ef.st.Snooze(alertScopeFleet, "mem", "box-1", alertT0.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := ef.st.Snooze(alertScopeFleet, "cpu", "box-1", alertT0.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := ef.st.SetAlertRule(alertScopeFleet, "lag", alertRuleSetting{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := ef.st.SetAlertRule(alertScopeFleet, "geoip", alertRuleSetting{Enabled: true, ConnectorIDs: []int64{other}}); err != nil {
		t.Fatal(err)
	}
	// The other rules leave out nothing@ alone: it can take a digest, and has
	// no alert to put in one. Each of the rest is left out for what it is.
	ops, err := ef.st.AlertConnectors(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	var subscribed []int64
	for _, c := range ops {
		if c.OwnerAddress == opA || c.ID == other || c.ID == unconfirmed || c.ID == suspended || c.ID == gone {
			subscribed = append(subscribed, c.ID)
		}
	}
	for _, rule := range []string{"mem", "cpu"} {
		if err := ef.st.SetAlertRule(alertScopeFleet, rule, alertRuleSetting{Enabled: true, ConnectorIDs: subscribed}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ef.st.db.Exec(`UPDATE alert_connectors SET suspended_at = ? WHERE id = ?`, ef.now.Unix(), suspended); err != nil {
		t.Fatal(err)
	}
	raw, err := ef.st.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: alertScopeFleet, ConnectorID: gone})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ef.st.UnsubscribeAlertConnector(raw, ef.now); err != nil {
		t.Fatal(err)
	}
	ef.passAt(t, firstDigest)
	a, o := ef.mailsTo(opA), ef.mailsTo("other@example.com")
	if len(a) != 1 || len(o) != 1 {
		t.Fatalf("%d and %d digests, want one each", len(a), len(o))
	}
	if !strings.Contains(a[0], "box-2") || strings.Contains(a[0], "box-1") || strings.Contains(a[0], "2. ") {
		t.Errorf("A's digest is not mem on box-2 alone:\n%s", a[0])
	}
	if !strings.Contains(o[0], alertRuleTitle("geoip")+" on box-1\n") || !strings.Contains(o[0], "box-2") || strings.Contains(o[0], "3. ") {
		t.Errorf("the other digest is not geoip on box-1 and mem on box-2:\n%s", o[0])
	}
	for _, addr := range []string{"new@example.com", "suspended@example.com", "unsubscribed@example.com", "nothing@example.com"} {
		if n := len(ef.mailsTo(addr)); n != 0 {
			t.Errorf("%s got %d digests", addr, n)
		}
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'digest'`); n != 2 {
		t.Errorf("%d digest rows, want the two sent", n)
	}
}

// A digest that could not be sent is replaced by the next day's, so an
// address that works again gets one, not a backlog.
func TestAlertDigestReplacesUnsent(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, firingState("box-1", "mem"))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.mail.setErr(errors.New("down"))
	ef.passAt(t, firstDigest)
	ef.mail.setErr(nil)
	ef.passAt(t, firstDigest+24*time.Hour)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'digest'`); n != 1 {
		t.Fatalf("%d digest rows, want the newest alone", n)
	}
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "open for 1 day") {
		t.Fatalf("mails = %v, want one digest, the second day's", got)
	}
}

// The day and its rows are one commit: a step that fails leaves the day
// owed, and yesterday's unsent digest where it was.
func TestAlertDigestDayCommitsWithItsRows(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	yesterday := []alertOutboxRow{{ConnectorID: 1, Kind: alertKindDigest, NextAt: alertT0}}
	if err := st.CommitAlertStepWith(ctx, nil, nil, yesterday, alertStepExtras{}); err != nil {
		t.Fatal(err)
	}
	waiting := func(want int) {
		t.Helper()
		if rows, err := st.DueOutbox(alertT0, 10); err != nil || len(rows) != want {
			t.Fatalf("%d digests waiting (%v), want %d", len(rows), err, want)
		}
	}
	bad := []alertOutboxRow{{ConnectorID: 1, Kind: "no such kind"}}
	if err := st.CommitAlertStepWith(ctx, nil, nil, bad, alertStepExtras{DigestDay: "2026-10-31"}); err == nil {
		t.Fatal("a bad row committed")
	}
	if day, err := st.AlertDigestDay(ctx); err != nil || day != "" {
		t.Fatalf("day = %q, %v after a failed commit, want none", day, err)
	}
	waiting(1)
	if err := st.CommitAlertStepWith(ctx, nil, nil, nil, alertStepExtras{DigestDay: "2026-10-31"}); err != nil {
		t.Fatal(err)
	}
	if day, err := st.AlertDigestDay(ctx); err != nil || day != "2026-10-31" {
		t.Fatalf("day = %q, %v", day, err)
	}
	waiting(0)
}

// The Rules section says what is emailed, and when the digest comes.
func TestAlertsPageSaysWhatIsEmailed(t *testing.T) {
	af := newAlertsPageFixture(t)
	body := html.UnescapeString(af.page(t, "/fleet/alerts"))
	rules := strings.Index(body, alertPageCopy["rules.help"])
	email := strings.Index(body, alertPageCopy["rules.help.email"])
	if rules < 0 || email < rules {
		t.Fatalf("the email policy is not under the rules' help (%d, %d)", rules, email)
	}
	if !strings.Contains(alertPageCopy["rules.help.email"], fmt.Sprintf("%02d:00 UTC", alertDigestHour)) {
		t.Errorf("rules.help.email does not name %02d:00 UTC: %s", alertDigestHour, alertPageCopy["rules.help.email"])
	}
}

// Astra R1 P1-1: a box joining an urgent alert on the pass its reminder is
// due, or just after, is emailed at once. The webhook is sent the reminder
// alone, as before.
func TestAlertEmailJoinAtTheReminder(t *testing.T) {
	const reminder = 24*time.Hour + 5*time.Minute
	for _, joins := range []time.Duration{reminder, reminder + time.Minute} {
		t.Run(joins.String(), func(t *testing.T) {
			ef := newEngineFixture(t, nil)
			ef.operator(t, opA)
			ef.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
			publishAlert(t, ef.rel, firingState("box-1", "disk_eta"))
			ef.passesTo(t, 0, 5*time.Minute)
			if joins > reminder {
				ef.passAt(t, reminder)
			}
			publishAlert(t, ef.rel, firingState("box-2", "disk_eta"))
			ef.passAt(t, joins)
			ef.passAt(t, joins+time.Minute)
			n := 0
			for _, s := range ef.mail.subjectsCopy() {
				if strings.Contains(s, "More affected") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("subjects = %q, want one update", ef.mail.subjectsCopy())
			}
			posts := ef.posts()
			if len(posts) != 2 || !strings.Contains(posts[1], `"kind":"reminder"`) {
				t.Errorf("webhook posts = %v, want the fire and the reminder", posts)
			}
		})
	}
}

// Astra R1 P1-2: a copy incident whose fire had nobody to go to, first told
// by a digest, is owed its clear.
func TestAlertDigestTellsACopyIncident(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	id := ef.addEmail(t, alertScopeFleet, "other@example.com", "", false)
	ef.copyRuleTo(t, id)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passesTo(t, 0, 5*time.Minute)
	if in := ef.wantCopyFiring(t, "shop firing", "shop"); !in.Notified || in.Told {
		t.Fatalf("incident %+v, want notified and told nobody", in)
	}
	if err := ef.st.ConfirmAlertConnector(id); err != nil {
		t.Fatal(err)
	}
	ef.passAt(t, firstDigest)
	got := ef.mailsTo("other@example.com")
	if len(got) != 1 || !strings.Contains(got[0], passLabel("shop")) || strings.Contains(got[0], passMember("shop")) {
		t.Fatalf("mails = %v, want a digest naming the copy by its label", got)
	}
	if in := ef.wantCopyFiring(t, "after the digest", "shop"); !in.Told {
		t.Fatal("the digest did not mark the incident told")
	}
	ef.appRuleSet(t, "shop", false, nil)
	ef.passAt(t, firstDigest+time.Minute)
	if got := ef.mailsTo("other@example.com"); len(got) != 2 || !strings.Contains(ef.mail.subjectsCopy()[1], "Cleared") {
		t.Fatalf("mails = %v, want the clear", got)
	}
}

// Astra R1 P2-1: on a pass that could not read which apps are on, the digest
// leaves the copies out and still sends the rest.
func TestAlertDigestLeavesOutHeldCopies(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.copyRuleSet(t, true, 5)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	publishAlert(t, ef.rel, firingState("box-9", "mem"))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.appRuleSet(t, "shop", false, nil)
	if _, err := ef.st.db.Exec(`ALTER TABLE apps RENAME TO apps_away`); err != nil {
		t.Fatal(err)
	}
	n := len(ef.mailsTo(opA))
	ef.now = alertT0.Add(firstDigest)
	ctx, _ := jobCtx()
	if err := ef.srv.alertEnginePass(ctx); err != nil {
		t.Fatal(err)
	}
	got := ef.mailsTo(opA)
	if len(got) != n+1 || !strings.Contains(got[n], "box-9") || strings.Contains(got[n], passLabel("shop")) {
		t.Fatalf("mails = %v, want a digest of box-9 alone", got[n:])
	}
}

// digestWaiting is a fixture whose first digest, of mem on box-1 and cpu on
// box-2, could not be sent.
func digestWaiting(t *testing.T) *engineFixture {
	t.Helper()
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, firingState("box-1", "mem"))
	publishAlert(t, ef.rel, firingState("box-2", "cpu"))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.mail.setErr(errors.New("down"))
	ef.passAt(t, firstDigest)
	ef.mail.setErr(nil)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'digest' AND sent_at IS NULL`); n != 1 || len(ef.mails()) != 0 {
		t.Fatalf("%d digests waiting and mails %v, want one and none", n, ef.mails())
	}
	return ef
}

// Astra R1 P2-2: a digest waiting on a retry drops what has been switched
// off since, and is not sent with nothing left.
func TestAlertDigestRechecksRules(t *testing.T) {
	ef := digestWaiting(t)
	off := func(rule string) {
		t.Helper()
		if err := ef.st.SetAlertRule(alertScopeFleet, rule, alertRuleSetting{Enabled: false}); err != nil {
			t.Fatal(err)
		}
	}
	off("mem")
	ef.passAt(t, firstDigest+5*time.Minute)
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "box-2") || strings.Contains(got[0], "box-1") ||
		ef.mail.subjectsCopy()[0] != "[carlos] 1 alert open on the CARLOS platform" {
		t.Fatalf("mails = %v (%q), want cpu on box-2 alone", got, ef.mail.subjectsCopy())
	}

	// Off and on again before the retry: what was cancelled stays so.
	ef = digestWaiting(t)
	off("mem")
	if err := ef.st.SetAlertRule(alertScopeFleet, "mem", alertRuleSetting{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	ef.passAt(t, firstDigest+5*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 || strings.Contains(got[0], "box-1") {
		t.Fatalf("mails = %v, want cpu on box-2 alone", got)
	}

	ef = digestWaiting(t)
	off("mem")
	off("cpu")
	ef.passAt(t, firstDigest+5*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'digest'`); n != 0 || len(ef.mails()) != 0 {
		t.Fatalf("%d rows and mails %v, want the empty digest dropped", n, ef.mails())
	}
}

// The drain's own check, for a rule switched off between reading the row and
// sending it.
func TestAlertRowOwedRechecksRules(t *testing.T) {
	nf := newNotifyFixture(t)
	if err := nf.st.SetAlertRule(alertScopeFleet, "mem", alertRuleSetting{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	n := alertNote{At: nf.now, Digest: []alertDigestItem{{Rule: "mem"}, {Rule: "cpu"}}}
	c := alertConnector{Kind: alertConnectorEmail, Scope: alertScopeFleet}
	if owed, err := nf.srv.alertRowOwed(c, alertKindDigest, &n, nf.now); err != nil || !owed || len(n.Digest) != 1 || n.Digest[0].Rule != "cpu" {
		t.Fatalf("owed %v (%v), digest %+v, want cpu alone", owed, err, n.Digest)
	}
}

// A certificate's days left come from a heartbeat pass, and the digest's
// pass is one whatever its place in the cadence.
func TestAlertDigestSaysTheDaysLeft(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.heartbeat(t, "box-1", alertT0, certReadings("shop.example.com"))
	ef.passesTo(t, 0, 5*time.Minute)
	if ef.srv.alertEngine.passes%alertHeartbeatEvery == 0 {
		t.Fatal("the digest's pass would read the heartbeats anyway")
	}
	ef.heartbeat(t, "box-1", alertT0.Add(firstDigest), certReadings("shop.example.com"))
	ef.passAt(t, firstDigest)
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "shop.example.com") || !strings.Contains(got[0], "2 days left") {
		t.Fatalf("mails = %v, want a digest with the days left", got)
	}
}

// Astra R1 P2-3: a clock set days ahead and put right costs at most the
// day it happened, and a small step back over 07:00 sends nothing twice.
func TestAlertDigestClockPutBack(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, firingState("box-1", "mem"))
	ef.passesTo(t, 0, 5*time.Minute)
	day := 24 * time.Hour
	for _, c := range []struct {
		at    time.Duration
		mails int
	}{
		{firstDigest, 1},
		{firstDigest - time.Second, 1}, // a small step back
		{firstDigest + time.Second, 1},
		{firstDigest - 61*time.Minute, 1}, // and one of over an hour
		{firstDigest - time.Minute, 1},
		{firstDigest, 1},
		{firstDigest + 9*day, 2}, // set ahead
		{firstDigest + time.Hour, 2},
		{firstDigest + day - time.Minute, 2},
		{firstDigest + day, 3},
		{firstDigest + day + time.Hour, 3},
		{firstDigest + 2*day, 4},
	} {
		ef.restart()
		ef.passAt(t, c.at)
		if n := len(ef.mailsTo(opA)); n != c.mails {
			t.Fatalf("%d digests after the pass at %v, want %d", n, c.at, c.mails)
		}
	}
}

// Astra R1 P2-4: yesterday's digest is not sent when today's step fails; a
// pass that works sends today's.
func TestAlertDigestOutOfDateNotSent(t *testing.T) {
	ef := digestWaiting(t)
	ef.now = alertT0.Add(firstDigest + 24*time.Hour)
	recordS3(ef.lat, func(q s3Req) bool { return q.Key == "" && q.Prefix == alertPrefix })
	if err := ef.srv.alertEnginePass(context.Background()); err == nil {
		t.Fatal("a pass whose listing failed returned nil")
	}
	if got := ef.mails(); len(got) != 0 {
		t.Fatalf("mails = %v, want none", got)
	}
	recordS3(ef.lat, nil)
	ef.passAt(t, firstDigest+24*time.Hour+time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "open for 1 day") {
		t.Fatalf("mails = %v, want today's digest", got)
	}
}

// Astra R1 P2-5: an email row an earlier console queued, or the cutover, is
// held to the same policy as it is sent. A webhook's is not.
func TestAlertDrainHoldsQueuedEmailToThePolicy(t *testing.T) {
	nf := newNotifyFixture(t)
	email := nf.addEmail(t, alertScopeFleet, "ops@example.com", "", true)
	hook := nf.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true)
	mem := fireNote()
	mem.Rule = "mem"
	disk := fireNote()
	disk.Rule, disk.Level = "disk", "incident"
	for _, id := range []int64{email, hook} {
		nf.queue(t, id, 0, alertKindReminder, disk)
		nf.queue(t, id, 0, alertKindFire, mem)
		nf.queue(t, id, 0, alertKindClear, mem)
		nf.queue(t, id, 0, alertKindFire, disk)
		nf.queue(t, id, 0, alertKindClear, disk)
	}
	nf.drain(t)
	if got := nf.mail.subjectsCopy(); len(got) != 2 {
		t.Errorf("emailed %q, want disk's fire and clear", got)
	}
	if got := nf.outbox(t, email); len(got) != 2 {
		t.Errorf("outbox = %+v, want the rest dropped", got)
	}
	if n := len(nf.hook.requests()); n != 5 {
		t.Errorf("%d webhook posts, want all 5", n)
	}
}

// Left out of a digest, as out of a message: an alert still gathering
// members and a flapping one gone quiet. One opened minutes ago says
// minutes, and every alert says how long there is to act.
func TestAlertDigestItems(t *testing.T) {
	ef := newEngineFixture(t, nil)
	now := alertT0.Add(firstDigest)
	in := func(id int64, rule string, age time.Duration) alertIncident {
		return alertIncident{ID: id, Scope: alertScopeFleet, Rule: rule, Level: alertRuleLevel(rule), OpenedAt: now.Add(-age),
			NotifyAt: now.Add(-age + alertNotifyDelay), Members: []string{"box-1"}, Notified: true}
	}
	gathering, held, waking := in(1, "mem", 4*time.Minute), in(2, "cpu", 5*time.Hour), in(3, "lag", 5*time.Hour)
	held.Flapping, held.LastSeenAt, waking.Flapping = true, now.Add(-time.Minute), true
	fresh := in(4, "disk_eta", 5*time.Minute)
	items := ef.srv.alertDigestItems(context.Background(), []alertIncident{gathering, held, fresh, waking}, nil, newAlertSignals(), now)
	if len(items) != 2 || items[0].IncidentID != 3 || items[1].IncidentID != 4 {
		t.Fatalf("items = %+v, want incidents 3 and 4", items)
	}
	if items[1].State != "Warning, open for 5 minutes" {
		t.Errorf("state = %q", items[1].State)
	}
	for _, it := range items {
		want := alertRuleCopy(it.Rule, "how_long")
		_, body := renderEmail(alertNote{Kind: alertKindDigest, Digest: []alertDigestItem{it}})
		if want == "" || !strings.Contains(body, alertCopy["label.how_long"]+": "+want+"\n") {
			t.Errorf("%s does not say how long there is:\n%s", it.Rule, body)
		}
	}
}
