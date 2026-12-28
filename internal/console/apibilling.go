package console

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/http"
	"slices"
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
	// A quick refusal outside the lock while the subscription is live, for
	// the reasons closed only once it has ended. The deciding read is made
	// again under the account's billing hold, with the problem re-checked
	// there (Astra round 2 finding 3).
	if p.Subscription != "" && !problemClosableWhileLive(p.Reason) && p.Reason != problemUnrecognised {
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
	if status, msg := s.closeBillingProblem(r.Context(), p, addr, note, now); status != http.StatusOK {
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

// closeBillingProblem closes problem p under its account's billing hold, the
// hold every sync of that account takes: it looks the account up, takes the
// hold and runs closeBillingProblemLocked. A problem with no account (an
// unknown customer, or an account since deleted) has no account state to
// protect and is closed by closeOrphanBillingProblem, without a hold.
func (s *Server) closeBillingProblem(ctx context.Context, p *billingProblem, addr, note string, now time.Time) (int, string) {
	if p.AccountID != 0 {
		acct, err := s.store.AccountByID(p.AccountID)
		if err != nil {
			log.Printf("console: api billing close %d: account: %v", p.ID, err)
			return http.StatusInternalServerError, billingCopyFailed
		}
		if acct != nil {
			h, release, err := s.holdBilling(acct)
			if err != nil {
				return http.StatusConflict, planCopyExempt
			}
			defer release()
			return s.closeBillingProblemLocked(h, ctx, p, addr, note, now)
		}
	}
	return s.closeOrphanBillingProblem(ctx, p, addr, note, now)
}

// closeOrphanBillingProblem closes a problem that belongs to no account:
// the problem is re-read, the subscription read decides as for any 6a
// reason, and nothing is written but the close. An operation_unresolved
// problem always has an account, so one without is refused rather than
// decided without the hold.
func (s *Server) closeOrphanBillingProblem(ctx context.Context, p *billingProblem, addr, note string, now time.Time) (int, string) {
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
	if cur.Reason == problemOperationUnresolved {
		log.Printf("console: api billing close %d: an operation_unresolved problem with no account; refused", p.ID)
		return http.StatusInternalServerError, billingCopyFailed
	}
	if cur.Subscription != "" && !problemClosableWhileLive(cur.Reason) {
		sub, err := s.billing.cfg.Provider.Subscription(ctx, cur.Subscription)
		switch {
		case errors.Is(err, billing.ErrNotFound):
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

// closeBillingProblemLocked closes problem p under its account's billing
// hold: it re-reads the problem (a sync may have resolved it), makes the
// deciding provider read there, refuses 6a's reasons while the subscription
// is live, and for a missing subscription the provider still has no record
// of, ends it in the same critical section. An operation_unresolved problem
// (Call 17) closes when the fresh read shows the operation's target (then
// applied), or on the operator's note saying what the Dashboard request log
// shows: executed without the target visible is a 409; not-executed records
// the operation abandoned. A seats_unpaid problem (plans 6b; none opens
// since #1033) closes on the operator's word, as the other reasons that are
// closable while live do. It answers the HTTP status and, for a refusal,
// the door copy.
func (s *Server) closeBillingProblemLocked(h billingHold, ctx context.Context, p *billingProblem, addr, note string, now time.Time) (int, string) {
	var acct *Account
	if p.AccountID != 0 {
		a, err := s.store.AccountByID(p.AccountID)
		if err != nil {
			log.Printf("console: api billing close %d: account: %v", p.ID, err)
			return http.StatusInternalServerError, billingCopyFailed
		}
		acct = a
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
	if cur.Reason == problemUnrecognised && cur.Subscription != "" && acct != nil {
		// The prices may have been corrected since. A sync then records what
		// was bought and resolves the problem itself.
		if err := s.syncSubscriptionLocked(h, ctx, acct, cur.Subscription, now); err != nil {
			log.Printf("console: api billing close %d: syncing: %v", p.ID, err)
			return http.StatusServiceUnavailable, billingCopyProviderDown
		}
		if cur, err = s.store.BillingProblem(p.ID); err != nil || cur == nil {
			log.Printf("console: api billing close %d: reread: %v", p.ID, err)
			return http.StatusInternalServerError, billingCopyFailed
		}
		if !cur.ClosedAt.IsZero() {
			return http.StatusOK, ""
		}
	}
	if cur.Subscription != "" {
		ctx = s.billingClock(ctx)
		sub, err := s.billing.cfg.Provider.Subscription(ctx, cur.Subscription)
		switch {
		case errors.Is(err, billing.ErrNotFound):
			if cur.Reason == problemSubscriptionMissing && acct != nil {
				if err := s.endMissingSubscriptionLocked(h, ctx, acct, cur.Subscription, now); err != nil {
					log.Printf("console: api billing close %d: ending the missing subscription: %v", p.ID, err)
					return http.StatusInternalServerError, billingCopyFailed
				}
			}
			if cur.Reason == problemOperationUnresolved {
				// No read can show the target: the operator's note decides.
				if status, msg := s.closeUnresolvedOpLocked(h, acct, cur.Subscription, nil, note, now); status != http.StatusOK {
					return status, msg
				}
			}
		case err != nil:
			log.Printf("console: api billing close %d: reading subscription: %v", p.ID, err)
			return http.StatusServiceUnavailable, billingCopyProviderDown
		case cur.Reason == problemOperationUnresolved:
			if status, msg := s.closeUnresolvedOpLocked(h, acct, cur.Subscription, sub, note, now); status != http.StatusOK {
				return status, msg
			}
		case sub.Live && !problemClosableWhileLive(cur.Reason):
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

// closeUnresolvedOpLocked is the operation_unresolved close's evidence check
// (Call 17), under the hold and after a fresh read of the subscription (sub,
// nil when the provider no longer has it): the target visible settles the
// operation applied and the close goes ahead; otherwise the note must start
// with what the Dashboard request log shows, "executed" (a 409 while the
// target is not visible: the subscription must be put right first) or
// "not-executed" (the operation is abandoned).
func (s *Server) closeUnresolvedOpLocked(h billingHold, acct *Account, subscription string, sub *billing.Subscription, note string, now time.Time) (int, string) {
	_, _ = h, acct
	op, err := s.store.OutstandingOp(subscription)
	if err != nil {
		log.Printf("console: api billing close: operation of %s: %v", subscription, err)
		return http.StatusInternalServerError, billingCopyFailed
	}
	if op == nil || (op.State != opSending && op.State != opUnresolved) {
		return http.StatusOK, "" // settled meanwhile: nothing left to decide
	}
	if sub != nil && targetMet(op.Target, sub) {
		if err := s.store.MarkOpApplied(op.ID, sub.PeriodEnd, now); err != nil {
			log.Printf("console: api billing close: applying %s: %v", op.ID, err)
			return http.StatusInternalServerError, billingCopyFailed
		}
		return http.StatusOK, ""
	}
	word := strings.ToLower(strings.TrimSpace(note))
	if i := strings.IndexAny(word, " \t\n.,;:"); i >= 0 {
		word = word[:i]
	}
	switch word {
	case "executed":
		return http.StatusConflict, billingCopyOpExecutedUnseen
	case "not-executed":
		if op.State == opSending {
			if err := s.store.AdoptOrphanedSending(op.ID, now); err != nil {
				return http.StatusInternalServerError, billingCopyFailed
			}
		}
		if err := s.store.PutBillingOpState(op.ID, opAbandoned, false, now); err != nil {
			log.Printf("console: api billing close: abandoning %s: %v", op.ID, err)
			return http.StatusInternalServerError, billingCopyFailed
		}
		return http.StatusOK, ""
	}
	return http.StatusConflict, billingCopyOpEvidence
}

// The operator's money doors (billing dashboard plan 1): the revenue as of
// now, every figure through the money gate, and the recorded payments.
// Both read the console DB only.

// revenueARR is ARR on the wire: by currency and in euros at RateDay's
// rates, minor units. A refused figure carries no number, only Why.
type revenueARR struct {
	Available  bool             `json:"available"`
	Why        string           `json:"why,omitempty"`
	ByCurrency map[string]int64 `json:"by_currency,omitzero"`
	EUR        *int64           `json:"eur,omitempty"`
	RateDay    *string          `json:"rate_day,omitempty"`
}

// revenueMRR is MRR on the wire: ARR in euros over twelve, rounded.
type revenueMRR struct {
	Available bool   `json:"available"`
	Why       string `json:"why,omitempty"`
	EUR       *int64 `json:"eur,omitempty"`
}

// revenueCount is a count figure on the wire.
type revenueCount struct {
	Available bool   `json:"available"`
	Why       string `json:"why,omitempty"`
	Count     *int   `json:"count,omitempty"`
}

// revenueGroups is the group counts on the wire, every group named.
type revenueGroups struct {
	Available bool           `json:"available"`
	Why       string         `json:"why,omitempty"`
	Counts    map[string]int `json:"counts,omitzero"`
}

// revenueReply is GET /api/cli/billing/revenue's answer.
type revenueReply struct {
	ARR       revenueARR    `json:"arr"`
	MRR       revenueMRR    `json:"mrr"`
	Paying    revenueCount  `json:"paying"`
	Attention revenueCount  `json:"attention"`
	Groups    revenueGroups `json:"groups"`
	Accounts  int           `json:"accounts"`
	TestMode  bool          `json:"test_mode"`
}

// revenueFigures puts each figure of rev through the money gate with the
// inputs it declares and builds the reply from the ones shown: ARR and MRR
// use the facts, the payments, the amounts and the rates of ARR's
// currencies; the paying, attention and group counts the facts and the
// payments; the account count nothing. Pure.
func revenueFigures(rev billingRevenue, in moneyInputs) ([]moneyFigure, revenueReply) {
	currencies := slices.Sorted(maps.Keys(rev.ByCurrency))
	money := moneyUse{Inputs: inFacts | inPayments | inAmounts | ratesUse(currencies...), Currencies: currencies}
	counts := moneyUse{Inputs: inFacts | inPayments}
	var figs []moneyFigure
	gate := func(name string, u moneyUse) (bool, string) {
		ok, why := moneyReady(in, u)
		figs = append(figs, moneyFigure{Name: name, Use: u, Shown: ok, Why: why})
		return ok, why
	}
	reply := revenueReply{Accounts: rev.Accounts, TestMode: rev.TestMode}
	if ok, why := gate("arr", money); ok {
		eur, day := rev.EUR, rev.RateDay
		by := maps.Clone(rev.ByCurrency)
		if by == nil {
			by = map[string]int64{}
		}
		reply.ARR = revenueARR{Available: true, ByCurrency: by, EUR: &eur, RateDay: &day}
	} else {
		reply.ARR = revenueARR{Why: why}
	}
	if ok, why := gate("mrr", money); ok {
		mrr := (rev.EUR + 6) / 12
		reply.MRR = revenueMRR{Available: true, EUR: &mrr}
	} else {
		reply.MRR = revenueMRR{Why: why}
	}
	count := func(name string, n int) revenueCount {
		if ok, why := gate(name, counts); !ok {
			return revenueCount{Why: why}
		}
		return revenueCount{Available: true, Count: &n}
	}
	reply.Paying = count("paying", rev.Paying)
	reply.Attention = count("attention", rev.Attention)
	if ok, why := gate("groups", counts); ok {
		c := map[string]int{}
		for _, g := range billingGroupOrder {
			c[string(g)] = rev.Groups[g]
		}
		reply.Groups = revenueGroups{Available: true, Counts: c}
	} else {
		reply.Groups = revenueGroups{Why: why}
	}
	gate("accounts", moneyUse{})
	return figs, reply
}

// handleAPIBillingRevenue is GET /api/cli/billing/revenue: the revenue as
// of now, a figure whose inputs are not complete refused with the reason.
func (s *Server) handleAPIBillingRevenue(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.billingDoor(w, r); !ok {
		return
	}
	rev, _, err := s.billingRevenueNow(time.Now())
	if err != nil {
		log.Printf("console: api billing revenue: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	_, reply := revenueFigures(rev, rev.Inputs)
	writeJSON(w, http.StatusOK, reply)
}

// billingPaymentReply is one recorded payment on the wire: Account is the
// account's sqid, "" when unmatched or deleted.
type billingPaymentReply struct {
	Movement        string    `json:"movement"`
	Source          string    `json:"source"`
	At              time.Time `json:"at"`
	Account         string    `json:"account"`
	Kind            string    `json:"kind"`
	Reason          string    `json:"reason"`
	Detail          string    `json:"detail"`
	Amount          int64     `json:"amount"`
	Tax             int64     `json:"tax"`
	Currency        string    `json:"currency"`
	Settled         int64     `json:"settled"`
	Fee             int64     `json:"fee"`
	SettledCurrency string    `json:"settled_currency"`
}

// billingPaymentsReply is GET /api/cli/billing/payments's answer. The list
// is a money figure ("payments", declaring inPayments): Payments is sent
// only when the payment record is current, else Why says what is not.
// TestMode is the deployment's mode, so test payments are never taken
// for real money.
type billingPaymentsReply struct {
	Available bool                  `json:"available"`
	Why       string                `json:"why,omitempty"`
	TestMode  bool                  `json:"test_mode"`
	Payments  []billingPaymentReply `json:"payments,omitzero"`
}

// paymentsFigure puts the payments list through the money gate: it
// declares the payment record and nothing else. Pure.
func paymentsFigure(in moneyInputs) moneyFigure {
	u := moneyUse{Inputs: inPayments}
	ok, why := moneyReady(in, u)
	return moneyFigure{Name: "payments", Use: u, Shown: ok, Why: why}
}

// billingPaymentsLimit is how many payments the door lists.
const billingPaymentsLimit = 500

// billingPaymentKinds is what the door's kind may be: "" (every kind but
// fees) or one kind of paymentFilter.
var billingPaymentKinds = map[string]bool{"": true, string(billing.PaymentSubscription): true,
	string(billing.PaymentOnceOff): true, string(billing.PaymentRefund): true, string(billing.PaymentFee): true, "unmatched": true}

// handleAPIBillingPayments is GET /api/cli/billing/payments?month=YYYY-MM&kind=K:
// the recorded payments, newest first, up to billingPaymentsLimit; month
// (UTC) and kind narrow them. While the payment record is not current
// (paymentsFigure refuses) it lists none and says why.
func (s *Server) handleAPIBillingPayments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.billingDoor(w, r); !ok {
		return
	}
	q := r.URL.Query()
	f := paymentFilter{Kind: q.Get("kind"), Limit: billingPaymentsLimit}
	if !billingPaymentKinds[f.Kind] {
		jsonError(w, http.StatusBadRequest, billingCopyKind)
		return
	}
	if m := q.Get("month"); m != "" {
		start, err := time.Parse("2006-01", m)
		if err != nil || len(m) != len("2006-01") {
			jsonError(w, http.StatusBadRequest, billingCopyMonth)
			return
		}
		f.From, f.To = start, start.AddDate(0, 1, 0)
	}
	// The list declares only the payments, so it reads no facts.
	in, err := s.moneyInputsFor(time.Now(), nil, arrTotals{})
	if err != nil {
		log.Printf("console: api billing payments: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	reply := billingPaymentsReply{TestMode: !s.billing.cfg.LiveMode}
	if fig := paymentsFigure(in); !fig.Shown {
		reply.Why = fig.Why
		writeJSON(w, http.StatusOK, reply)
		return
	}
	rows, _, err := s.store.Payments(f)
	if err != nil {
		log.Printf("console: api billing payments: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	sqids := map[int64]string{}
	out := make([]billingPaymentReply, 0, len(rows))
	for _, p := range rows {
		sqid, seen := sqids[p.AccountID]
		if !seen && p.AccountID != 0 {
			a, err := s.store.AccountByID(p.AccountID)
			if err != nil {
				log.Printf("console: api billing payments: account %d: %v", p.AccountID, err)
				jsonError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if a != nil {
				sqid = a.Sqid
			}
			sqids[p.AccountID] = sqid
		}
		out = append(out, billingPaymentReply{Movement: p.Movement, Source: p.Source, At: p.At.UTC(), Account: sqid,
			Kind: string(p.Kind), Reason: p.Reason, Detail: p.Detail, Amount: p.Amount, Tax: p.Tax, Currency: p.Currency,
			Settled: p.Settled, Fee: p.Fee, SettledCurrency: p.SettledCurrency})
	}
	reply.Available, reply.Payments = true, out
	writeJSON(w, http.StatusOK, reply)
}
