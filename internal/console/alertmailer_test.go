package console

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// mailerSignal is the pass's mailer_unarmed signal for box, if it added one.
func mailerSignal(sig *alertSignals, box string) (alertSignal, bool) {
	for _, sg := range sig.list {
		if sg.Key == (alertKey{alertScopeFleet, "mailer_unarmed", box}) {
			return sg, true
		}
	}
	return alertSignal{}, false
}

func mailerBox(label string, at time.Time, armed bool, hosts ...string) status.Box {
	m := &status.BoxMetrics{MailerArmed: armed, RouteVersions: map[string]string{}}
	for _, h := range hosts {
		m.RouteVersions[h] = "v1"
	}
	return status.Box{Label: label, GeneratedAt: at, Metrics: m}
}

// TestMailerUnarmedSignal (platform mail submission plan, Task 6, round 1
// P2-5; gap G6 (b)): a fresh box hosting a switched app's route fires while
// its mailer is unarmed and clears once armed; a box hosting only unswitched
// routes is clear; a stale box adds nothing; an unreadable box is unknown,
// not clear.
func TestMailerUnarmedSignal(t *testing.T) {
	now := alertT0
	fresh, stale := now.Add(-time.Minute), now.Add(-2*time.Hour)
	switched := map[string]string{"shop.example.com": "bab"}

	expect := func(t *testing.T, sig *alertSignals, box string, firing bool) {
		t.Helper()
		sg, ok := mailerSignal(sig, box)
		if !ok {
			t.Fatalf("%s: no mailer_unarmed signal", box)
		}
		want := 0.0
		if firing {
			want = 1
		}
		if sg.Firing != firing || sg.Value != want || sg.Gone || sg.Level != alerting.LevelWarning {
			t.Fatalf("%s: signal %+v, want firing %v value %v at warning", box, sg, firing, want)
		}
	}

	t.Run("unarmed box hosting a switched route fires", func(t *testing.T) {
		sig := newAlertSignals()
		mailerUnarmedSignals([]status.Box{mailerBox("box-1", fresh, false, "blog.example.com", "shop.example.com")},
			nil, switched, false, nil, now, sig)
		expect(t, sig, "box-1", true)
	})
	t.Run("the same box armed is clear", func(t *testing.T) {
		sig := newAlertSignals()
		mailerUnarmedSignals([]status.Box{mailerBox("box-1", fresh, true, "blog.example.com", "shop.example.com")},
			nil, switched, false, nil, now, sig)
		expect(t, sig, "box-1", false)
	})
	t.Run("unarmed box hosting only unswitched routes is clear", func(t *testing.T) {
		sig := newAlertSignals()
		mailerUnarmedSignals([]status.Box{mailerBox("box-2", fresh, false, "blog.example.com"),
			{Label: "box-5", GeneratedAt: fresh}}, nil, switched, false, nil, now, sig)
		expect(t, sig, "box-2", false)
		expect(t, sig, "box-5", false) // no metrics at all
	})
	t.Run("a stale box adds nothing", func(t *testing.T) {
		sig := newAlertSignals()
		mailerUnarmedSignals([]status.Box{mailerBox("box-3", stale, false, "shop.example.com")}, nil, switched, false, nil, now, sig)
		if sg, ok := mailerSignal(sig, "box-3"); ok {
			t.Fatalf("stale box-3 added %+v", sg)
		}
	})
	t.Run("an unreadable box is unknown, not clear", func(t *testing.T) {
		sig := newAlertSignals()
		unread := map[string]bool{"box-4": true}
		mailerUnarmedSignals([]status.Box{mailerBox("box-2", fresh, false, "blog.example.com")}, nil, switched, false, unread, now, sig)
		if !sig.covered["mailer_unarmed"]["box-4"] {
			t.Fatalf("covered = %v, want box-4 unknown", sig.covered["mailer_unarmed"])
		}
		open := []alertIncident{{Scope: alertScopeFleet, Rule: "mailer_unarmed", Level: alerting.LevelWarning,
			Members: []string{"box-4"}}}
		for _, sg := range sig.withGone(open, now) {
			if sg.Key.Subject == "box-4" {
				t.Fatalf("unreadable box-4 got %+v; its open incident must keep its state", sg)
			}
		}
		if unread["box-2"] || len(unread) != 1 {
			t.Fatalf("the caller's unread map was changed: %v", unread)
		}
	})
	// Task 6 review P3: the alert reads the boxes the door reads. A route
	// only serving (not installed) counts, and a fleet's box fires only for
	// its own account's apps.
	t.Run("a route only serving counts", func(t *testing.T) {
		sig := newAlertSignals()
		b := mailerBox("box-7", fresh, false)
		b.Metrics.RouteServing = map[string]string{"shop.example.com": "v2"}
		mailerUnarmedSignals([]status.Box{b}, nil, switched, false, nil, now, sig)
		expect(t, sig, "box-7", true)
	})
	t.Run("a fleet box fires for its own account only", func(t *testing.T) {
		sig := newAlertSignals()
		owner := map[string]string{"fleets/f1/box-1": "bab", "fleets/f2/box-1": "zzz"}
		mailerUnarmedSignals([]status.Box{
			mailerBox("fleets/f1/box-1", fresh, false, "shop.example.com"),
			mailerBox("fleets/f2/box-1", fresh, false, "shop.example.com"),
		}, owner, switched, false, nil, now, sig)
		expect(t, sig, "fleets/f1/box-1", true)
		expect(t, sig, "fleets/f2/box-1", false)
	})
	t.Run("a partial switched set clears no unarmed box it cannot fire for", func(t *testing.T) {
		sig := newAlertSignals()
		mailerUnarmedSignals([]status.Box{
			mailerBox("box-1", fresh, false, "shop.example.com"),
			mailerBox("box-2", fresh, false, "blog.example.com"),
			mailerBox("box-6", fresh, true, "blog.example.com"),
		}, nil, switched, true, nil, now, sig)
		expect(t, sig, "box-1", true)
		expect(t, sig, "box-6", false)
		if sg, ok := mailerSignal(sig, "box-2"); ok || !sig.covered["mailer_unarmed"]["box-2"] {
			t.Fatalf("box-2 got %+v (added %v), covered %v; want it unknown", sg, ok, sig.covered["mailer_unarmed"])
		}
	})
}

// The pass builds the switched set from the app senders whose submission
// is on and their instance records, through the engine's cache: an
// unchanged object costs one conditional read a heartbeat pass. It fires
// for the unarmed box hosting the switched app's route, and the incident
// clears once that box is armed.
func TestEnginePassMailerUnarmed(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true) // a warning is not emailed as it happens
	ctx := context.Background()
	for _, app := range []string{"shop", "blog"} {
		if _, err := ef.st.CreateApp(app, "test", alertT0); err != nil {
			t.Fatal(err)
		}
	}
	putSender := func(app string, sub *mailwire.Submission) {
		b, err := json.Marshal(mailwire.SenderView{ID: mailwire.SenderAppID, Submission: sub})
		if err != nil {
			t.Fatal(err)
		}
		putAlertBody(t, ef.rel, mailwire.SenderKey(opsSqid, app, mailwire.SenderAppID), b)
	}
	putSender("shop", &mailwire.Submission{On: true, At: alertT0})
	putSender("blog", nil)
	for _, app := range []string{"shop", "blog"} {
		if err := provision.CreateRecord(ctx, ef.rel, provision.Record{Schema: 1, Host: app + ".example.com", Slug: app,
			App: app, Account: opsSqid, Channel: "stable", CreatedAt: alertT0}); err != nil {
			t.Fatal(err)
		}
	}
	ef.fleetServices(t, map[string]bool{"keymail": true})
	beat := func(at time.Time, armed bool) {
		ef.heartbeat(t, "box-1", at, &status.BoxMetrics{MailerArmed: armed, RouteVersions: map[string]string{"shop.example.com": "v1"}})
		ef.heartbeat(t, "box-2", at, &status.BoxMetrics{RouteVersions: map[string]string{"blog.example.com": "v1"}})
	}
	beat(alertT0, false)

	ef.passAt(t, 0) // warm-up: the first reads, and the first heartbeat pass
	beat(alertT0.Add(4*time.Minute), false)
	// The fixture's own app (kass) has no sender: read once at the warm-up,
	// it is not read again within the hour (engineAbsentRecheck), since a
	// missing object cannot be read conditionally.
	if !ef.srv.alertEngine.reads.senderAbsent[mailwire.SenderKey(opsSqid, "kass", mailwire.SenderAppID)].Equal(alertT0) {
		t.Fatalf("senderAbsent = %v, want kass's sender noted absent at the warm-up", ef.srv.alertEngine.reads.senderAbsent)
	}
	ef.fiveCycleRequests(t, "5 passes, one a heartbeat pass", time.Minute, nil, map[string]int{
		"LIST alerts/boxes/": 5, "LIST status/boxes/": 1, "GET status/fleet.json": 1,
		"GET status/boxes/box-1.json": 1, "GET status/boxes/box-2.json": 1,
		"GET apps/" + opsSqid + "/shop/email/senders/app.json":          1,
		"GET apps/" + opsSqid + "/blog/email/senders/app.json":          1,
		"LIST apps/" + opsSqid + "/shop/instances/":                     1,
		"GET apps/" + opsSqid + "/shop/instances/shop.example.com.json": 1,
	})
	fire := ef.posts()
	if len(fire) != 1 || !strings.Contains(fire[0], "box-1 hosts an app that sends mail through its mailer") {
		t.Fatalf("posted %v, want one mailer_unarmed fire for box-1", fire)
	}
	if strings.Contains(fire[0], "box-2") {
		t.Fatalf("the box hosting only an unswitched route is in the fire: %s", fire[0])
	}

	beat(alertT0.Add(9*time.Minute), true)
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'mailer_unarmed'`); n != 0 {
		t.Fatalf("%d mailer_unarmed incidents open after box-1 was armed, want 0", n)
	}
}

// TestEnginePassMailerUnarmedFleetBox (Task 6 review P3): the pass reads
// the fleet boxes of an account with a switched app, as the switch's door
// does, and fires for the unarmed one hosting the app's route; a fleet of
// an account with no switched app is not read. A registry that cannot be
// listed keeps the open fleet box incident.
func TestEnginePassMailerUnarmedFleetBox(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true) // a warning is not emailed as it happens
	ctx := context.Background()
	if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(mailwire.SenderView{ID: mailwire.SenderAppID, Submission: &mailwire.Submission{On: true, At: alertT0}})
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, ef.rel, mailwire.SenderKey(opsSqid, "shop", mailwire.SenderAppID), b)
	if err := provision.CreateRecord(ctx, ef.rel, provision.Record{Schema: 1, Host: "shop.example.com", Slug: "shop",
		App: "shop", Account: opsSqid, Channel: "stable", CreatedAt: alertT0}); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, ef.consoleFixture)
	for name, acct := range map[string]string{"own": opsSqid, "other": "zzz"} {
		if _, err := reg.CreateFleet(registry.Fleet{Name: name, Account: acct, Bucket: name + "-bucket"}); err != nil {
			t.Fatal(err)
		}
	}
	ef.fleetServices(t, map[string]bool{"keymail": true})
	beat := func(at time.Time) {
		ef.heartbeat(t, "box-1", at, &status.BoxMetrics{MailerArmed: true, RouteVersions: map[string]string{"shop.example.com": "v1"}})
		for _, f := range []string{"own", "other"} {
			body, err := json.Marshal(status.Box{GeneratedAt: at, Label: "fbox", Metrics: &status.BoxMetrics{
				RouteServing: map[string]string{"shop.example.com": "v1"}}})
			if err != nil {
				t.Fatal(err)
			}
			putAlertBody(t, ef.rel, "fleets/"+f+"/status/boxes/fbox.json", body)
		}
	}
	beat(alertT0)
	ef.passAt(t, 0)
	beat(alertT0.Add(4 * time.Minute))
	rec := recordS3(ef.lat, nil)
	ef.passesTo(t, time.Minute, 5*time.Minute)
	read := map[string]bool{}
	for _, q := range rec.all() {
		read[q.Prefix+q.Key] = true
	}
	if !read["fleets/own/status/boxes/"] || !read["fleets/own/status/boxes/fbox.json"] {
		t.Fatalf("the switched account's fleet was not read: %v", read)
	}
	fire := ef.posts()
	if len(fire) != 1 || !strings.Contains(fire[0], "fleets/own/fbox") || strings.Contains(fire[0], "fleets/other/") ||
		strings.Contains(fire[0], "box-1 ") {
		t.Fatalf("posted %v, want one mailer_unarmed fire for fleets/own/fbox only", fire)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'mailer_unarmed'`); n != 1 {
		t.Fatalf("%d mailer_unarmed incidents open, want 1", n)
	}
	for k := range read {
		if strings.HasPrefix(k, "fleets/other/") {
			t.Fatalf("the fleet of an account with no switched app was read: %s", k)
		}
	}

	// The registry gone: the fleets cannot be listed, so the open fleet
	// box incident keeps its state rather than clear.
	if err := os.Rename(ef.regPath, ef.regPath+".gone"); err != nil {
		t.Fatal(err)
	}
	beat(alertT0.Add(9 * time.Minute))
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'mailer_unarmed'`); n != 1 {
		t.Fatalf("%d mailer_unarmed incidents open with the registry unreadable, want 1", n)
	}
}

// TestEnginePassSkipsDetachedFleetBox: a box the registry holds detached
// is no longer the fleet's, so its report raises nothing, even one still
// fresh from a machine that runs on after the detach. Its active neighbour,
// reporting the same unarmed route, still fires; and no fleet box report
// raises box_silent, which judges the platform's own boxes only.
func TestEnginePassSkipsDetachedFleetBox(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.addHook(t, alertConnectorWebhook, "https://alerts.example.com/in", true) // a warning is not emailed as it happens
	ctx := context.Background()
	if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(mailwire.SenderView{ID: mailwire.SenderAppID, Submission: &mailwire.Submission{On: true, At: alertT0}})
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, ef.rel, mailwire.SenderKey(opsSqid, "shop", mailwire.SenderAppID), b)
	if err := provision.CreateRecord(ctx, ef.rel, provision.Record{Schema: 1, Host: "shop.example.com", Slug: "shop",
		App: "shop", Account: opsSqid, Channel: "stable", CreatedAt: alertT0}); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, ef.consoleFixture)
	t.Cleanup(func() { reg.Close() })
	if _, err := reg.CreateFleet(registry.Fleet{Name: "own", Account: opsSqid, Bucket: "own-bucket"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"fbox", "dbox"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "own", Label: label, TokenHash: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetBoxStatus("own", "dbox", "detached"); err != nil {
		t.Fatal(err)
	}
	ef.fleetServices(t, map[string]bool{"keymail": true})
	beat := func(at time.Time) {
		ef.heartbeat(t, "box-1", at, &status.BoxMetrics{MailerArmed: true, RouteVersions: map[string]string{"shop.example.com": "v1"}})
		for _, label := range []string{"fbox", "dbox"} {
			body, err := json.Marshal(status.Box{GeneratedAt: at, Label: label, Metrics: &status.BoxMetrics{
				RouteServing: map[string]string{"shop.example.com": "v1"}}})
			if err != nil {
				t.Fatal(err)
			}
			putAlertBody(t, ef.rel, "fleets/own/status/boxes/"+label+".json", body)
		}
	}
	beat(alertT0)
	ef.passAt(t, 0)
	beat(alertT0.Add(4 * time.Minute))
	ef.passesTo(t, time.Minute, 5*time.Minute)
	fire := ef.posts()
	if len(fire) != 1 || !strings.Contains(fire[0], "fleets/own/fbox") || strings.Contains(fire[0], "dbox") {
		t.Fatalf("posted %v, want one mailer_unarmed fire for fleets/own/fbox, none for the detached dbox", fire)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'mailer_unarmed'`); n != 1 {
		t.Fatalf("%d mailer_unarmed incidents open, want 1 (fbox only)", n)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = 'box_silent'`); n != 0 {
		t.Fatalf("%d box_silent incidents, want 0", n)
	}
}
