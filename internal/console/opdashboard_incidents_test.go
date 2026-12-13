package console

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// What the dashboard says of the alert engine's box_silent and service_down
// incidents, which it also judges for itself, and of checks that failed.
// Every test runs the engine's own passes and reads the real /fleet page.

// dashEngineFixture is newEngineFixture with an operator signed in and the
// pages on the engine's clock.
func dashEngineFixture(t *testing.T) (*engineFixture, *http.Client) {
	t.Helper()
	ef := newEngineFixture(t, nil)
	c := signInOperator(t, ef.consoleFixture)
	ef.operator(t, opA)
	ef.srv.opNow = func() time.Time { return ef.now }
	return ef, c
}

// silentAfter sets box_silent's threshold, in minutes.
func (ef *engineFixture) silentAfter(t *testing.T, minutes float64) {
	t.Helper()
	if err := ef.st.SetAlertRule(alertScopeFleet, "box_silent", alertRuleSetting{Enabled: true, Threshold: &minutes}); err != nil {
		t.Fatal(err)
	}
}

// dashItemsWith is the callout's items that hold s.
func dashItemsWith(items []string, s string) []string {
	var out []string
	for _, it := range items {
		if strings.Contains(it, s) {
			out = append(out, it)
		}
	}
	return out
}

// TestDashboardShowsABoxSilentIncident: with box_silent at 5 minutes, a
// heartbeat 10 minutes old fires an incident while the dashboard still
// counts the box as reporting (its own line is 15 minutes): the incident is
// on the callout, in the rule's words, and the page never says all clear.
func TestDashboardShowsABoxSilentIncident(t *testing.T) {
	ef, c := dashEngineFixture(t)
	ef.silentAfter(t, 5)
	ef.heartbeat(t, "box-1", alertT0.Add(-10*time.Minute), nil)
	ef.passAt(t, 0)
	body := dashGet(t, ef.consoleFixture, c)
	if strings.Contains(body, dashAllClear) {
		t.Errorf("the page says %q with box_silent firing", dashAllClear)
	}
	items := dashItems(t, body)
	if len(items) != 1 || !strings.Contains(items[0], alertRuleTitle("box_silent")) ||
		!strings.Contains(items[0], `<a href="/fleet/boxes#box-box-1">box-1</a>`) {
		t.Fatalf("items = %q, want the box_silent incident on box-1", items)
	}
}

// TestDashboardSilentBoxIsOneItem: a box silent by the rule and by the
// dashboard's own line is one item, the dashboard's; a second box only the
// rule calls silent keeps the incident, naming that box alone.
func TestDashboardSilentBoxIsOneItem(t *testing.T) {
	ef, c := dashEngineFixture(t)
	ef.silentAfter(t, 5)
	ef.heartbeat(t, "box-1", alertT0.Add(-time.Hour), nil)
	ef.passAt(t, 0)
	items := dashItems(t, dashGet(t, ef.consoleFixture, c))
	if len(items) != 1 || !strings.Contains(items[0], "Box <code>box-1</code> has stopped reporting.") {
		t.Fatalf("items = %q, want box-1's Silent item alone", items)
	}

	ef.heartbeat(t, "box-2", alertT0.Add(-10*time.Minute), nil)
	ef.passesTo(t, time.Minute, 5*time.Minute)
	items = dashItems(t, dashGet(t, ef.consoleFixture, c))
	incident := dashItemsWith(items, alertRuleTitle("box_silent"))
	// box-2's heartbeat is now 15 minutes old, still inside the dashboard's
	// own line.
	if len(items) != 2 || len(incident) != 1 || !strings.Contains(incident[0], "box-2") || strings.Contains(incident[0], "box-1") {
		t.Fatalf("items = %q, want box-1's Silent item and the incident for box-2 alone", items)
	}
}

// TestDashboardShowsAServiceDownIncident: a down service is one item, the
// callout's own. When the summary can no longer be read, so the callout has
// no such item, the open incident is what says it.
func TestDashboardShowsAServiceDownIncident(t *testing.T) {
	ef, c := dashEngineFixture(t)
	ef.fleetServices(t, map[string]bool{"relay": false})
	ef.passAt(t, 0)
	items := dashItems(t, dashGet(t, ef.consoleFixture, c))
	if got := dashItemsWith(items, "relay"); len(got) != 1 || !strings.Contains(got[0], "<code>relay</code> is down.") {
		t.Fatalf("items = %q, want the down service once", items)
	}
	recordS3(ef.lat, func(q s3Req) bool { return q.Key == alertFleetKey })
	items = dashItems(t, dashGet(t, ef.consoleFixture, c))
	if got := dashItemsWith(items, alertRuleTitle("service_down")); len(got) != 1 || !strings.Contains(got[0], ": relay</span>") {
		t.Fatalf("items = %q, want the service_down incident naming relay", items)
	}
}

// TestHeartbeatChecksRetryUntilTheyRead: a heartbeat run with a failed read
// is run again on the next pass, not the fifth, so the job stays failed, and
// the callout says so, until the source reads.
func TestHeartbeatChecksRetryUntilTheyRead(t *testing.T) {
	ef, c := dashEngineFixture(t)
	ef.heartbeat(t, "box-1", alertT0, nil)
	run := func(d time.Duration) JobState {
		t.Helper()
		ef.now = alertT0.Add(d)
		if err := ef.srv.jobs.Run(context.Background(), "StartAlertEngine", ef.srv.alertEnginePass); err != nil {
			t.Fatal(err)
		}
		st, ok := jobStatusOf(ef.srv, "StartAlertEngine")
		if !ok {
			t.Fatal("no StartAlertEngine job")
		}
		return st.State
	}
	listing := func(q s3Req) bool { return q.Key == "" && q.Prefix == alertStatusBoxesPrefix }
	recordS3(ef.lat, listing)
	for i := 0; i < 3; i++ {
		if got := run(time.Duration(i) * time.Minute); got != JobFailed {
			t.Fatalf("pass %d with the listing refused: job %v, want failed", i+1, got)
		}
	}
	recordS3(ef.lat, nil)
	if got := run(3 * time.Minute); got != JobOK {
		t.Fatalf("the pass after the listing reads: job %v, want OK", got)
	}
	if body := dashGet(t, ef.consoleFixture, c); !strings.Contains(body, dashAllClear) {
		t.Errorf("recovered, yet: %s", dashCallout(t, body))
	}
	// Recovered, the checks are back on their own cadence: the next pass
	// reads no heartbeat.
	rec := recordS3(ef.lat, nil)
	if got := run(4 * time.Minute); got != JobOK {
		t.Fatalf("job %v, want OK", got)
	}
	if n := len(slices.DeleteFunc(rec.all(), func(q s3Req) bool { return !listing(q) })); n != 0 {
		t.Errorf("%d heartbeat listings on an ordinary pass, want none", n)
	}
}

// TestAlertAttentionKeepsTheBox: a restore-test rule that names no host, or
// one this console does not recognise, names its boxes; a member with no
// Boxes row is plain text.
func TestAlertAttentionKeepsTheBox(t *testing.T) {
	ef, c := dashEngineFixture(t)
	ef.srv.cfg.AppsDomain = appsTestDomain
	ef.heartbeat(t, "box-1", alertT0, nil)
	link := `<a href="/fleet/boxes#box-box-1">box-1</a>`
	for i, rule := range []string{"verify_coverage", "verify_failed@elsewhere.example.org", "verify_failed"} {
		t.Run(rule, func(t *testing.T) {
			at := ef.now
			alerts := []FiringAlert{{Box: "box-1", Rule: rule, Since: at, IncidentID: int64(i + 1)}}
			ef.srv.alertsNow.set(alerts)
			items := dashItemsWith(dashItems(t, dashGet(t, ef.consoleFixture, c)), alertRuleTitle(rule))
			if len(items) != 1 || !strings.Contains(items[0], link) {
				t.Errorf("items = %q, want box-1 named and linked", items)
			}
		})
	}
	ef.srv.alertsNow.set([]FiringAlert{{Box: "fleets/demo/box-9", Rule: demoSandboxRule, Since: ef.now, IncidentID: 9}})
	items := dashItemsWith(dashItems(t, dashGet(t, ef.consoleFixture, c)), alertRuleTitle(demoSandboxRule))
	if len(items) != 1 || !strings.Contains(items[0], "fleets/demo/box-9") || strings.Contains(items[0], "#box-fleets") {
		t.Errorf("items = %q, want %s", items, fmt.Sprintf("%q as plain text", "fleets/demo/box-9"))
	}
}
