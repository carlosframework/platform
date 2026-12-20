package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The copy unhealthy rule in the engine pass (app alerts addendum §3, §5.1),
// on the fake store and clock of alertengine_pass_test.go: the copies run on
// box b1 of fleet r10r, the apps shop and blog are the ops account's, and
// hub-a is the root hub that reports them. A pass runs every minute; every
// fifth, from +0, reads the heartbeats.

const passCopyRule = copyUnhealthyKind + "@r10r/b1"

// passCopy is app's copy on r10r/b1 in state, not running for nrf.
func passCopy(app, state string, nrf time.Duration) replicas.Copy {
	return replicas.Copy{Host: app + ".example.com", Account: opsSqid, App: app, Fleet: "r10r", Box: "b1",
		Incarnation: "inc-1", State: state, Healthy: state == "running", NotRunningFor: int64(nrf / time.Second)}
}

func passMember(app string) string { return opsSqid + "/" + app + "/" + app + ".example.com" }
func passLabel(app string) string  { return opsSqid + "/" + app + " (" + app + ".example.com)" }

// newCopyFixture is an engine fixture with operator A and the apps made.
func newCopyFixture(t *testing.T, apps ...string) *engineFixture {
	t.Helper()
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	for _, app := range apps {
		if _, err := ef.st.CreateApp(app, "test", alertT0); err != nil {
			t.Fatal(err)
		}
	}
	return ef
}

// hub writes label's heartbeat at at, with a complete copy sample taken
// then listing copies.
func (ef *engineFixture) hub(t *testing.T, label string, at time.Time, copies ...replicas.Copy) {
	t.Helper()
	ef.hubSample(t, label, at, &at, true, copies...)
}

// hubSample writes label's heartbeat at at, its copy sample taken at
// sampled (nil: none) and complete or not.
func (ef *engineFixture) hubSample(t *testing.T, label string, at time.Time, sampled *time.Time, complete bool, copies ...replicas.Copy) {
	t.Helper()
	ef.heartbeat(t, label, at, heartbeat(label, at, sampled, complete, copies...).Metrics)
}

// copyRuleSet saves the fleet's copy rule row.
func (ef *engineFixture) copyRuleSet(t *testing.T, enabled bool, n float64) {
	t.Helper()
	if err := ef.st.SetAlertRule(alertScopeFleet, copyUnhealthyKind, alertRuleSetting{Enabled: enabled, Threshold: &n}); err != nil {
		t.Fatal(err)
	}
}

// appRuleSet saves app's own copy rule row; a nil n keeps the fleet's.
func (ef *engineFixture) appRuleSet(t *testing.T, app string, enabled bool, n *float64) {
	t.Helper()
	if err := ef.st.SetAppRuleForLiveApp(context.Background(), alertScopeFleet, opsSqid, app, copyUnhealthyKind,
		appRuleSetting{Enabled: enabled, Threshold: n}); err != nil {
		t.Fatal(err)
	}
}

// copyIncident is the open copy incident for r10r/b1, if any.
func (ef *engineFixture) copyIncident(t *testing.T) (alertIncident, bool) {
	t.Helper()
	open, _, err := ef.st.AlertStepInputs(ef.now)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range open {
		if in.Rule == passCopyRule {
			return in, true
		}
	}
	return alertIncident{}, false
}

// wantFiring fails unless the open copy incident's firing members are
// exactly apps' copies.
func (ef *engineFixture) wantCopyFiring(t *testing.T, what string, apps ...string) alertIncident {
	t.Helper()
	in, ok := ef.copyIncident(t)
	var want []string
	for _, a := range apps {
		want = append(want, passMember(a))
	}
	got := slices.Sorted(slices.Values(in.firingMembers()))
	slices.Sort(want)
	if !ok && len(want) > 0 || !slices.Equal(got, want) {
		t.Fatalf("%s: firing members %v (open %v), want %v", what, got, ok, want)
	}
	return in
}

func (ef *engineFixture) copyListingRows(t *testing.T) map[copyID]copyListing {
	t.Helper()
	ls, err := ef.st.CopyListings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

func copyIncidentCount(t *testing.T, ef *engineFixture) int {
	t.Helper()
	return ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule LIKE 'copy_unhealthy%'`)
}

// firingShop opens shop's incident at +0 and has its fire sent at +5.
func firingShop(t *testing.T, ef *engineFixture) {
	t.Helper()
	ef.copyRuleSet(t, true, 5)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.wantCopyFiring(t, "shop firing", "shop")
	if n := len(ef.mailsTo(opA)); n != 1 {
		t.Fatalf("%d mails by +5, want the fire", n)
	}
}

func TestCopyUnhealthyOffByDefault(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passesTo(t, 0, 10*time.Minute)
	if n := copyIncidentCount(t, ef); n != 0 {
		t.Fatalf("%d copy incidents with no rule row, want none", n)
	}
	// The listing is kept whatever the app's setting.
	if ls := ef.copyListingRows(t); len(ls) != 1 {
		t.Fatalf("listings = %v, want shop's", ls)
	}
}

func TestCopyUnhealthyOneIncidentPerBox(t *testing.T) {
	ef := newCopyFixture(t, "shop", "blog")
	ef.copyRuleSet(t, true, 5)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute), passCopy("blog", "failed", 20*time.Minute))
	ef.passesTo(t, 0, 4*time.Minute)
	ef.wantCopyFiring(t, "grouping", "shop", "blog")
	if n := copyIncidentCount(t, ef); n != 1 {
		t.Fatalf("%d copy incidents, want one for the box", n)
	}
	if n := len(ef.mailsTo(opA)); n != 0 {
		t.Fatalf("%d mails before the grouping ends", n)
	}
	ef.passAt(t, 5*time.Minute)
	got := ef.mailsTo(opA)
	if len(got) != 1 {
		t.Fatalf("mails = %v, want one fire", got)
	}
	for _, want := range []string{passLabel("shop"), passLabel("blog"), "App copies on r10r/b1 have stopped running."} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the fire lacks %q: %s", want, got[0])
		}
	}
	if strings.Contains(got[0], passMember("shop")) {
		t.Errorf("the fire names a key: %s", got[0])
	}
}

func TestCopyUnhealthyBetweenHeartbeatPassesKeeps(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	firingShop(t, ef)
	before := ef.copyListingRows(t)
	ef.hub(t, "hub-a", alertT0.Add(6*time.Minute), passCopy("shop", "running", 0))
	ef.passesTo(t, 6*time.Minute, 9*time.Minute)
	ef.wantCopyFiring(t, "between heartbeat passes", "shop")
	if after := ef.copyListingRows(t); !maps2Equal(before, after) {
		t.Fatalf("listings moved between heartbeat passes: %v -> %v", before, after)
	}
	ef.passAt(t, 10*time.Minute)
	ef.wantCopyFiring(t, "the running reading read")
}

func maps2Equal(a, b map[copyID]copyListing) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || v.Hub != w.Hub || v.Incarnation != w.Incarnation || !v.SampledAt.Equal(w.SampledAt) {
			return false
		}
	}
	return true
}

func TestCopyUnhealthyUnreadHubKeeps(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	firingShop(t, ef)
	recordS3(ef.lat, func(q s3Req) bool { return q.Key == "status/boxes/hub-a.json" })
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	ef.wantCopyFiring(t, "hub unread", "shop")
	if ls := ef.copyListingRows(t); len(ls) != 1 {
		t.Fatalf("listings = %v, want shop's kept", ls)
	}
	recordS3(ef.lat, nil)
	ef.ageObject(t, "status/boxes/hub-a.json", alertT0.Add(-25*time.Hour))
	ef.passesTo(t, 11*time.Minute, 15*time.Minute)
	if _, ok := ef.copyIncident(t); ok {
		t.Fatal("the incident is open after its hub left the listing")
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = '`+passCopyRule+`' AND close_reason = 'box gone'`); n != 1 {
		t.Fatalf("closed as gone = %d, want 1", n)
	}
	if ls := ef.copyListingRows(t); len(ls) != 0 {
		t.Fatalf("listings = %v, want shop's dropped", ls)
	}
	got := ef.mailsTo(opA)
	if len(got) != 2 || !strings.Contains(got[1], "No further reports of copies not running on r10r/b1.") ||
		!strings.Contains(got[1], "Affected: "+passLabel("shop")) {
		t.Fatalf("mails = %v, want the gone clear", got)
	}
}

func TestCopyUnhealthyAppOffRemovesMember(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	k := alertKey{alertScopeFleet, passCopyRule, passMember("shop")}
	if err := ef.st.CommitAlertStep(nil, []alertFire{{Key: k, At: alertT0.Add(-40 * time.Minute)}, {Key: k, At: alertT0.Add(-20 * time.Minute)}}, nil); err != nil {
		t.Fatal(err)
	}
	firingShop(t, ef)
	if in := ef.wantCopyFiring(t, "flapping", "shop"); !in.Flapping {
		t.Fatalf("incident %+v is not flapping", in)
	}
	ef.appRuleSet(t, "shop", false, nil)
	ef.passAt(t, 6*time.Minute)
	if _, ok := ef.copyIncident(t); ok {
		t.Fatal("the incident is held open after its last member's app was switched off")
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = '`+passCopyRule+`' AND close_reason = 'box gone'`); n != 1 {
		t.Fatalf("closed as gone = %d, want 1", n)
	}
	got := ef.mailsTo(opA)
	if len(got) != 2 || !strings.Contains(got[1], "No further reports") {
		t.Fatalf("mails = %v, want the clear", got)
	}
}

func TestCopyUnhealthyQueuedMessagesGoAsWritten(t *testing.T) {
	for _, c := range []struct {
		name string
		off  func(t *testing.T, ef *engineFixture)
	}{
		{"app off", func(t *testing.T, ef *engineFixture) { ef.appRuleSet(t, "shop", false, nil) }},
		{"rule off", func(t *testing.T, ef *engineFixture) { ef.copyRuleSet(t, false, 5) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			ef := newEngineFixture(t, nil)
			if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
				t.Fatal(err)
			}
			ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)
			ef.copyRuleSet(t, true, 5)
			ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
			ef.passesTo(t, 0, 4*time.Minute)
			ef.hook.setStatus(http.StatusInternalServerError)
			ef.passAt(t, 5*time.Minute)
			if reqs := ef.hook.requests(); len(reqs) != 1 {
				t.Fatalf("%d posts at +5, want the failed fire", len(reqs))
			}
			// Switched off with the fire queued: the switch takes effect
			// from the next pass, and the fire goes as written (ruling
			// P2-C).
			c.off(t, ef)
			ef.hook.setStatus(http.StatusOK)
			ef.passAt(t, 6*time.Minute)
			reqs := ef.hook.requests()
			if len(reqs) != 3 {
				t.Fatalf("%d posts by +6, want the fire again and the clear", len(reqs))
			}
			if !strings.Contains(string(reqs[1].body), passLabel("shop")) || !strings.Contains(string(reqs[1].body), "have stopped running") {
				t.Errorf("the queued fire was not sent as written: %s", reqs[1].body)
			}
			if !strings.Contains(string(reqs[2].body), "No further reports") {
				t.Errorf("the clear: %s", reqs[2].body)
			}
			if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE sent_at IS NULL`); n != 0 {
				t.Fatalf("%d rows unsent", n)
			}
		})
	}
}

func TestCopyUnhealthyFilteredHubCounts(t *testing.T) {
	fx, ref, _ := g3StatusWorld(t, "retired")
	ef := &engineFixture{notifyFixture: newNotifyFixtureOn(t, fx)}
	ef.operator(t, opA)
	if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
		t.Fatal(err)
	}
	if kept := fx.srv.activeStatusRows(context.Background(), []status.Box{{Label: ref, GeneratedAt: alertT0}}); len(kept) != 0 {
		t.Fatalf("activeStatusRows keeps %s: the case tests nothing", ref)
	}
	ef.copyRuleSet(t, true, 5)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 20*time.Minute))
	ef.hubSample(t, ref, alertT0, nil, false, passCopy("shop", "down", time.Minute))
	ef.passesTo(t, 0, 10*time.Minute)
	if n := copyIncidentCount(t, ef); n != 0 {
		t.Fatalf("%d copy incidents for a copy two hubs list, want none", n)
	}
	if d := ef.srv.copyDiagNow(); !slices.Contains(d.MultiHub, passLabel("shop")) {
		t.Fatalf("copyDiag.MultiHub = %v, want shop's copy named", d.MultiHub)
	}
}

func TestCopyUnhealthyPerAppOnUnderFleetOff(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.copyRuleSet(t, false, 5)
	ef.appRuleSet(t, "shop", true, nil)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.wantCopyFiring(t, "on for the app", "shop")
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'fire' AND sent_at IS NOT NULL`); n != 1 {
		t.Fatalf("%d fires delivered, want 1", n)
	}
}

func TestCopyUnhealthyOneOfTwoRecovers(t *testing.T) {
	ef := newCopyFixture(t, "shop", "blog")
	ef.copyRuleSet(t, true, 5)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute), passCopy("blog", "down", 10*time.Minute))
	ef.passesTo(t, 0, 5*time.Minute)
	ef.wantCopyFiring(t, "both", "shop", "blog")
	ef.hub(t, "hub-a", alertT0.Add(7*time.Minute), passCopy("shop", "running", 0), passCopy("blog", "down", 17*time.Minute))
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	ef.wantCopyFiring(t, "shop recovered", "blog")
}

func TestCopyUnhealthyRuleOffSendsClear(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	firingShop(t, ef)
	ef.copyRuleSet(t, false, 5)
	ef.passAt(t, 6*time.Minute)
	if _, ok := ef.copyIncident(t); ok {
		t.Fatal("the incident is open after the rule was switched off")
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'clear' AND sent_at IS NOT NULL`); n != 1 {
		t.Fatalf("%d clears delivered, want 1", n)
	}
}

func TestCopyUnhealthyOffAppListingDropped(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passAt(t, 0)
	if ls := ef.copyListingRows(t); len(ls) != 1 {
		t.Fatalf("listings = %v, want shop's", ls)
	}
	// An incomplete heartbeat without it is no omission.
	at := alertT0.Add(3 * time.Minute)
	ef.hubSample(t, "hub-a", at, &at, false)
	ef.passesTo(t, time.Minute, 5*time.Minute)
	if ls := ef.copyListingRows(t); len(ls) != 1 {
		t.Fatalf("listings = %v after an incomplete omission, want shop's", ls)
	}
	at = alertT0.Add(8 * time.Minute)
	ef.hub(t, "hub-a", at)
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	if ls := ef.copyListingRows(t); len(ls) != 0 {
		t.Fatalf("listings = %v after the hub's complete omission, want none", ls)
	}
}

func TestCopyUnhealthyBoxAlertSourceIgnored(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.copyRuleSet(t, false, 5)
	firing := metrics.RuleState{Firing: true, Value: 1, FiredAt: alertT0}
	publishAlert(t, ef.rel, metrics.AlertState{V: 1, Box: "b1", UpdatedAt: alertT0,
		Rules: map[string]metrics.RuleState{copyUnhealthyKind: firing, passCopyRule: firing}})
	// The watcher's history says operator A was told: the cutover opens
	// nothing for it either.
	ef.told(t, "b1", copyUnhealthyKind, opA, true)
	ef.passesTo(t, 0, 10*time.Minute)
	if n := copyIncidentCount(t, ef); n != 0 {
		t.Fatalf("%d copy incidents from a box alert object, want none", n)
	}
	if got := ef.mailsTo(opA); len(got) != 0 {
		t.Fatalf("mails = %v, want none", got)
	}
}

func TestCopyUnhealthyInheritsFleetThreshold(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.copyRuleSet(t, false, 20)
	ef.appRuleSet(t, "shop", true, nil)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passesTo(t, 0, 10*time.Minute)
	if n := copyIncidentCount(t, ef); n != 0 {
		t.Fatalf("%d copy incidents under the fleet's 20 minutes", n)
	}
	ef.hub(t, "hub-a", alertT0.Add(12*time.Minute), passCopy("shop", "down", 22*time.Minute))
	ef.passesTo(t, 11*time.Minute, 15*time.Minute)
	ef.wantCopyFiring(t, "past the fleet's 20 minutes", "shop")
}

func TestCopyUnhealthyRemovedAppNeverRejoins(t *testing.T) {
	const linkID = "0123456789ab"
	for _, c := range []struct {
		name   string
		create func(t *testing.T, ef *engineFixture)
		remove func(t *testing.T, ef *engineFixture)
	}{
		{name: "purged",
			create: func(t *testing.T, ef *engineFixture) {
				if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
					t.Fatal(err)
				}
			},
			remove: func(t *testing.T, ef *engineFixture) {
				if err := ef.st.TrashAppRow(OpsAccountID, "shop", alertT0); err != nil {
					t.Fatal(err)
				}
				if err := ef.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "unlinked",
			create: func(t *testing.T, ef *engineFixture) {
				if ok, err := insertAppRow(ef.st.db, newAppRow{AccountID: OpsAccountID, App: "shop", CreatedBy: "owner@example.com",
					CreatedAt: alertT0.Unix(), LinkID: linkID}); err != nil || !ok {
					t.Fatalf("linked app insert = %v, %v", ok, err)
				}
			},
			remove: func(t *testing.T, ef *engineFixture) {
				if ok, err := ef.st.deleteLinkedAppRow(context.Background(), OpsAccountID, "shop", linkID); err != nil || !ok {
					t.Fatalf("deleteLinkedAppRow = %v, %v", ok, err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ef := newCopyFixture(t, "blog")
			c.create(t, ef)
			ef.copyRuleSet(t, true, 5)
			ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute), passCopy("blog", "down", 10*time.Minute))
			ef.passesTo(t, 0, 5*time.Minute)
			ef.wantCopyFiring(t, "both", "shop", "blog")
			c.remove(t, ef)
			ef.passAt(t, 6*time.Minute)
			ef.wantCopyFiring(t, "shop removed", "blog")
			ef.hub(t, "hub-a", alertT0.Add(8*time.Minute), passCopy("shop", "down", 18*time.Minute), passCopy("blog", "down", 18*time.Minute))
			ef.passesTo(t, 7*time.Minute, 11*time.Minute)
			ef.wantCopyFiring(t, "the first heartbeat pass after", "blog")
			ef.hub(t, "hub-a", alertT0.Add(13*time.Minute), passCopy("shop", "down", 23*time.Minute), passCopy("blog", "down", 23*time.Minute))
			ef.passesTo(t, 12*time.Minute, 15*time.Minute)
			ef.wantCopyFiring(t, "the second heartbeat pass after", "blog")
		})
	}
}

func TestCopyUnhealthyLiveAppsReadFails(t *testing.T) {
	ef := newCopyFixture(t, "shop", "blog")
	firingShop(t, ef)
	// Off for shop, so a pass that read the apps would remove its member.
	ef.appRuleSet(t, "shop", false, nil)
	ef.hub(t, "hub-a", alertT0.Add(6*time.Minute), passCopy("shop", "down", 16*time.Minute), passCopy("blog", "down", 16*time.Minute))
	if _, err := ef.st.db.Exec(`ALTER TABLE apps RENAME TO apps_away`); err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Duration{6 * time.Minute, 10 * time.Minute} {
		ef.now = alertT0.Add(d)
		ctx, run := jobCtx()
		if err := ef.srv.alertEnginePass(ctx); err != nil {
			t.Fatalf("pass at +%v: %v", d, err)
		}
		if run.err == nil || !strings.Contains(run.err.Error(), "live apps") {
			t.Fatalf("pass at +%v: job error %v, want the live apps read named", d, run.err)
		}
		ef.wantCopyFiring(t, "live apps unread", "shop")
	}
	if _, err := ef.st.db.Exec(`ALTER TABLE apps_away RENAME TO apps`); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, 11*time.Minute, 15*time.Minute)
	ef.wantCopyFiring(t, "live apps read again", "blog")
}

// Astra branch R1 P2-1: shop's app is switched off while its incident
// gathers members, and the apps read fails on the pass at NotifyAt. The
// copy incident passes through that pass unchanged: no fire is queued, it
// stays unnotified with shop its member. A disk incident due at the same
// pass fires as usual, and its row drains. With the apps read again shop
// leaves, and the incident closes having told nobody.
func TestCopyUnhealthyReadFailsAtNotifyAt(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.copyRuleSet(t, true, 5)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	publishAlert(t, ef.rel, diskState("box-9", true))
	ef.passesTo(t, 0, 4*time.Minute)
	before := ef.wantCopyFiring(t, "shop gathering", "shop")
	if before.Notified || !before.NotifyAt.Equal(alertT0.Add(alertNotifyDelay)) {
		t.Fatalf("incident %+v, want unnotified and due at +5", before)
	}
	// Switched off after the +4 pass: the +5 pass is the first that could
	// see it, and its apps read fails.
	ef.appRuleSet(t, "shop", false, nil)
	if _, err := ef.st.db.Exec(`ALTER TABLE apps RENAME TO apps_away`); err != nil {
		t.Fatal(err)
	}
	ef.now = alertT0.Add(alertNotifyDelay)
	ctx, run := jobCtx()
	if err := ef.srv.alertEnginePass(ctx); err != nil {
		t.Fatalf("pass at NotifyAt: %v", err)
	}
	if run.err == nil || !strings.Contains(run.err.Error(), "live apps") {
		t.Fatalf("job error %v, want the live apps read named", run.err)
	}
	after := ef.wantCopyFiring(t, "held at NotifyAt", "shop")
	if !sameAlertIncident(before, after) {
		t.Fatalf("the held incident moved:\n before %+v\n after  %+v", before, after)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox o JOIN alert_incidents i ON i.id = o.incident_id
 WHERE i.rule LIKE 'copy_unhealthy%'`); n != 0 {
		t.Fatalf("%d rows queued for the held copy incident, want none", n)
	}
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "box-9") {
		t.Fatalf("mails = %v, want the disk fire alone, drained in the held pass", got)
	}
	if _, err := ef.st.db.Exec(`ALTER TABLE apps_away RENAME TO apps`); err != nil {
		t.Fatal(err)
	}
	ef.passAt(t, 6*time.Minute)
	if _, ok := ef.copyIncident(t); ok {
		t.Fatal("the incident is open after its app was read as off")
	}
	if got := ef.mailsTo(opA); len(got) != 1 {
		t.Fatalf("mails = %v, want the disk fire alone: the copy incident told nobody", got)
	}
}

// copyRuleTo saves the fleet's copy rule on, at 5 minutes, sending to ids.
func (ef *engineFixture) copyRuleTo(t *testing.T, ids ...int64) {
	t.Helper()
	n := 5.0
	if err := ef.st.SetAlertRule(alertScopeFleet, copyUnhealthyKind, alertRuleSetting{Enabled: true, Threshold: &n, ConnectorIDs: ids}); err != nil {
		t.Fatal(err)
	}
}

// outboxKinds is every outbox row's kind, oldest first, with "+" for a
// sent one.
func (ef *engineFixture) outboxKinds(t *testing.T, connector int64) []string {
	t.Helper()
	var out []string
	for _, o := range ef.outbox(t, connector) {
		k := o.kind
		if o.sent {
			k += "+"
		}
		out = append(out, k)
	}
	return out
}

// Astra branch R1 P2-2, R2 P2-1: the copy rule's sole connector is a Slack
// one not yet confirmed, so the fire at NotifyAt queues nothing though the
// incident is marked notified, and it is not told. Confirmed later, the
// connector gets no clear when the last app, or the whole rule, is
// switched off.
func TestCopyUnhealthyNoClearWhenToldNobody(t *testing.T) {
	for _, c := range []struct {
		name string
		off  func(t *testing.T, ef *engineFixture)
	}{
		{"app switched off", func(t *testing.T, ef *engineFixture) { ef.appRuleSet(t, "shop", false, nil) }},
		{"rule switched off", func(t *testing.T, ef *engineFixture) { ef.copyRuleSet(t, false, 5) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			ef := newCopyFixture(t, "shop")
			hook := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", false)
			ef.copyRuleTo(t, hook)
			ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
			ef.passesTo(t, 0, 5*time.Minute)
			if in := ef.wantCopyFiring(t, "shop firing", "shop"); !in.Notified || in.Told {
				t.Fatalf("incident %+v, want notified at +5 and told nobody", in)
			}
			if rows := ef.outbox(t, hook); len(rows) != 0 {
				t.Fatalf("rows for the unconfirmed connector: %+v", rows)
			}
			if err := ef.st.ConfirmAlertConnector(hook); err != nil {
				t.Fatal(err)
			}
			c.off(t, ef)
			ef.passAt(t, 6*time.Minute)
			if _, ok := ef.copyIncident(t); ok {
				t.Fatal("the incident is open after the switch-off")
			}
			if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'clear'`); n != 0 {
				t.Fatalf("%d clears queued for an incident that told nobody, want none", n)
			}
			if reqs := ef.hook.requests(); len(reqs) != 0 {
				t.Fatalf("Slack got %d messages, want none", len(reqs))
			}
			if got := ef.mailsTo(opA); len(got) != 0 {
				t.Fatalf("mails = %v, want none", got)
			}
		})
	}
}

// Astra branch R2 P2-1: the fire is queued to the rule's sole connector,
// which fails, and the connector is deleted with its unsent row. The rule
// is pointed at a new connector, and the last app switched off: the clear
// is still owed, and goes to the rule's connector now.
func TestCopyUnhealthyClearOwedAfterConnectorDeleted(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.hook.setStatus(http.StatusInternalServerError)
	old := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/old", true)
	ef.copyRuleTo(t, old)
	ef.hub(t, "hub-a", alertT0, passCopy("shop", "down", 10*time.Minute))
	ef.passesTo(t, 0, 5*time.Minute)
	if in := ef.wantCopyFiring(t, "shop firing", "shop"); !in.Told {
		t.Fatalf("incident %+v, want told once its fire is queued", in)
	}
	if got := ef.outboxKinds(t, old); !slices.Equal(got, []string{"fire"}) {
		t.Fatalf("old connector's rows = %v, want the fire, unsent", got)
	}
	if err := ef.st.DeleteAlertConnector(alertScopeFleet, old); err != nil {
		t.Fatal(err)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'fire'`); n != 0 {
		t.Fatalf("%d fire rows after deleting their connector, want none", n)
	}
	ef.hook.setStatus(http.StatusOK)
	next := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/next", true)
	ef.copyRuleTo(t, next)
	ef.appRuleSet(t, "shop", false, nil)
	ef.passAt(t, 6*time.Minute)
	if _, ok := ef.copyIncident(t); ok {
		t.Fatal("the incident is open after its last app was switched off")
	}
	if got := ef.outboxKinds(t, next); !slices.Equal(got, []string{"clear+"}) {
		t.Fatalf("new connector's rows = %v, want the clear, sent", got)
	}
}

// Fable branch R2 P2-1: the sole connector is unconfirmed at NotifyAt, then
// confirmed. A second copy stops after half an hour, so the connector is
// sent an update; when both recover it gets exactly one clear.
func TestCopyUnhealthyOneClearAfterAnUpdate(t *testing.T) {
	ef := newCopyFixture(t, "shop", "blog")
	hook := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T/B/x", false)
	ef.copyRuleTo(t, hook)
	for m := 0; m <= 45; m++ {
		d := time.Duration(m) * time.Minute
		if m%5 == 0 {
			copies := []replicas.Copy{passCopy("shop", "down", 10*time.Minute+d)}
			switch {
			case m >= 40:
				copies = []replicas.Copy{passCopy("shop", "running", 0), passCopy("blog", "running", 0)}
			case m >= 35:
				copies = append(copies, passCopy("blog", "down", d-25*time.Minute))
			}
			ef.hub(t, "hub-a", alertT0.Add(d), copies...)
		}
		if m == 6 {
			if err := ef.st.ConfirmAlertConnector(hook); err != nil {
				t.Fatal(err)
			}
		}
		ef.passAt(t, d)
		if m == 5 {
			if in := ef.wantCopyFiring(t, "shop at NotifyAt", "shop"); !in.Notified || in.Told {
				t.Fatalf("incident %+v, want notified and told nobody", in)
			}
		}
	}
	if _, ok := ef.copyIncident(t); ok {
		t.Fatal("the incident is open after both copies recovered")
	}
	if got := ef.outboxKinds(t, hook); !slices.Equal(got, []string{"update+", "clear+"}) {
		t.Fatalf("connector's rows = %v, want the update then one clear", got)
	}
}

// Fable branch R1 P3-3: a pass with no root listing read and no copy
// incident open reads nothing for the copy rule, so a broken apps table
// fails no such pass. One with a copy incident open still reads, and
// still removes a member whose app was switched off, between heartbeats.
func TestCopyUnhealthySkipsReadsWithNothingToJudge(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	ef.passAt(t, 0)
	if _, err := ef.st.db.Exec(`ALTER TABLE apps RENAME TO apps_away`); err != nil {
		t.Fatal(err)
	}
	ef.now = alertT0.Add(time.Minute)
	ctx, run := jobCtx()
	if err := ef.srv.alertEnginePass(ctx); err != nil {
		t.Fatal(err)
	}
	if run.err != nil {
		t.Fatalf("a pass with nothing to judge read the apps: job error %v", run.err)
	}
	if _, err := ef.st.db.Exec(`ALTER TABLE apps_away RENAME TO apps`); err != nil {
		t.Fatal(err)
	}

	ef2 := newCopyFixture(t, "shop")
	firingShop(t, ef2)
	ef2.appRuleSet(t, "shop", false, nil)
	ef2.passAt(t, 6*time.Minute) // not a heartbeat pass
	if _, ok := ef2.copyIncident(t); ok {
		t.Fatal("a member whose app was switched off is kept between heartbeat passes")
	}
	if got := ef2.mailsTo(opA); len(got) != 2 || !strings.Contains(got[1], "No further reports") {
		t.Fatalf("mails = %v, want the fire then its clear", got)
	}
}

func TestCopyUnhealthyMessagesShowLabels(t *testing.T) {
	ef := newEngineFixture(t, nil)
	mail := ef.addEmail(t, alertScopeFleet, "ops@example.com", "", true)
	slack := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)
	hook := ef.addHook(t, alertConnectorWebhook, "https://hooks.example.com/alerts", true)
	in := alertIncident{Scope: alertScopeFleet, Rule: passCopyRule, Level: alertRuleLevel(passCopyRule),
		OpenedAt: alertT0.Add(-49 * time.Hour), NotifyAt: alertT0, Members: []string{passMember("shop")}, Notified: true}
	if err := ef.st.CommitAlertStep([]alertIncident{in}, nil, nil); err != nil {
		t.Fatal(err)
	}
	open, _, err := ef.st.AlertStepInputs(ef.now)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %v, %v", open, err)
	}
	in.ID = open[0].ID
	type sent struct{ what, text string }
	var all []sent
	for _, members := range [][]string{{"shop"}, {"shop", "blog"}} {
		var keys, labels []string
		for _, a := range members {
			keys, labels = append(keys, passMember(a)), append(labels, passLabel(a))
		}
		for _, c := range []struct{ kind, closeAs, what string }{
			{kind: alertKindFire, what: "App copies on r10r/b1 have stopped running."},
			{kind: alertKindUpdate, what: "Now also affected: " + strings.Join(labels, ", ") + ". App copies on r10r/b1 have stopped running."},
			{kind: alertKindReminder, what: "This has been open for 2 days. App copies on r10r/b1 have stopped running."},
			{kind: alertKindClear, closeAs: alertCloseCleared, what: "Copies not running has cleared on r10r/b1."},
			{kind: alertKindClear, closeAs: alertCloseGone, what: "No further reports of copies not running on r10r/b1."},
		} {
			kind := c.kind
			em := alertEmit{Incident: in, Kind: kind, Joined: keys}
			em.Incident.Members, em.Incident.CloseReason = keys, c.closeAs
			n := alertEmitNote(em, newAlertSignals(), ef.now)
			if n.What != c.what {
				t.Errorf("%s/%s what = %q, want %q", kind, c.closeAs, n.What, c.what)
			}
			if n.Subject != keys[0] || !slices.Equal(n.Members, keys) {
				t.Fatalf("%s note keeps %q %v, want the keys", kind, n.Subject, n.Members)
			}
			before := len(ef.hook.requests())
			mails := len(ef.mail.sentCopy())
			for _, c := range []int64{mail, slack, hook} {
				ef.queue(t, c, in.ID, kind, n)
			}
			ef.drain(t)
			reqs := ef.hook.requests()[before:]
			got := ef.mail.sentCopy()[mails:]
			subjects := ef.mail.subjectsCopy()[mails:]
			wantMails := 1
			if kind == alertKindReminder {
				wantMails = 0 // email has the digest instead
			}
			if len(reqs) != 2 || len(got) != wantMails || len(subjects) != wantMails {
				t.Fatalf("%s/%d: %d posts, %d mails", kind, len(members), len(reqs), len(got))
			}
			what := kind + "/" + c.closeAs + "/" + strings.Join(members, ",")
			var msgs []sent
			if wantMails > 0 {
				msgs = append(msgs, sent{what + " email", subjects[0] + "\n" + got[0]})
			}
			for _, r := range reqs {
				msgs = append(msgs, sent{what + " " + r.path, string(r.body)})
			}
			// The headline is the rule's own name on the box, and every
			// copy is listed under Affected, one included.
			head := map[string]string{alertKindFire: "Copies not running on r10r/b1", alertKindUpdate: "More affected: Copies not running on r10r/b1",
				alertKindReminder: "Still open: Copies not running on r10r/b1", alertKindClear: "Cleared: Copies not running on r10r/b1"}[kind]
			affected := strings.Join(labels, ", ")
			if wantMails > 0 && (subjects[0] != "[carlos] "+head || !strings.Contains(got[0], "Affected: "+affected+"\n")) {
				t.Errorf("%s email: subject %q, body %s; want %q and Affected: %s", what, subjects[0], got[0], head, affected)
			}
			var slackBody, hookBody []byte
			for _, r := range reqs {
				if strings.HasPrefix(r.path, "/services/") {
					slackBody = r.body
				} else {
					hookBody = r.body
				}
			}
			var slackMsg struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(slackBody, &slackMsg); err != nil || slackMsg.Text != head ||
				!strings.Contains(string(slackBody), "*Affected:* "+affected) {
				t.Errorf("%s slack: text %q (%v), body %s; want %q and Affected: %s", what, slackMsg.Text, err, slackBody, head, affected)
			}
			var hookMsg struct {
				Subject string   `json:"subject"`
				Members []string `json:"members"`
			}
			if err := json.Unmarshal(hookBody, &hookMsg); err != nil || hookMsg.Subject != labels[0] || !slices.Equal(hookMsg.Members, labels) {
				t.Errorf("%s webhook: subject %q members %v (%v); want %q and %v", what, hookMsg.Subject, hookMsg.Members, err, labels[0], labels)
			}
			for _, m := range msgs {
				if !strings.Contains(m.text, "r10r/b1") || !strings.Contains(m.text, labels[0]) {
					t.Errorf("%s does not name the box and %s: %s", m.what, labels[0], m.text)
				}
				if len(labels) > 1 && !strings.Contains(m.text, labels[1]) {
					t.Errorf("%s does not name %s: %s", m.what, labels[1], m.text)
				}
			}
			all = append(all, msgs...)
		}
	}
	for _, m := range all {
		for _, key := range []string{passMember("shop"), passMember("blog")} {
			if strings.Contains(m.text, key) {
				t.Errorf("%s names the key %s: %s", m.what, key, m.text)
			}
		}
		// The per-subject title form ("Copies not running (r10r/b1)")
		// appears in no line of any message.
		if strings.Contains(m.text, "(r10r/b1)") {
			t.Errorf("%s uses the per-subject title: %s", m.what, m.text)
		}
	}
	// The snooze link is for the canonical key, and its page names the label.
	var body struct {
		SnoozeURL string `json:"snooze_url"`
	}
	if err := json.Unmarshal(ef.hook.requests()[len(ef.hook.requests())-1].body, &body); err != nil {
		t.Fatal(err)
	}
	prefix := ef.srv.cfg.Origin + "/alerts/snooze/"
	if !strings.HasPrefix(body.SnoozeURL, prefix) {
		t.Fatalf("snooze_url = %q", body.SnoozeURL)
	}
	door := newBrowser(t)
	if st, _, page := get(t, door, body.SnoozeURL); st != http.StatusOK || !strings.Contains(page, passLabel("shop")) ||
		strings.Contains(page, passMember("shop")) {
		t.Fatalf("snooze page = %d, want the label in its heading: %s", st, page)
	}
	if st, _, _ := postForm(t, door, body.SnoozeURL, url.Values{"for": {"1h"}}); st != http.StatusOK {
		t.Fatalf("snooze = %d", st)
	}
	if on, err := ef.st.Snoozed(alertScopeFleet, passCopyRule, passMember("shop"), ef.now); err != nil || !on {
		t.Fatalf("Snoozed(the key) = %v, %v; want snoozed", on, err)
	}
	// History names the label too.
	if row := alertHistoryRowOf(alertIncident{Rule: passCopyRule, Members: []string{passMember("shop"), passMember("blog")}}, ef.now); !strings.Contains(row.Affected, passLabel("blog")) ||
		strings.Contains(row.Affected, passMember("blog")) {
		t.Fatalf("history affected = %q", row.Affected)
	}
}

func TestCopyUnhealthyListingsSurviveRestart(t *testing.T) {
	ef := newCopyFixture(t, "shop")
	firingShop(t, ef)
	ef.restartServer(t)
	if l := ef.copyListingRows(t)[copyID{Account: opsSqid, App: "shop", Host: "shop.example.com", Fleet: "r10r", Box: "b1"}]; l.Hub != "hub-a" {
		t.Fatalf("listing after a restart = %+v, want hub-a's", l)
	}
	// hub-a restarts: a heartbeat before its prober synced, then its new
	// job reads the copy down under N.
	at := alertT0.Add(6 * time.Minute)
	ef.hubSample(t, "hub-a", at, &at, false)
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	ef.wantCopyFiring(t, "the hub's pre-sync heartbeat", "shop")
	// The new server's heartbeat passes are +6, +11 and so on.
	ef.hub(t, "hub-a", alertT0.Add(10*time.Minute), passCopy("shop", "down", time.Minute))
	ef.passesTo(t, 11*time.Minute, 15*time.Minute)
	ef.wantCopyFiring(t, "the hub's new job under N", "shop")
}

// restartServer replaces the fixture's server with a new one on the same
// database and bucket, wired to the same recording senders and clock: a
// console process restart.
func (ef *engineFixture) restartServer(t *testing.T) {
	t.Helper()
	old := ef.srv
	srv, err := NewServer(old.cfg, ef.st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.replicaKicks.Wait)
	srv.consoleMail = old.consoleMail
	srv.sendFederated = nil
	srv.alertSeal.Store(old.alertSeal.Load())
	srv.alertHTTP = old.alertHTTP
	srv.alertClock = old.alertClock
	ef.srv = srv
}

// copyDiagOf names the hubs that dropped the copy fields, the ones on a
// release below the fields' and listing copies without them, and the
// copies more than one fresh hub lists, by label, at most copyDiagNamed. A
// stale heartbeat, a hub at the release or later, and one whose release
// does not parse are left out.
func TestCopyDiagOf(t *testing.T) {
	now := alertT0
	legacy := func(label, rel string, at time.Time) status.Box {
		b := heartbeat(label, at, nil, false, passCopy("shop", "down", 0))
		b.Metrics.Release = rel
		return b
	}
	dropped := status.Box{Label: "hub-d", GeneratedAt: now, Metrics: &status.BoxMetrics{CopyFieldsDropped: true}}
	staleDropped := status.Box{Label: "hub-s", GeneratedAt: now.Add(-time.Hour), Metrics: &status.BoxMetrics{CopyFieldsDropped: true}}
	decoded := []status.Box{dropped, staleDropped, legacy("hub-old", "v0.47.2", now), legacy("hub-new", "v0.49.0", now),
		legacy("hub-dev", "abc1234", now), legacy("hub-stale", "v0.40.0", now.Add(-time.Hour))}
	listers := map[copyID]copyListers{}
	for i := range 12 {
		app := fmt.Sprintf("app%02d", i)
		listers[copyID{Account: opsSqid, App: app, Host: app + ".example.com", Box: "b1"}] = copyListers{Count: 2}
		listers[copyID{Account: opsSqid, App: app, Host: app + ".example.com", Box: "b2"}] = copyListers{Count: 2}
	}
	listers[copyID{Account: opsSqid, App: "shop", Host: "shop.example.com", Box: "b1"}] = copyListers{Count: 1, Hub: "hub-a"}
	d := copyDiagOf(decoded, listers, "v0.49.0", now)
	// hub-new lists copies with no sample time on the release since: its
	// heartbeat dropped the fields in the unmarked last tier.
	if !slices.Equal(d.DroppedHubs, []string{"hub-d", "hub-new"}) || !slices.Equal(d.OldHubs, []string{"hub-old"}) || !d.At.Equal(now) {
		t.Fatalf("diag = %+v", d)
	}
	if len(d.MultiHub) != copyDiagNamed || d.MultiHub[0] != opsSqid+"/app00 (app00.example.com)" || slices.Contains(d.MultiHub, passLabel("shop")) {
		t.Fatalf("MultiHub = %v, want the first %d labels, once each", d.MultiHub, copyDiagNamed)
	}
	// With no release set, no hub is old.
	if d := copyDiagOf(decoded, nil, "", now); len(d.OldHubs) != 0 || len(d.MultiHub) != 0 {
		t.Fatalf("with no release set, diag = %+v", d)
	}
	// Against the release this slice ships in: a hub on the one before is
	// old. One on it, or on v0.100.0 (which a string comparison would put
	// below v0.55.0), that lists copies with no sample time dropped them to
	// fit, in the last tier, which has no marker (Fable branch R1 P3-1).
	// A fresh hub that lists none is neither.
	shipped := []status.Box{legacy("hub-0540", "v0.54.0", now), legacy("hub-0550", "v0.55.0", now), legacy("hub-0100", "v0.100.0", now),
		{Label: "hub-empty", GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.55.0"}}}
	if d := copyDiagOf(shipped, nil, copyFieldsSince, now); !slices.Equal(d.OldHubs, []string{"hub-0540"}) ||
		!slices.Equal(d.DroppedHubs, []string{"hub-0100", "hub-0550"}) {
		t.Fatalf("against %s, OldHubs = %v, DroppedHubs = %v; want hub-0540 old, hub-0100 and hub-0550 dropped",
			copyFieldsSince, d.OldHubs, d.DroppedHubs)
	}
	// A fleet-wide roll names at most copyDiagNamed hubs of each kind, the
	// first by label.
	var many []status.Box
	for i := range 12 {
		many = append(many, legacy(fmt.Sprintf("old-%02d", i), "v0.47.2", now),
			status.Box{Label: fmt.Sprintf("drop-%02d", i), GeneratedAt: now, Metrics: &status.BoxMetrics{CopyFieldsDropped: true}})
	}
	d = copyDiagOf(many, nil, "v0.49.0", now)
	if len(d.OldHubs) != copyDiagNamed || d.OldHubs[0] != "old-00" || d.OldHubs[copyDiagNamed-1] != "old-09" ||
		len(d.DroppedHubs) != copyDiagNamed || d.DroppedHubs[0] != "drop-00" || d.DroppedHubs[copyDiagNamed-1] != "drop-09" {
		t.Fatalf("12 old and 12 dropped hubs: old %v, dropped %v; want the first %d of each", d.OldHubs, d.DroppedHubs, copyDiagNamed)
	}
}

// The copy rule is looked up by its kind wherever a rule's name is a
// copy incident's (copy_unhealthy@<box>): the dashboard lists it with
// the box rules, the save door refuses it, and the Rules page shows the kind off
// with no settings row.
func TestCopyUnhealthyByKind(t *testing.T) {
	af := newAlertsPageFixture(t)
	for _, c := range []struct {
		name  string
		check func(t *testing.T)
	}{
		{"dashboard includes copy incidents", func(t *testing.T) {
			open := []alertIncident{
				{Scope: alertScopeFleet, Rule: passCopyRule, Members: []string{passMember("shop")}},
				{Scope: alertScopeFleet, Rule: "disk", Members: []string{"box-1"}},
			}
			af.srv.feedAlertsNow(open, newAlertSignals(), af.now)
			got, _ := af.srv.alertsNow.Firing()
			if len(got) != 2 || got[0].Rule != passCopyRule || got[0].Box != passMember("shop") ||
				got[1].Rule != "disk" || got[1].Box != "box-1" {
				t.Fatalf("dashboard = %+v, want box-1's disk and the copy incident", got)
			}
		}},
		{"save door refuses a copy incident's name", func(t *testing.T) {
			if st, _ := af.post(t, "/fleet/alerts/rules/"+copyUnhealthyKind+"@b1", "enabled", "on"); st != http.StatusNotFound {
				t.Fatalf("save %s@b1 = %d, want 404", copyUnhealthyKind, st)
			}
			if st, _ := af.post(t, "/fleet/alerts/rules/"+copyUnhealthyKind, "threshold", "10"); st != http.StatusSeeOther {
				t.Fatalf("save %s = %d, want saved", copyUnhealthyKind, st)
			}
			if settings, err := af.st.AlertRuleSettings(alertScopeFleet); err != nil || len(settings) != 1 ||
				settings[copyUnhealthyKind].Enabled || *settings[copyUnhealthyKind].Threshold != 10 {
				t.Fatalf("settings = %+v, %v; want only the kind's row, off at 10", settings, err)
			}
			if _, err := af.st.db.Exec(`DELETE FROM alert_rules`); err != nil {
				t.Fatal(err)
			}
		}},
		{"Rules page shows the kind off with no row", func(t *testing.T) {
			v, err := af.srv.alertsView(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, r := range v.Rules {
				switch r.Rule {
				case copyUnhealthyKind:
					found = true
					if r.Enabled || !r.Editable || r.ThresholdValue != 5 || r.ThresholdMin != 3 || r.ThresholdMax != 60 {
						t.Fatalf("copy rule row = %+v, want off, editable, 5 in 3..60", r)
					}
				case "box_silent":
					if !r.Enabled {
						t.Fatalf("box_silent shows off with no row")
					}
				}
			}
			if !found {
				t.Fatal("no copy rule row on the Rules page")
			}
		}},
	} {
		t.Run(c.name, c.check)
	}
}
