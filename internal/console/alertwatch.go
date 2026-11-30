package console

// The alert watcher's per-recipient keymail helpers. The watcher itself is
// gone (the alert engine, alertengine_pass.go, replaced it); these stay for
// the one-shot operator notices that still mail each operator with their
// own Keymail grant and remember who was told in alert_seen: the claim-SQL
// receipt (claim_runtime.go) and the store notices (storenotify.go). The
// engine's cutover reads alert_seen once (alertstore.go, alertSeenFiring).

import (
	"context"
	"fmt"
	"log"
	"strings"
)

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

// noteMissing names the operators the console cannot write as, at most once
// per pass, called only when the pass actually has something to deliver.
func (r *alertRun) noteMissing() {
	if r.noted || len(r.missing) == 0 {
		return
	}
	r.noted = true
	log.Printf("console: alert watch: no keymail grant for %s — not notified (they must sign in to the console once)",
		strings.Join(r.missing, ", "))
}

// noMailboxAddress is the synthetic alert_seen recipient standing for "no
// operator was mailable when this transition happened". Recording it stops
// the transition replaying — and being re-logged — every minute forever,
// at the honest cost that the alert is simply lost: an operator who gains a
// grant later is not caught up on it (see alertSeenFor).
const noMailboxAddress = ""

// alertRecipients resolves the operator list into recipients, splitting off
// the operators the console cannot write as.
func (s *Server) alertRecipients() (*alertRun, error) {
	addrs, err := s.store.Operators()
	if err != nil {
		return nil, fmt.Errorf("operators: %w", err)
	}
	return s.grantRecipients(addrs)
}

// grantRecipients resolves canonical addresses to their own Keymail grants.
// Alert delivery and one-shot console notifications share this lookup so both
// keep the same missing-grant and per-recipient-token behaviour.
//
// The addresses are principals exactly as stored (operator rows, owners, the
// By of a record) or already-canonicalised configuration: each is used AS IS.
// One that is not canonical (a legacy Sam@... row) is skipped, never
// lower-cased, because its lower-case twin is a different person who does not
// hold the role that made this address a recipient (identity.go).
func (s *Server) grantRecipients(addrs []string) (*alertRun, error) {
	run := &alertRun{}
	seen := make(map[string]bool)
	for _, addr := range addrs {
		if !isCanonicalIdentity(addr) || seen[addr] {
			continue
		}
		seen[addr] = true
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

// alertDue reports whether address must be told that (box, rule) is now in
// this firing state, recording a quiet first sighting as it goes — nobody
// wants mail saying the disk is fine.
//
// An address the console has never written to about this rule falls back to
// the synthetic no-mailbox row: if the transition was already dropped for
// want of any grant at all, an operator who gains a grant afterwards is not
// retroactively paged about it.
func (s *Server) alertDue(ctx context.Context, box, rule, address string, firing bool) bool {
	seen, known, err := s.store.AlertSeen(box, rule, address)
	if err != nil {
		log.Printf("console: alert watch: alert_seen %s/%s for %s: %v", box, rule, address, err)
		jobFailed(ctx, fmt.Errorf("alert_seen %s/%s for %s: %w", box, rule, address, err))
		return false
	}
	if !known && address != noMailboxAddress {
		seen, known, err = s.store.AlertSeen(box, rule, noMailboxAddress)
		if err != nil {
			log.Printf("console: alert watch: alert_seen %s/%s: %v", box, rule, err)
			jobFailed(ctx, fmt.Errorf("alert_seen %s/%s: %w", box, rule, err))
			return false
		}
	}
	if known && seen == firing {
		return false
	}
	if !known && !firing {
		// First sighting of a quiet rule. Record it so a later fire is a
		// transition; say nothing.
		s.recordAlertSeen(ctx, box, rule, address, false)
		return false
	}
	return true
}

func (s *Server) recordAlertSeen(ctx context.Context, box, rule, address string, firing bool) {
	if err := s.store.SetAlertSeen(box, rule, address, firing); err != nil {
		log.Printf("console: alert watch: record %s/%s for %s: %v", box, rule, address, err)
		jobFailed(ctx, fmt.Errorf("record %s/%s for %s: %w", box, rule, address, err))
	}
}
