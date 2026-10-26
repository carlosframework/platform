package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// The operator's billing problem doors (plans 6a, Calls 1 to 3): list the
// problems the sync opened, and close one with a note once it is settled
// at the provider.

// billingProblemReply is one problem on the wire.
type billingProblemReply struct {
	ID           int64      `json:"id"`
	Account      string     `json:"account"`
	Subscription string     `json:"subscription"`
	Reason       string     `json:"reason"`
	Detail       string     `json:"detail"`
	OpenedAt     time.Time  `json:"opened_at"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
	ClosedBy     string     `json:"closed_by,omitempty"`
	Note         string     `json:"note,omitempty"`
}

// billingDoor gates both doors in accountPlanDoor's order: signed in, then
// an operator (the stdlib 404 otherwise), then billing configured (409).
func (s *Server) billingDoor(w http.ResponseWriter, r *http.Request) (string, bool) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return "", false
	}
	isOperator, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api billing: is-operator: %v", err)
		http.NotFound(w, r)
		return "", false
	}
	if !isOperator {
		http.NotFound(w, r)
		return "", false
	}
	if s.billing == nil {
		jsonError(w, http.StatusConflict, billingCopyOff)
		return "", false
	}
	return addr, true
}

func (s *Server) billingProblemReplyFor(p billingProblem) billingProblemReply {
	out := billingProblemReply{ID: p.ID, Subscription: p.Subscription, Reason: p.Reason, Detail: p.Detail,
		OpenedAt: p.OpenedAt.UTC(), ClosedBy: p.ClosedBy, Note: p.Note}
	if p.AccountID != 0 {
		if a, err := s.store.AccountByID(p.AccountID); err == nil && a != nil {
			out.Account = a.Sqid
		}
	}
	if !p.ClosedAt.IsZero() {
		c := p.ClosedAt.UTC()
		out.ClosedAt = &c
	}
	return out
}

// handleAPIBillingProblems is GET /api/cli/billing/problems: open problems,
// newest first; ?all=1 includes closed ones.
func (s *Server) handleAPIBillingProblems(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.billingDoor(w, r); !ok {
		return
	}
	list, err := s.store.BillingProblems(r.URL.Query().Get("all") == "1")
	if err != nil {
		log.Printf("console: api billing problems: %v", err)
		jsonError(w, http.StatusInternalServerError, billingCopyFailed)
		return
	}
	out := make([]billingProblemReply, 0, len(list))
	for _, p := range list {
		out = append(out, s.billingProblemReplyFor(p))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPIBillingProblemClose is POST /api/cli/billing/problems/{id}/close
// with {"note": "..."}. The console cannot see refunds, so the note is the
// operator's record of what they did. It refuses while a fresh read shows
// the subscription still live.
func (s *Server) handleAPIBillingProblemClose(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.billingDoor(w, r)
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		jsonError(w, http.StatusBadRequest, billingCopyNoteRequired)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p, err := s.store.BillingProblem(id)
	if err != nil {
		log.Printf("console: api billing close %d: %v", id, err)
		jsonError(w, http.StatusInternalServerError, billingCopyFailed)
		return
	}
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if !p.ClosedAt.IsZero() {
		jsonError(w, http.StatusConflict, billingCopyClosed)
		return
	}
	now := time.Now()
	// A quick refusal outside the lock while the subscription is live. The
	// deciding read is made again under the account's billing lock, with
	// the problem re-checked there (Astra round 2 finding 3).
	if p.Subscription != "" {
		sub, err := s.billing.cfg.Provider.Subscription(r.Context(), p.Subscription)
		switch {
		case errors.Is(err, billing.ErrNotFound):
		case err != nil:
			log.Printf("console: api billing close %d: reading subscription: %v", id, err)
			jsonError(w, http.StatusServiceUnavailable, billingCopyProviderDown)
			return
		case sub.Live:
			jsonError(w, http.StatusConflict, billingCopyStillLive)
			return
		}
	}
	if status, msg := s.closeBillingProblemLocked(r.Context(), p, addr, note, now); status != http.StatusOK {
		jsonError(w, status, msg)
		return
	}
	log.Printf("console: billing problem %d closed by %s", id, addr)
	closed, err := s.store.BillingProblem(id)
	if err != nil || closed == nil {
		log.Printf("console: api billing close %d: reread: %v", id, err)
		jsonError(w, http.StatusInternalServerError, billingCopyFailed)
		return
	}
	writeJSON(w, http.StatusOK, s.billingProblemReplyFor(*closed))
}

// closeBillingProblemLocked closes problem p under its account's billing
// lock, the lock every sync of that account holds: it re-reads the problem
// (a sync may have resolved it), makes the deciding provider read there,
// refuses while the subscription is live, and for a missing subscription
// the provider still has no record of, ends it in the same critical
// section. It answers the HTTP status and, for a refusal, the door copy.
func (s *Server) closeBillingProblemLocked(ctx context.Context, p *billingProblem, addr, note string, now time.Time) (int, string) {
	var acct *Account
	if p.AccountID != 0 {
		a, err := s.store.AccountByID(p.AccountID)
		if err != nil {
			log.Printf("console: api billing close %d: account: %v", p.ID, err)
			return http.StatusInternalServerError, billingCopyFailed
		}
		acct = a
	}
	if acct != nil {
		defer s.billing.locks.lock(acct.Sqid)()
	}
	cur, err := s.store.BillingProblem(p.ID)
	if err != nil {
		log.Printf("console: api billing close %d: %v", p.ID, err)
		return http.StatusInternalServerError, billingCopyFailed
	}
	if cur == nil {
		return http.StatusNotFound, billingCopyClosed
	}
	if !cur.ClosedAt.IsZero() {
		return http.StatusConflict, billingCopyClosed
	}
	if cur.Subscription != "" {
		sub, err := s.billing.cfg.Provider.Subscription(ctx, cur.Subscription)
		switch {
		case errors.Is(err, billing.ErrNotFound):
			if cur.Reason == problemSubscriptionMissing && acct != nil {
				if err := s.endMissingSubscriptionLocked(ctx, acct, cur.Subscription, now); err != nil {
					log.Printf("console: api billing close %d: ending the missing subscription: %v", p.ID, err)
					return http.StatusInternalServerError, billingCopyFailed
				}
			}
		case err != nil:
			log.Printf("console: api billing close %d: reading subscription: %v", p.ID, err)
			return http.StatusServiceUnavailable, billingCopyProviderDown
		case sub.Live:
			return http.StatusConflict, billingCopyStillLive
		}
	}
	if err := s.store.CloseBillingProblem(p.ID, addr, note, now); err != nil {
		if errors.Is(err, errBillingProblemClosed) {
			return http.StatusConflict, billingCopyClosed
		}
		log.Printf("console: api billing close %d: %v", p.ID, err)
		return http.StatusInternalServerError, billingCopyFailed
	}
	return http.StatusOK, ""
}
