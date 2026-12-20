package console

// Email carries only what is urgent as it happens, and one digest a day of
// everything still open (Paul, 2026-12-20: a "Still open" email a day for
// each open alert was noise). Slack and webhook connectors are unchanged:
// they get every message, reminders included.
//
// The digest is queued in the step's own transaction with the day it is for
// (alertStepExtras.DigestDay), so a console that stops between the two
// neither loses it nor sends it twice.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
)

// alertKindDigest is the digest's alert_outbox.kind. Its row names no
// incident: the note lists its own (alertNote.Digest).
const alertKindDigest = "digest"

// alertDigestHour is the hour, UTC, the day's digest is due.
const alertDigestHour = 7

// alertEmailAtOnce are the warnings emailed as they happen, by kind: the
// disk forecast, which is only of use while there is time to act, and
// stopped app copies, which nobody is told about until an operator asks to
// be (the rule starts off).
var alertEmailAtOnce = map[string]bool{"disk_eta": true, copyUnhealthyKind: true}

// alertEmailNow is whether em is emailed as it happens. A reminder never
// is: the digest lists what is still open.
func alertEmailNow(em alertEmit) bool {
	return em.Kind != alertKindReminder &&
		(em.Incident.Level == alerting.LevelIncident || alertEmailAtOnce[alertRuleKind(em.Incident.Rule)])
}

// alertEmitConnectors is the connectors em may go to, before its rule's own
// choice of them (alertRuleConnectors).
func alertEmitConnectors(em alertEmit, conns []alertConnector) []alertConnector {
	return slices.DeleteFunc(slices.Clone(conns), func(c alertConnector) bool {
		if c.Kind == alertConnectorEmail {
			return em.NoEmail || !alertEmailNow(em)
		}
		return em.EmailOnly
	})
}

// alertRowOwed is whether n, queued as kind for c, is still to be sent, and
// trims a digest to what is. Read again as it is sent: a row can wait hours
// on a retry, and one queued by an earlier console, or by the cutover, was
// not held to alertEmailNow.
func (s *Server) alertRowOwed(c alertConnector, kind string, n *alertNote, now time.Time) (bool, error) {
	if alertIncidentKinds[kind] && c.Kind == alertConnectorEmail {
		return alertEmailNow(alertEmit{Incident: alertIncident{Rule: n.Rule, Level: n.Level}, Kind: kind}), nil
	}
	if kind != alertKindDigest {
		return true, nil
	}
	// An earlier day's is out of date: today's replaces it, or is about to.
	if alertDigestDay(n.At) < alertDigestDay(now) {
		return false, nil
	}
	settings, err := s.store.AlertRuleSettings(c.Scope)
	if err != nil {
		return false, err
	}
	n.Digest = slices.DeleteFunc(n.Digest, func(it alertDigestItem) bool { return alertRuleSilent(settings, it.Rule) })
	return len(n.Digest) > 0, nil
}

// alertDigestItem is one open alert in a digest. Title, What, WhatToDo and
// Members are as people read them; Rule and Subject are the key its snooze
// link is minted from. The links are the sender's (addAlertLinks).
type alertDigestItem struct {
	IncidentID  int64    `json:"incident_id"`
	Rule        string   `json:"rule"`
	Subject     string   `json:"subject"`
	Title       string   `json:"title"`
	State       string   `json:"state"`
	What        string   `json:"what"`
	HowLong     string   `json:"how_long"`
	WhatToDo    string   `json:"what_to_do"`
	Members     []string `json:"members,omitempty"`
	IncidentURL string   `json:"incident_url,omitempty"`
	SnoozeURL   string   `json:"snooze_url,omitempty"`
}

// alertDigestDay is the day whose digest is the latest due at now: a day
// starts at alertDigestHour.
func alertDigestDay(now time.Time) string {
	return now.UTC().Add(-alertDigestHour * time.Hour).Format(time.DateOnly)
}

// alertDigestDue is the day to record with the step at now, "" for none, and
// whether its digest is sent. A console with no day recorded only records
// one, so its first digest comes at the next alertDigestHour rather than the
// moment it is rolled.
//
// A recorded day ahead of the clock's means the clock has been put back. Up
// to a day ahead, that day's digest has gone, and nothing is due until the
// day after it. Further ahead, today is recorded and tomorrow's is the next:
// a clock set wrong for a moment costs a day at most, and sends none twice.
func (s *Server) alertDigestDue(ctx context.Context, now time.Time) (day string, send bool) {
	last, err := s.store.AlertDigestDay(ctx)
	if err != nil {
		log.Printf("console: alert engine: digest day: %v", err)
		jobFailed(ctx, fmt.Errorf("digest day: %w", err))
		return "", false
	}
	day = alertDigestDay(now)
	switch {
	case day == last || last == alertDigestDay(now.Add(24*time.Hour)):
		return "", false
	case last > day:
		log.Printf("console: alert engine: the last digest was for %s, after today (%s): the clock was put back, and the next digest is tomorrow's", last, day)
		return day, false
	}
	return day, last != ""
}

// alertDigest is the rows of the digest due at now. ok is false when one
// could not be made: the day stays owed.
func (s *Server) alertDigest(ctx context.Context, open []alertIncident, settings map[string]alertRuleSetting, conns []alertConnector, sig *alertSignals, now time.Time) (rows []alertOutboxRow, ok bool) {
	items := s.alertDigestItems(ctx, open, settings, sig, now)
	for _, c := range conns {
		// One that cannot take it now (suspended, say) is owed nothing: the
		// next day's says the same and more.
		if c.Kind != alertConnectorEmail || alertWithheld(c, alertKindDigest) != "" {
			continue
		}
		n := alertNote{Scope: alertScopeFleet, Kind: alertKindDigest, Subject: s.consoleName(), At: now}
		var tells []int64
		for _, it := range items {
			if len(alertRuleConnectors(settings[alertRuleKind(it.Rule)], []alertConnector{c})) > 0 {
				n.Digest, tells = append(n.Digest, it), append(tells, it.IncidentID)
			}
		}
		if len(n.Digest) == 0 {
			continue
		}
		n.What = fmt.Sprintf(alertCopy["digest.what"], n.Subject)
		body, err := json.Marshal(n)
		if err != nil {
			log.Printf("console: alert engine: encode the digest: %v", err)
			jobFailed(ctx, fmt.Errorf("encode the digest: %w", err))
			return nil, false
		}
		rows = append(rows, alertOutboxRow{ConnectorID: c.ID, Kind: alertKindDigest, Body: body, NextAt: now, Tells: tells})
	}
	return rows, true
}

// alertDigestItems is every open fleet alert a person would have been told
// of by now, incidents first, then oldest first. Left out, as a message
// would be: one still gathering members, a flapping one in its quiet hold, a
// rule that is off and any member snoozed.
func (s *Server) alertDigestItems(ctx context.Context, open []alertIncident, settings map[string]alertRuleSetting, sig *alertSignals, now time.Time) []alertDigestItem {
	snoozed := s.alertSnoozed(ctx, now)
	open = slices.Clone(open)
	slices.SortStableFunc(open, func(a, b alertIncident) int {
		if ai, bi := a.Level == alerting.LevelIncident, b.Level == alerting.LevelIncident; ai != bi {
			if ai {
				return -1
			}
			return 1
		}
		return a.OpenedAt.Compare(b.OpenedAt)
	})
	var items []alertDigestItem
	for _, in := range open {
		if in.ID == 0 || in.Scope != alertScopeFleet || in.quiet() || now.Before(in.NotifyAt) {
			continue
		}
		if alertRuleSilent(settings, in.Rule) {
			continue
		}
		in.Members = slices.DeleteFunc(slices.Clone(in.Members), func(m string) bool {
			return snoozed(alertKey{in.Scope, in.Rule, m})
		})
		if len(in.Members) == 0 {
			continue
		}
		raw := alertEmitNote(alertEmit{Incident: in, Kind: alertKindFire}, sig, now)
		n := alertDisplayNote(raw)
		it := alertDigestItem{IncidentID: in.ID, Rule: in.Rule, Subject: raw.Subject, Title: alertHeadline(n),
			State: fmt.Sprintf(alertCopy["digest.state"], alertPageCopy["rules.level."+in.Level], alertSpan(now.Sub(in.OpenedAt))),
			What:  n.What, HowLong: n.HowLong, WhatToDo: n.WhatToDo}
		if alertListsMembers(n) {
			it.Members = n.Members
		}
		items = append(items, it)
	}
	return items
}

// renderDigest is a digest as an email: each alert under its number, then
// the page that lists them all and the unsubscribe link.
func renderDigest(n alertNote) (subject, body string) {
	subject = alertHeaderLine.Replace(fmt.Sprintf(alertCopy["email.subject"], alertHeadline(n)))
	var b strings.Builder
	line := func(label, v string) {
		if v != "" {
			b.WriteString(alertCopy[label] + ": " + v + "\n")
		}
	}
	b.WriteString(n.What + "\n")
	for i, it := range n.Digest {
		b.WriteString("\n" + strconv.Itoa(i+1) + ". " + it.Title + "\n" + it.State + "\n")
		line("label.what", it.What)
		line("label.how_long", it.HowLong)
		line("label.what_to_do", it.WhatToDo)
		line("label.members", strings.Join(it.Members, ", "))
		line("link.incident", it.IncidentURL)
		line("link.snooze", it.SnoozeURL)
	}
	b.WriteString("\n")
	line("link.digest", n.IncidentURL)
	b.WriteString("\n")
	line("link.unsubscribe", n.UnsubscribeURL)
	return subject, b.String()
}

// AlertDigestDay is the last day a digest was queued for, "" for none yet.
func (s *Store) AlertDigestDay(ctx context.Context) (string, error) {
	var day string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(v), '') FROM alert_meta WHERE k = 'digest_day'`).Scan(&day)
	return day, err
}

// setAlertDigestDay records day and drops any digest still unsent, which the
// day's own replaces: an address that works again gets one, not a backlog.
func setAlertDigestDay(ctx context.Context, tx *sql.Tx, day string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_meta (k, v) VALUES ('digest_day', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, day); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM alert_outbox WHERE kind = ? AND sent_at IS NULL`, alertKindDigest)
	return err
}

// dropAlertDigestRule takes rule's alerts out of scope's digests still
// waiting to be sent, in the save that switches it off, so switching it on
// again before the retry does not bring them back.
func dropAlertDigestRule(ctx context.Context, tx *sql.Tx, scope, rule string) error {
	rows, err := tx.QueryContext(ctx, `SELECT o.id, o.body_json FROM alert_outbox o JOIN alert_connectors c ON c.id = o.connector_id
 WHERE o.sent_at IS NULL AND o.kind = ? AND c.scope = ?`, alertKindDigest, scope)
	if err != nil {
		return err
	}
	defer rows.Close()
	waiting := map[int64][]byte{}
	for rows.Next() {
		var id int64
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return err
		}
		waiting[id] = body
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for id, body := range waiting {
		var n alertNote
		if err := json.Unmarshal(body, &n); err != nil {
			continue // the drain drops it
		}
		was := len(n.Digest)
		n.Digest = slices.DeleteFunc(n.Digest, func(it alertDigestItem) bool { return alertRuleKind(it.Rule) == alertRuleKind(rule) })
		if len(n.Digest) == was {
			continue
		}
		if len(n.Digest) == 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM alert_outbox WHERE id = ?`, id); err != nil {
				return err
			}
			continue
		}
		if body, err = json.Marshal(n); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE alert_outbox SET body_json = ? WHERE id = ?`, body, id); err != nil {
			return err
		}
	}
	return nil
}
