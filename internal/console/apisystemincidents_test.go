package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/svcrole"
)

const incidentsPath = "/api/cli/system/incidents"

// TestAPISystemIncidentsGate: the status door's gate, through the real
// router. No bearer is 401, a service credential whatever its role is the
// closed door's 403, and a person who is neither an ops owner nor a system
// operator gets the unknown door's 404.
func TestAPISystemIncidentsGate(t *testing.T) {
	fx := newConsoleFixture(t)
	if st, body := getRaw(t, fx.ts.URL+incidentsPath, ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s, want 401", st, body)
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "inc-admin", "", svcrole.Admin)
	if st, body := getRaw(t, fx.ts.URL+incidentsPath, svc); st != http.StatusForbidden || !strings.Contains(body, "closed to service credentials") {
		t.Fatalf("service credential = %d %s, want the closed door's 403", st, body)
	}
	stranger := cliToken(t, fx, "bill@keymail.dev", "code-inc-stranger")
	_, ghost := getRaw(t, fx.ts.URL+"/api/cli/system/no-such-door", stranger)
	if st, body := getRaw(t, fx.ts.URL+incidentsPath, stranger); st != http.StatusNotFound || body != ghost {
		t.Fatalf("neither owner nor operator = %d %q, want 404 %q", st, body, ghost)
	}
	fx.srv.cfg.SystemOperators = []string{"bill@keymail.dev"}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-inc-owner")
	for who, tok := range map[string]string{"system operator": stranger, "ops owner": owner} {
		res := cliGet(t, fx.ts.URL+incidentsPath, tok)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d (Cache-Control %q), want 200 no-store", who, res.StatusCode, res.Header.Get("Cache-Control"))
		}
	}
}

func incidentsOf(t *testing.T, fx *consoleFixture, tok, query string) systemIncidentsView {
	t.Helper()
	st, body := getRaw(t, fx.ts.URL+incidentsPath+query, tok)
	if st != http.StatusOK {
		t.Fatalf("incidents%s = %d %s", query, st, body)
	}
	var v systemIncidentsView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestAPISystemIncidentsView: the open incidents come from the store, so
// they are named before the engine's first pass; that pass adds since and
// the reason; a quiet flapping one says so; closed ones only with closed=1.
func TestAPISystemIncidentsView(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	fx.srv.alertClock = func() time.Time { return alertT0.Add(time.Hour) }
	owner := cliToken(t, fx, "paul@keymail.dev", "code-inc-view")

	sqid := alertSqid(t, fx.st, OpsAccountID)
	rule := "verify_unverified@blog." + sqid + ".oncarlos.test"
	unverified := alertTestIncident(rule, "box-a")
	unverified.LastSeenAt = time.Time{}
	quiet := alertTestIncident("disk", "box-b")
	quiet.Flapping = true
	closed := alertTestIncident("mem", "box-c")
	closed.ClosedAt, closed.CloseReason = alertT0.Add(time.Minute), alertCloseCleared
	if err := fx.st.CommitAlertStep([]alertIncident{unverified, quiet, closed}, nil, nil); err != nil {
		t.Fatal(err)
	}

	v := incidentsOf(t, fx, owner, "")
	if len(v.Incidents) != 2 {
		t.Fatalf("incidents = %+v, want the two open ones", v.Incidents)
	}
	a, b := v.Incidents[0], v.Incidents[1]
	if a.Rule != rule || a.Kind != "verify_unverified" || a.App != "blog" || a.Account != sqid || a.AccountName == "" ||
		a.State != incidentFiring || a.Title != alertRuleTitle(rule) || a.WhatToDo == "" || a.Reason != "" || !a.Since.Equal(alertT0) {
		t.Fatalf("before a pass = %+v", a)
	}
	if want := alertIncidentHref(a.ID); !strings.HasSuffix(a.URL, want) {
		t.Fatalf("url = %q, want …%s", a.URL, want)
	}
	if b.State != incidentQuiet || !b.Flapping || b.Subject != "" || b.Account != "" {
		t.Fatalf("quiet = %+v", b)
	}

	earlier := alertT0.Add(-time.Minute)
	fx.srv.alertsNow.set([]FiringAlert{{Box: "box-a", Rule: rule, IncidentID: a.ID, Since: earlier,
		Value: alerting.VerifyReasonValue("nothing_replicated"), HasValue: true}})
	a = incidentsOf(t, fx, owner, "").Incidents[0]
	if a.ReasonCode != "nothing_replicated" || a.Reason != "nothing has been copied yet" || !a.Since.Equal(earlier) {
		t.Fatalf("after a pass = %+v", a)
	}

	// A member that began firing after the incident opened (it flapped and
	// came back) is what since says, as the dashboard does.
	later := alertT0.Add(20 * time.Minute)
	fx.srv.alertsNow.set([]FiringAlert{{Box: "box-a", Rule: rule, IncidentID: a.ID, Since: later}})
	if got := incidentsOf(t, fx, owner, "").Incidents[0].Since; !got.Equal(later) {
		t.Fatalf("since after a flap = %v, want %v", got, later)
	}

	all := incidentsOf(t, fx, owner, "?closed=1").Incidents
	if len(all) != 3 || all[2].State != incidentClosed || all[2].ClosedAt == nil || all[2].CloseReason != alertCloseCleared {
		t.Fatalf("with closed = %+v", all)
	}
}

// TestAPISystemIncidentsOpenBeyondHistory: an open incident older than the
// newest alertHistoryLimit is still named.
func TestAPISystemIncidentsOpenBeyondHistory(t *testing.T) {
	fx := newConsoleFixture(t)
	batch := []alertIncident{alertTestIncident("disk", "box-a")}
	for range alertHistoryLimit + 1 {
		in := alertTestIncident("mem", "box-b")
		in.ClosedAt, in.CloseReason = alertT0.Add(time.Minute), alertCloseCleared
		batch = append(batch, in)
	}
	if err := fx.st.CommitAlertStep(batch, nil, nil); err != nil {
		t.Fatal(err)
	}
	v := incidentsOf(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-inc-old"), "")
	if len(v.Incidents) != 1 || v.Incidents[0].Kind != "disk" {
		t.Fatalf("incidents = %+v, want the old open one", v.Incidents)
	}
}

// TestAPISystemIncidentsChecks: an empty list says whether anything was
// looking.
func TestAPISystemIncidentsChecks(t *testing.T) {
	fx := newConsoleFixture(t)
	s := fx.srv
	now := time.Now()
	s.jobs = newJobRegistry(func() time.Time { return now })
	state := func(at time.Time) string { return s.systemIncidentChecks(at).State }
	if got := state(now); got != incidentChecksNotRun {
		t.Fatalf("before a run = %q", got)
	}
	pass := func(err error) {
		_ = s.jobs.Run(context.Background(), "StartAlertEngine", func(context.Context) error { return err })
	}
	pass(nil)
	if got := state(now); got != incidentChecksOK {
		t.Fatalf("after a run = %q", got)
	}
	if got := state(now.Add(incidentChecksLateAfter + time.Second)); got != incidentChecksLate {
		t.Fatalf("a run long ago = %q", got)
	}
	pass(errors.New("no bucket"))
	if got := state(now); got != incidentChecksFailed {
		t.Fatalf("after a failed run = %q", got)
	}
	s.cfg.HostClaim = true
	if got := state(now); got != incidentChecksOff {
		t.Fatalf("host claim = %q", got)
	}
}

// TestAPISystemIncidentsClosedBetweenReads: an incident the engine closes
// after the open read and before the history read is listed once.
func TestAPISystemIncidentsClosedBetweenReads(t *testing.T) {
	fx := newConsoleFixture(t)
	in := alertTestIncident("disk", "box-a")
	if err := fx.st.CommitAlertStep([]alertIncident{in}, nil, nil); err != nil {
		t.Fatal(err)
	}
	open, err := fx.st.OpenAlertIncidents(context.Background(), alertScopeFleet)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %v, %v", open, err)
	}
	closed := open[0]
	closed.ClosedAt, closed.CloseReason = alertT0.Add(time.Minute), alertCloseCleared
	closed.NotifyAt = alertT0.Add(5 * time.Minute)
	systemIncidentsBetweenReads = func() {
		if err := fx.st.CommitAlertStep([]alertIncident{closed}, nil, nil); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { systemIncidentsBetweenReads = nil })
	v, err := fx.srv.systemIncidents(context.Background(), true, alertT0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Incidents) != 1 || v.Incidents[0].ID != open[0].ID {
		t.Fatalf("incidents = %+v, want incident %d once", v.Incidents, open[0].ID)
	}
}
