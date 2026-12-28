package console

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
)

// GET /api/cli/system/incidents: the alert engine's fleet incidents as
// JSON, for `carlos system incidents` and for a job that reviews them. It
// is what the dashboard callout and /fleet/alerts/history show, read from
// the same rows, and it writes nothing.
//
// The open incidents come from the store rather than alertsNow, so a
// console that has just started, or one whose engine is failing, still
// names what is open. Checks says whether the list can be trusted: an
// empty list from an engine that is not running is not good news.

// The states Checks.State takes.
const (
	incidentChecksOK     = "ok"
	incidentChecksFailed = "failed"  // the last run failed
	incidentChecksNotRun = "not_run" // no run has finished since this console started
	incidentChecksLate   = "late"    // the last run finished over incidentChecksLateAfter ago
	incidentChecksOff    = "off"     // a host-claim console, which does not run the engine
)

// incidentChecksLateAfter is how old the engine's last run may be. The
// engine runs every minute; ten is engine_silent's threshold.
const incidentChecksLateAfter = 10 * time.Minute

// The states an incident takes. quiet is a flapping incident held open with
// nothing firing.
const (
	incidentFiring = "firing"
	incidentQuiet  = "quiet"
	incidentClosed = "closed"
)

type systemIncidentChecks struct {
	State   string     `json:"state"`
	LastRan *time.Time `json:"last_ran,omitempty"`
}

// systemIncident is one incident. Kind and Subject are Rule's two halves
// (verify_unverified@<host>). Account and App are the sqid and the app name
// a restore-test rule's host names, AccountName the account's name when it
// is found. ReasonCode and Reason are set only for a restore test that is
// not running, Reading only for the copies crashes left: how many there
// are. Since is the earliest time a member now firing began, which
// can be after OpenedAt once a flapping incident fires again; OpenedAt when
// the engine has not said.
type systemIncident struct {
	ID          int64      `json:"id"`
	Rule        string     `json:"rule"`
	Kind        string     `json:"kind"`
	Subject     string     `json:"subject,omitempty"`
	Level       string     `json:"level"`
	State       string     `json:"state"`
	Flapping    bool       `json:"flapping"`
	Title       string     `json:"title"`
	OpenedAt    time.Time  `json:"opened_at"`
	Since       time.Time  `json:"since"`
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
	CloseReason string     `json:"close_reason,omitempty"`
	Members     []string   `json:"members"`
	Account     string     `json:"account,omitempty"`
	AccountName string     `json:"account_name,omitempty"`
	App         string     `json:"app,omitempty"`
	ReasonCode  string     `json:"reason_code,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Reading     string     `json:"reading,omitempty"`
	HowLong     string     `json:"how_long,omitempty"`
	WhatToDo    string     `json:"what_to_do,omitempty"`
	URL         string     `json:"url"`
}

// systemIncidentsView is the door's answer. Incidents is the open ones,
// oldest first, then with ?closed=1 the closed ones among the newest
// alertHistoryLimit, newest first.
type systemIncidentsView struct {
	Checks    systemIncidentChecks `json:"checks"`
	Incidents []systemIncident     `json:"incidents"`
}

// handleAPISystemIncidents is GET /api/cli/system/incidents, behind
// apiSystemRoller, the gate of `carlos system status`, and closed to every
// service credential by its route's empty Set.
func (s *Server) handleAPISystemIncidents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	v, err := s.systemIncidents(r.Context(), r.URL.Query().Get("closed") == "1", s.alertClockNow())
	if err != nil {
		log.Printf("console: api system incidents: %v", err)
		jsonError(w, http.StatusInternalServerError, alertPageCopy["page.err"])
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// systemIncidentsBetweenReads, when set (tests only), runs in
// systemIncidents after the open read and before the history read.
var systemIncidentsBetweenReads func()

func (s *Server) systemIncidents(ctx context.Context, closed bool, now time.Time) (systemIncidentsView, error) {
	v := systemIncidentsView{Checks: s.systemIncidentChecks(now), Incidents: []systemIncident{}}
	open, err := s.store.OpenAlertIncidents(ctx, alertScopeFleet)
	if err != nil {
		return systemIncidentsView{}, err
	}
	firing, _ := s.alertsNow.Firing()
	byID := map[int64][]FiringAlert{}
	for _, f := range firing {
		byID[f.IncidentID] = append(byID[f.IncidentID], f)
	}
	listed := map[int64]bool{}
	for _, in := range open {
		listed[in.ID] = true
		v.Incidents = append(v.Incidents, s.systemIncidentOf(in, byID[in.ID]))
	}
	if !closed {
		return v, nil
	}
	if systemIncidentsBetweenReads != nil {
		systemIncidentsBetweenReads()
	}
	recent, err := s.store.RecentAlertIncidents(alertScopeFleet, alertHistoryLimit)
	if err != nil {
		return systemIncidentsView{}, err
	}
	for _, in := range recent {
		// An incident the engine closed between the two reads is already
		// listed as open; it is not listed twice.
		if !in.ClosedAt.IsZero() && !listed[in.ID] {
			v.Incidents = append(v.Incidents, s.systemIncidentOf(in, nil))
		}
	}
	return v, nil
}

// systemIncidentChecks is how the alert engine's job stands at now.
func (s *Server) systemIncidentChecks(now time.Time) systemIncidentChecks {
	if s.cfg.HostClaim {
		return systemIncidentChecks{State: incidentChecksOff}
	}
	for _, j := range s.jobs.Snapshot() {
		if j.Name != "StartAlertEngine" || j.LastRan.IsZero() {
			continue
		}
		ran := j.LastRan.UTC()
		c := systemIncidentChecks{State: incidentChecksOK, LastRan: &ran}
		switch {
		case now.Sub(ran) > incidentChecksLateAfter:
			c.State = incidentChecksLate
		case j.State == JobFailed:
			c.State = incidentChecksFailed
		}
		return c
	}
	return systemIncidentChecks{State: incidentChecksNotRun}
}

// systemIncidentOf is in as the door says it; firing is its members firing
// now, as the engine's last pass read them.
func (s *Server) systemIncidentOf(in alertIncident, firing []FiringAlert) systemIncident {
	kind, subject := metrics.SplitRule(in.Rule)
	out := systemIncident{
		ID: in.ID, Rule: in.Rule, Kind: kind, Subject: subject, Level: in.Level, State: incidentFiring,
		Flapping: in.Flapping, Title: alertRuleTitle(in.Rule), OpenedAt: in.OpenedAt, Since: in.OpenedAt,
		CloseReason: in.CloseReason, Members: copyMemberLabels(in.Rule, in.Members),
		URL: s.cfg.Origin + alertIncidentHref(in.ID),
	}
	if out.Members == nil {
		out.Members = []string{}
	}
	switch {
	case !in.ClosedAt.IsZero():
		at := in.ClosedAt
		out.State, out.ClosedAt = incidentClosed, &at
	case in.quiet():
		out.State = incidentQuiet
	}
	if _, ok := alertCopy["rule."+kind+".what_to_do"]; ok {
		out.HowLong, out.WhatToDo = alertRuleCopy(in.Rule, "how_long"), alertRuleCopy(in.Rule, "what_to_do")
	}
	if app, sqid, ok := s.verifyHost(in.Rule); ok && alertHostRule(in.Rule) {
		out.App, out.Account = app, sqid
		if acct, err := s.store.OperatorAccountBySqid(sqid); err != nil {
			log.Printf("console: incident %d account %q: %v", in.ID, sqid, err)
		} else if acct != nil {
			out.AccountName = acct.Name
		}
	}
	var since time.Time
	copies, unread := 0.0, 0
	for _, f := range firing {
		if !f.Since.IsZero() && (since.IsZero() || f.Since.Before(since)) {
			since = f.Since
		}
		if kind == "verify_unverified" && f.HasValue && out.ReasonCode == "" {
			out.ReasonCode, out.Reason = verifyReason(f.Value)
		}
		copies += f.Value
		if !f.HasValue {
			unread++
		}
	}
	if kind == metrics.CrashCopyRule && len(firing) > 0 && unread == 0 { // each box counts its own
		out.Reading = alertValueText(in.Rule, copies)
	}
	if !since.IsZero() {
		out.Since = since
	}
	return out
}

// verifyReason is the code and the words of the restore-test reason whose
// alert value is v; both are "" for a value this console does not know.
func verifyReason(v float64) (code, label string) {
	for _, r := range alerting.VerifyReasons {
		if alerting.VerifyReasonValue(r.Code) == v {
			return r.Code, r.Label
		}
	}
	return "", ""
}
