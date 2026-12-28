package console

import (
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
)

// A crash's database copy (#2176) is a box rule the console knows: a
// warning, one per instance, naming the instance as the restore test's do.
func TestAlertRuleCrashCopy(t *testing.T) {
	const kind = "ha_crash_copy"
	if kind != metrics.CrashCopyRule {
		t.Fatalf("rule ID %q, the box publishes %q", kind, metrics.CrashCopyRule)
	}
	if _, ok := alertRuleLevels[kind]; !ok {
		t.Fatal("no level of its own") // alertRuleLevel answers warning for a rule it does not know
	}
	rule := metrics.RuleFor(kind, "shop")
	if !slices.Contains(alertRuleOrder, kind) || alertRuleLevel(rule) != alerting.LevelWarning || !alertBoxRule(rule) {
		t.Fatalf("order %v, level %q, a box rule %v", alertRuleOrder, alertRuleLevel(rule), alertBoxRule(rule))
	}
	v := alertRuleRow(kind, nil, nil, alertNoise{})
	if v.When != alerting.CrashCopyWhen || v.Threshold != alerting.CrashCopyThreshold || v.Editable || v.BoxEnv {
		t.Fatalf("row %+v", v)
	}
	if one, two := alertValueText(rule, 1), alertValueText(rule, 2); one != alerting.CrashCopyValueOne || two != "2 copies" {
		t.Fatalf("values %q, %q", one, two)
	}
	sig := newAlertSignals()
	sig.add(alertSignal{Key: alertKey{alertScopeFleet, rule, "box-a"}, Level: alertRuleLevel(rule), Firing: true, Value: 1, At: alertT0})
	n := alertEmitNote(alertEmit{Kind: alertKindFire, Incident: alertIncident{Scope: alertScopeFleet, Rule: rule,
		Level: alertRuleLevel(rule), Members: []string{"box-a"}, OpenedAt: alertT0}}, sig, alertT0)
	if h := alertHeadline(n); h != "Database copy kept after a crash (shop) on box-a" {
		t.Errorf("headline %q", h)
	}
	if n.HowLong != alerting.CrashCopyHowLong || n.WhatToDo != alerting.CrashCopyWhatToDo {
		t.Errorf("lines %q / %q", n.HowLong, n.WhatToDo)
	}
}

// The incidents API names the crash's app and account.
func TestAPISystemIncidentsNamesTheCrashedApp(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	owner := cliToken(t, fx, "paul@keymail.dev", "code-inc-crash")
	sqid := alertSqid(t, fx.st, OpsAccountID)
	in := alertTestIncident("ha_crash_copy@blog."+sqid+".oncarlos.test", "box-a")
	if err := fx.st.CommitAlertStep([]alertIncident{in}, nil, nil); err != nil {
		t.Fatal(err)
	}
	v := incidentsOf(t, fx, owner, "")
	if len(v.Incidents) != 1 || v.Incidents[0].App != "blog" || v.Incidents[0].Account != sqid || v.Incidents[0].WhatToDo == "" {
		t.Fatalf("incidents %+v", v.Incidents)
	}
}

// The API's reading is the number of copies the box last published, so that a
// reader sees another crash.
func TestAPISystemIncidentsCountsTheCrashCopies(t *testing.T) {
	ef := newEngineFixture(t, nil)
	owner := cliToken(t, ef.consoleFixture, "paul@keymail.dev", "code-inc-crash")
	rule := metrics.RuleFor(metrics.CrashCopyRule, "shop.example.com")
	st, at := metrics.AlertState{V: 1, Box: "box-1"}, time.Duration(0)
	for _, copies := range []int{1, 2, 1} {
		st, _ = metrics.Evaluate(metrics.DefaultRules(), st, metrics.Observation{At: alertT0.Add(at), CrashCopies: map[string]int{"shop.example.com": copies}})
		st.UpdatedAt = alertT0.Add(at)
		publishAlert(t, ef.rel, st)
		ef.passesTo(t, at, at+5*time.Minute)
		at += 6 * time.Minute
		v := incidentsOf(t, ef.consoleFixture, owner, "")
		if len(v.Incidents) != 1 || v.Incidents[0].Rule != rule || v.Incidents[0].Reading != alertValueText(rule, float64(copies)) {
			t.Fatalf("%d copies: incidents %+v", copies, v.Incidents)
		}
	}
}

// Copies of one instance's database on two boxes are one incident, whose
// reading is all of them.
func TestAPISystemIncidentsAddsUpTheCrashCopies(t *testing.T) {
	fx := newConsoleFixture(t)
	rule := metrics.RuleFor(metrics.CrashCopyRule, "shop.example.com")
	got := fx.srv.systemIncidentOf(alertTestIncident(rule, "box-a", "box-b"), []FiringAlert{
		{Box: "box-a", Rule: rule, Value: 2, HasValue: true}, {Box: "box-b", Rule: rule, Value: 1, HasValue: true}})
	if got.Reading != alertValueText(rule, 3) {
		t.Fatalf("reading %q", got.Reading)
	}
	// One box's count is not all of them while another's is unknown.
	got = fx.srv.systemIncidentOf(alertTestIncident(rule, "box-a", "box-b"), []FiringAlert{
		{Box: "box-a", Rule: rule, Value: 2, HasValue: true}, {Box: "box-b", Rule: rule}})
	if got.Reading != "" {
		t.Fatalf("reading %q with one box's unknown", got.Reading)
	}
}
