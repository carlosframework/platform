package console

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
)

// TestAlertTextForRestarts: the restarts rule says what its value means,
// reported per unit or not, and an unknown rule still prints a bare number.
func TestAlertTextForRestarts(t *testing.T) {
	for _, c := range []struct {
		rule  string
		value float64
		want  string
	}{
		{"restarts", 5, "5 restarts in 10 minutes"},
		{"restarts@carlos-litestream.service", 5, "5 restarts in 10 minutes"},
		{"somefuturerule", 3, "3"},
	} {
		if got := alertValueText(c.rule, c.value); got != c.want {
			t.Errorf("alertValueText(%q, %v) = %q, want %q", c.rule, c.value, got, c.want)
		}
	}
}

// TestAlertRestartsNamesTheUnit: a per-unit rule is its own incident with
// the boxes as members. It takes its kind's level and words, and its title
// names the unit, so the headline and the clear say which unit it was.
func TestAlertRestartsNamesTheUnit(t *testing.T) {
	const rule = "restarts@carlos-litestream.service"
	now := alertT0
	if got := alertRuleTitle(rule); got != "Restart loop (carlos-litestream.service)" {
		t.Errorf("title = %q", got)
	}
	if got := alertRuleTitle("somefuturerule@thing"); got != "somefuturerule@thing" {
		t.Errorf("an unknown per-subject rule keeps its ID: %q", got)
	}
	if alertRuleLevel(rule) != alertRuleLevels["restarts"] {
		t.Errorf("level = %q, want the kind's %q", alertRuleLevel(rule), alertRuleLevels["restarts"])
	}
	// An incident, not a warning (Paul, 2026-11-03): a platform service in
	// a restart loop is one whose work stops, and for the replicator that
	// means the box's databases stop reaching the bucket.
	if alertRuleLevel(rule) != alerting.LevelIncident {
		t.Errorf("level = %q, want %q", alertRuleLevel(rule), alerting.LevelIncident)
	}

	sig := newAlertSignals()
	sig.add(alertSignal{Key: alertKey{alertScopeFleet, rule, "box-a"}, Level: alertRuleLevel(rule), Firing: true, Value: 5, At: now})
	in := alertIncident{Scope: alertScopeFleet, Rule: rule, Level: alertRuleLevel(rule), Members: []string{"box-a"}, OpenedAt: now}
	n := alertEmitNote(alertEmit{Incident: in, Kind: alertKindFire}, sig, now)
	if h := alertHeadline(n); h != "Restart loop (carlos-litestream.service) on box-a" {
		t.Errorf("fire headline = %q", h)
	}
	if n.What != "A platform service on box-a has restarted repeatedly. Reading: 5 restarts in 10 minutes." {
		t.Errorf("fire what = %q", n.What)
	}
	if n.HowLong != alerting.BoxRuleText["restarts"].HowLong || n.WhatToDo != alerting.BoxRuleText["restarts"].WhatToDo {
		t.Errorf("fire lines = %q / %q", n.HowLong, n.WhatToDo)
	}

	in.CloseReason = alertCloseCleared
	n = alertEmitNote(alertEmit{Incident: in, Kind: alertKindClear}, sig, now)
	if n.What != "Restart loop (carlos-litestream.service) has cleared on box-a." {
		t.Errorf("clear what = %q", n.What)
	}
}

// TestAlertRestartsSettingsAreTheKinds: the Rules section has one restarts
// rule, and what an operator sets there (here, turning it off) holds for
// every unit's incident.
func TestAlertRestartsSettingsAreTheKinds(t *testing.T) {
	now := alertT0
	in := alertIncident{ID: 7, Scope: alertScopeFleet, Rule: "restarts@carlos-relay.service", Level: alertRuleLevel("restarts"),
		Members: []string{"box-a"}, OpenedAt: now}
	conns := []alertConnector{{ID: 1, Kind: alertConnectorEmail, Name: "me", Confirmed: true}}
	emits := []alertEmit{{Incident: in, Kind: alertKindFire}}
	if rows := alertEmitRows(context.Background(), emits, nil, conns, newAlertSignals(), now); len(rows) != 1 {
		t.Fatalf("with no setting the fire goes to every connector: %d rows", len(rows))
	}
	off := map[string]alertRuleSetting{"restarts": {Enabled: false}}
	if rows := alertEmitRows(context.Background(), emits, off, conns, newAlertSignals(), now); len(rows) != 0 {
		t.Fatalf("restarts turned off still queued %d rows", len(rows))
	}
}

// TestSweepAlertsSplitsPerUnitRules: the dashboard's row shows a per-unit
// rule as its kind with the unit beside it.
func TestSweepAlertsSplitsPerUnitRules(t *testing.T) {
	srv, rel := newMetricsFixture(t)
	writeAlertState(t, rel, metrics.AlertState{
		V: 1, Box: "box-a", UpdatedAt: time.Now(),
		Rules: map[string]metrics.RuleState{
			"restarts@carlos-litestream.service": {Firing: true, Value: 4, FiredAt: time.Now()},
			"restarts@carlos-relay.service":      {},
			"disk":                               {Firing: true, Value: 0.9, FiredAt: time.Now()},
		},
	})
	rows, err := srv.sweepAlerts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.Rule] = r.Detail
	}
	if len(rows) != 2 || got["restarts"] != "carlos-litestream.service" || got["disk"] != "" {
		t.Fatalf("rows = %+v", rows)
	}
	if !strings.Contains(alertValueText(rows[1].Rule, rows[1].Value), "restarts in 10 minutes") {
		t.Fatalf("row value = %q", alertValueText(rows[1].Rule, rows[1].Value))
	}
}

// TestAlertRestartsRuleRowStatesItsThreshold: the Rules section shows the
// fixed threshold the box evaluates, not "No threshold".
func TestAlertRestartsRuleRowStatesItsThreshold(t *testing.T) {
	v := alertRuleRow("restarts", nil, nil, alertNoise{})
	if v.Threshold != alertPageCopy["rules.th.restarts"] || !strings.Contains(v.Threshold, "3 restarts in 10 minutes") {
		t.Fatalf("restarts threshold = %q", v.Threshold)
	}
	if !strings.Contains(v.When, "more than 3 times in 10 minutes") {
		t.Fatalf("restarts when = %q", v.When)
	}
}
