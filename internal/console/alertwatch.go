package console

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

// The keymail half of alert delivery lives here rather than on the box,
// because the only keymail send path that exists is the console's per-user
// OAuth grant (Keymail.SendApp) and the agent has no keymail identity. The
// box judges itself and publishes alerts/boxes/<box>.json; this watcher
// polls that prefix, diffs each rule's firing state against what it last
// told operators (the alert_seen table), and mails the difference — each
// operator with that operator's OWN grant token, so nobody is sent mail on
// a credential they did not personally issue.
//
// The failure posture throughout is "never go silent": an unreadable or
// unparsable alert object is logged and skipped, a send failure leaves the
// transition unrecorded so the next pass retries the whole thing, and no
// path here can panic a console that is otherwise serving fine.

// alertWatchInterval is the poll cadence from the spec: a minute is fast
// enough for a disk filling up and slow enough to be free.
const alertWatchInterval = time.Minute

// alertPrefix is the bucket prefix the agent publishes AlertState under
// (metrics.AlertKey).
const alertPrefix = "alerts/boxes/"

// StartAlertWatcher runs alertPass immediately and then every minute until
// ctx is done. Started from cmd/console's serve(), deliberately NOT from
// NewServer: tests construct servers by the dozen and none of them should
// grow a background goroutine or a keymail send.
func (s *Server) StartAlertWatcher(ctx context.Context) {
	t := time.NewTicker(alertWatchInterval)
	defer t.Stop()
	for {
		if err := s.alertPass(ctx); err != nil {
			log.Printf("console: alert watch: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// operatorGrant is one recipient and the token the console sends AS them
// with. The token is never logged.
type operatorGrant struct {
	address string
	token   string
}

// alertRun is one pass's working state: who to mail, and the operators with
// no grant to mail through — reported at most once per pass, and only if
// the pass had something to say, so a fleet at rest logs nothing.
type alertRun struct {
	to      []operatorGrant
	missing []string
	noted   bool
}

// recipients returns the mailable operators, logging the token-less ones the
// first time a pass actually needs to send.
func (r *alertRun) recipients() []operatorGrant {
	if !r.noted && len(r.missing) > 0 {
		r.noted = true
		log.Printf("console: alert watch: no keymail grant for %s — not notified (they must sign in to the console once)",
			strings.Join(r.missing, ", "))
	}
	return r.to
}

// alertPass reads every alerts/boxes/*.json, diffs each rule's firing state
// against alert_seen, and for each transition mails every operator holding a
// grant and records the new state. It returns an error only for a failure
// that makes the whole pass meaningless (listing the bucket, or reading the
// operator list); per-box and per-rule trouble is logged and stepped over.
func (s *Server) alertPass(ctx context.Context) error {
	if s.cfg.Releases == nil || s.sendApp == nil {
		return nil
	}
	keys, err := s.cfg.Releases.List(ctx, alertPrefix)
	if err != nil {
		return fmt.Errorf("list %s: %w", alertPrefix, err)
	}
	if len(keys) == 0 {
		return nil // no box has ever published an alert: nothing to do
	}
	run, err := s.alertRecipients()
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !strings.HasSuffix(key, ".json") {
			continue
		}
		body, _, err := s.cfg.Releases.Get(ctx, key)
		if err != nil {
			log.Printf("console: alert watch: read %s: %v", key, err)
			continue
		}
		var st metrics.AlertState
		if err := json.Unmarshal(body, &st); err != nil {
			log.Printf("console: alert watch: unparsable %s: %v", key, err)
			continue
		}
		box := st.Box
		if box == "" {
			// Trust the key over an empty body field: the key is what the
			// publisher's own AlertKey produced.
			box = strings.TrimSuffix(strings.TrimPrefix(key, alertPrefix), ".json")
		}
		names := make([]string, 0, len(st.Rules))
		for name := range st.Rules {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			s.alertRule(ctx, run, box, name, st.Rules[name], st.UpdatedAt)
		}
	}
	return nil
}

// alertRecipients resolves the operator list into recipients, splitting off
// the operators the console cannot write as.
func (s *Server) alertRecipients() (*alertRun, error) {
	addrs, err := s.store.Operators()
	if err != nil {
		return nil, fmt.Errorf("operators: %w", err)
	}
	run := &alertRun{}
	for _, addr := range addrs {
		tok, err := s.store.GrantToken(addr)
		if err != nil {
			return nil, fmt.Errorf("grant token for %s: %w", addr, err)
		}
		if tok == "" {
			run.missing = append(run.missing, addr)
			continue
		}
		run.to = append(run.to, operatorGrant{address: addr, token: tok})
	}
	return run, nil
}

// alertRule handles one rule of one box: nothing to do unless its firing
// state differs from what operators were last told.
func (s *Server) alertRule(ctx context.Context, run *alertRun, box, rule string, rs metrics.RuleState, updated time.Time) {
	seen, known, err := s.store.AlertSeen(box, rule)
	if err != nil {
		log.Printf("console: alert watch: alert_seen %s/%s: %v", box, rule, err)
		return
	}
	if known && seen == rs.Firing {
		return
	}
	if !known && !rs.Firing {
		// First sighting of a quiet rule. Record it so a later fire is a
		// transition; say nothing — "everything is fine" is not a page.
		if err := s.store.SetAlertSeen(box, rule, false); err != nil {
			log.Printf("console: alert watch: record %s/%s: %v", box, rule, err)
		}
		return
	}
	subject, body := alertMessage(box, rule, rs, updated)
	delivered := true
	for _, op := range run.recipients() {
		if _, err := s.sendApp(ctx, op.token, op.address, subject, body); err != nil {
			// The address is safe to log; the token never is.
			log.Printf("console: alert watch: keymail %s/%s to %s: %v", box, rule, op.address, err)
			delivered = false
		}
	}
	if !delivered {
		// Leave the transition unrecorded: the next pass retries the whole
		// thing, which may re-mail an operator who did get it. A duplicate
		// page is cheap; a missed one is what this system exists to prevent.
		return
	}
	if err := s.store.SetAlertSeen(box, rule, rs.Firing); err != nil {
		log.Printf("console: alert watch: record %s/%s: %v", box, rule, err)
	}
}

// alertMessage is the operator-facing copy. Plain sentences, and no needle
// beyond the value that triggered the transition — this mail lands in an
// inbox, not on the operator dashboard.
func alertMessage(box, rule string, rs metrics.RuleState, updated time.Time) (subject, body string) {
	at := updated
	if rs.Firing && !rs.FiredAt.IsZero() {
		at = rs.FiredAt
	}
	stamp := at.UTC().Format(time.RFC3339)
	if rs.Firing {
		subject = fmt.Sprintf("[carlos] %s: %s alert", box, rule)
		body = fmt.Sprintf("The %s alert is firing on %s.\n\nValue at the transition: %g\nTime (UTC): %s\n\n"+
			"You are getting this because you hold the CARLOS fleet-operator role.\n", rule, box, rs.Value, stamp)
		return subject, body
	}
	subject = fmt.Sprintf("[carlos] %s: %s cleared", box, rule)
	body = fmt.Sprintf("The %s alert has cleared on %s.\n\nValue at the transition: %g\nTime (UTC): %s\n\n"+
		"You are getting this because you hold the CARLOS fleet-operator role.\n", rule, box, rs.Value, stamp)
	return subject, body
}
