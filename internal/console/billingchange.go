package console

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

// Pack changes, plan upgrades and renewal (plans 6b, Task 10).
//
// Every change is one or two prepared operations sent by sendOpLocked under
// the account's billing hold, computed from a fresh allowance read:
//
//   - a reduction is one ProrateNone pack operation (it takes effect for the
//     next renewal's invoice; the period's paid count stays);
//   - a raise is split by quantityPlan into a free restore up to the
//     period's paid count (ProrateNone) and a charged step beyond it
//     (ProrateNow). A restore keeps away from the renewal (Invariant 4): the
//     whole request is refused unless the period end is more than
//     restoreMargin ahead in provider time. The charge is computed only after
//     a definite restore applied in the same period, from the item the
//     restore's answer names;
//   - an upgrade (Call 4) is one ProrateNow swap of the plan item's price, to
//     a plan whose yearly price in the configured book is higher and that
//     offers every pack held, at quantity 1. Only a subscription on the
//     configured book upgrades in place: an earlier book (before
//     2026-11-14-v1) priced Teams and Business per member, so one of its
//     plan prices at quantity 1 is not the plan's price (#1033).
//
// A charge needs confirmation (the confirm page, with a local estimate) and a
// fresh sign-in proof. Renewal is one renewal operation and needs neither.
// While an operation is outstanding on the subscription, nothing new is
// started: it is finished first, and still outstanding refuses.

// The change refusals, each a billingCopy key.
var (
	errChangeOutstanding = billingRefusal{Key: "change.outstanding"}
	errChangeNone        = billingRefusal{Key: "change.none"}
	errChangeFailed      = billingRefusal{Key: "change.failed"}
	errChangeBook        = billingRefusal{Key: "change.book"}
)

// changeAsk is what a change form asks for: a pack at a quantity, or a plan.
type changeAsk struct {
	Pack      string
	Quantity  int64
	Plan      string
	Confirmed bool
}

// changeQuote is what the confirm page shows for a charge: the estimate in
// minor units of currency, or none (Known false) when the console does not
// hold the subscription's book.
type changeQuote struct {
	Currency string
	Estimate int64
	Known    bool
}

// changeReply is a change's answer: a flash (kind and text), or a quote for
// the confirm page. Done is the success marker (donePacks, doneUpgrade) the
// billing page is reached with after a raise or an upgrade the provider
// applied, "" for none; the flash is then the screen's fallback.
type changeReply struct {
	Kind, Text string
	Done       string
	Quote      *changeQuote
}

func changeFlash(kind, key string) changeReply {
	return changeReply{Kind: kind, Text: billingCopy[key]}
}

// newOpID is a fresh operation id; its idempotency key is op:<id>.
func newOpID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "op_" + hex.EncodeToString(b[:])
}

// prorateEstimate is Call 5's local quote: the yearly price of qty units
// times the days left until periodEnd (part of a day counts as a day, at
// most a year) over 365, rounded up. It is what the page says, never what is
// charged: the provider computes the charge.
func prorateEstimate(annualMinor, qty int64, now, periodEnd time.Time) int64 {
	left := periodEnd.Sub(now)
	if annualMinor <= 0 || qty <= 0 || left <= 0 {
		return 0
	}
	days := min(int64((left+24*time.Hour-1)/(24*time.Hour)), 365)
	total := annualMinor * qty * days
	return (total + 364) / 365
}

// changeText is the flash text for an error a change door returns: a
// refusal's copy, an outstanding operation, else change.failed (logged).
func changeText(sqid string, err error) string {
	var ref billingRefusal
	if errors.As(err, &ref) {
		if text, ok := billingCopy[ref.Key]; ok {
			return text
		}
	}
	if errors.Is(err, ErrOpOutstanding) {
		return billingCopy["change.outstanding"]
	}
	log.Printf("console: billing change %s: %v", sqid, err)
	return billingCopy["change.failed"]
}

// parseChangeForm reads a change form: pack and quantity (0 to the pack's
// maximum), or a paid catalog plan, never both.
func (s *Server) parseChangeForm(r *http.Request) (changeAsk, bool) {
	ask := changeAsk{Pack: r.PostFormValue("pack"), Plan: r.PostFormValue("plan"), Confirmed: confirmed(r)}
	cat := s.cfg.PlanCatalog
	switch {
	case ask.Pack != "" && ask.Plan == "":
		pk, ok := cat.Packs[ask.Pack]
		q, err := strconv.ParseInt(r.PostFormValue("quantity"), 10, 64)
		if !ok || err != nil || q < 0 || q > int64(pk.MaxQuantity) {
			return ask, false
		}
		ask.Quantity = q
		return ask, true
	case ask.Plan != "" && ask.Pack == "":
		p, ok := cat.Plans[ask.Plan]
		return ask, ok && p.Paid
	}
	return ask, false
}

// handleBillingChange is POST /a/{sqid}/billing/change: an owner's pack
// change or plan upgrade. Billing off answers 404, a member the owner gate's
// 404, no CSRF 403; a confirmed request then needs a fresh sign-in proof
// (Call 6), before the hold. An unconfirmed charge answers the confirm page;
// everything else goes back to the billing page with a flash.
func (s *Server) handleBillingChange(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.billingCSRFRefused(w, r)
		return
	}
	back := billingPagePath(acct.Sqid)
	ask, valid := s.parseChangeForm(r)
	if !s.billing.ready.Load() || !valid {
		s.setFlash(w, "err", billingCopy["change.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if ask.Confirmed && !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	reply, err := s.changeLocked(h, ctx, acct, ask, now)
	release()
	if err != nil {
		reply = changeReply{Kind: "err", Text: changeText(acct.Sqid, err)}
	}
	if reply.Quote != nil {
		s.renderChangeConfirm(w, r, addr, raw, acct, ask, *reply.Quote)
		return
	}
	s.setFlash(w, reply.Kind, reply.Text)
	if reply.Done != "" {
		back += "?done=" + reply.Done
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// billingCSRFRefused answers a billing POST whose CSRF token is missing or
// wrong: 403 with the copy map's refusal.
func (s *Server) billingCSRFRefused(w http.ResponseWriter, r *http.Request) {
	s.renderMessage(w, r, http.StatusForbidden, billingCopy["refused.title"], billingCopy["refused.csrf"])
}

// renderChangeConfirm is the confirm page for a charge: the estimate, and a
// form posting the same change with confirmed=1.
func (s *Server) renderChangeConfirm(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, ask changeAsk, q changeQuote) {
	line := billingCopy["change.no_estimate"]
	if q.Known {
		line = fmt.Sprintf(billingCopy["confirm.line"], plans.FormatMinor(q.Currency, q.Estimate))
	}
	fields := [][2]string{{"csrf", raw}}
	if ask.Plan != "" {
		fields = append(fields, [2]string{"plan", ask.Plan})
	} else {
		fields = append(fields, [2]string{"pack", ask.Pack}, [2]string{"quantity", strconv.FormatInt(ask.Quantity, 10)})
	}
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = billingCopy["confirm.title"]
	p.AppName = acct.Name
	p.ActiveNav = "billing"
	p.mobileParentSection("billing")
	p.Confirm = &ConfirmView{
		Title:     billingCopy["confirm.title"],
		Lines:     []string{line},
		Action:    billingPagePath(acct.Sqid) + "/change",
		Fields:    fields,
		Button:    billingCopy["confirm.button"],
		CancelURL: billingPagePath(acct.Sqid),
	}
	s.render(w, http.StatusOK, "confirm_action", p)
}

// changeRefusalsLocked are the refusals a change needs no provider request
// for: a retiring account, an open billing problem, a plan billing does not
// own.
func (s *Server) changeRefusalsLocked(h billingHold, acct *Account, now time.Time) error {
	_ = h
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return err
	} else if retiring {
		return errBillingRetiring
	}
	if err := s.refuseOnProblemLocked(h, acct); err != nil {
		return err
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		return err
	}
	if row != nil && (row.Source == PlanSourceOperator || row.Source == PlanSourceSponsored) {
		return errCheckoutOperator
	}
	return nil
}

// refuseOnProblemLocked refuses (notice.problem) while the account has an
// open billing problem: a local read, no provider request. It is for the
// flows that can prepare a charge or a quantity raise (change, upgrade, seat
// admission, Match seats, the invite confirm), never renewal. A request checks
// it before it starts and again after its own fresh reads (finishing an
// operation, the allowance or refresh), which can open a problem without
// failing (restore_after_renewal, an unrecognised read, a second
// subscription), and before preparing anything to send: a problem found by
// the request's own read stops it.
func (s *Server) refuseOnProblemLocked(h billingHold, acct *Account) error {
	_ = h
	problems, err := s.store.OpenBillingProblemReasons(acct.ID)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return errCheckoutProblem
	}
	return nil
}

// finishOutstandingLocked finishes the operation outstanding on the
// account's recorded subscription, if any: one left sending or unresolved
// gets finishOpLocked (a read, and at most one resend of its stored bytes); a
// pending one gets a refresh, which settles it if the provider has paid or
// dropped it. Still outstanding refuses (change.outstanding).
func (s *Server) finishOutstandingLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) error {
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil || b == nil || b.Subscription == "" {
		return err
	}
	op, err := s.store.OutstandingOp(b.Subscription)
	if err != nil || op == nil {
		return err
	}
	if op.State == opPending {
		_, _, err = s.refreshLocked(h, ctx, acct, now)
	} else {
		_, err = s.finishOpLocked(h, ctx, acct, op, now)
	}
	if err != nil {
		return err
	}
	if op, err = s.store.OutstandingOp(b.Subscription); err != nil {
		return err
	} else if op != nil {
		return errChangeOutstanding
	}
	return nil
}

// changeLocked is a change under the account's billing hold.
func (s *Server) changeLocked(h billingHold, ctx context.Context, acct *Account, ask changeAsk, now time.Time) (changeReply, error) {
	if err := s.changeRefusalsLocked(h, acct, now); err != nil {
		return changeReply{}, err
	}
	if err := s.finishOutstandingLocked(h, ctx, acct, now); err != nil {
		return changeReply{}, err
	}
	b, sub, purchase, err := s.allowanceLocked(h, ctx, acct, now)
	if err != nil {
		return changeReply{}, err
	}
	// The reads above can open a problem without failing: it stops the
	// request before anything is prepared.
	if err := s.refuseOnProblemLocked(h, acct); err != nil {
		return changeReply{}, err
	}
	if ask.Plan != "" {
		return s.upgradeLocked(h, ctx, acct, b, sub, purchase, ask, now)
	}
	return s.packChangeLocked(h, ctx, acct, b, sub, purchase, ask, now)
}

// packChangeLocked is a pack change on the fresh allowance read.
func (s *Server) packChangeLocked(h billingHold, ctx context.Context, acct *Account, b *billingAccount, sub *billing.Subscription, purchase billing.Purchase, ask changeAsk, now time.Time) (changeReply, error) {
	cat, prices := s.cfg.PlanCatalog, s.billing.cfg.Prices
	if !slices.Contains(cat.Plans[purchase.Plan].Packs, ask.Pack) {
		return changeReply{}, errChangeFailed
	}
	item, has := billing.FindItem(sub, prices, billing.KindPack, ask.Pack)
	current, target, paid := int64(0), ask.Quantity, int64(b.PaidPacks[ask.Pack])
	if has {
		current = item.Quantity
	}
	if target == current {
		return changeReply{}, errChangeNone
	}
	price := item.PriceID
	if !has {
		id, ok := prices.ID(billing.PriceRef{Book: purchase.Book, Kind: billing.KindPack, Name: ask.Pack, Currency: sub.Currency})
		if !ok {
			return changeReply{}, errChangeBook
		}
		price = id
	}
	// lineTo is the item change that sets the pack to q: the existing line,
	// or a new one of the pack's price.
	lineTo := func(it billing.Item, has bool, q int64) billing.ItemChange {
		switch {
		case has && q == 0:
			return billing.ItemChange{ItemID: it.ItemID, Delete: true}
		case has:
			return billing.ItemChange{ItemID: it.ItemID, Quantity: q}
		}
		return billing.ItemChange{PriceID: price, Quantity: q}
	}

	if target < current {
		out, _, err := s.sendChangeLocked(h, ctx, acct, sub, opPack, []billing.ItemChange{lineTo(item, has, target)},
			map[string]int64{price: target}, current, billing.ProrateNone, now)
		if err != nil {
			return changeReply{}, err
		}
		return s.settleChangeLocked(h, ctx, acct, out, now), nil
	}

	restoreTo, chargeTo := quantityPlan(current, target, paid)
	if restoreTo > 0 {
		// Invariant 4, on the provider time of the allowance read: the whole
		// request is refused inside the margin, before anything is written.
		pnow, err := s.providerNow(ctx)
		if err != nil {
			return changeReply{}, errNoProviderTimeRefusal
		}
		if sub.PeriodEnd.Sub(pnow) <= restoreMargin {
			return changeReply{}, errRestoreNearRenewal
		}
	}
	if chargeTo > 0 && !ask.Confirmed {
		q := changeQuote{Currency: sub.Currency}
		if annual, ok := s.configuredPrice(purchase.Book, billing.KindPack, ask.Pack, sub.Currency); ok {
			if pnow, err := s.providerNow(ctx); err == nil {
				q.Estimate, q.Known = prorateEstimate(annual, chargeTo-max(current, paid), pnow, sub.PeriodEnd), true
			}
		}
		return changeReply{Quote: &q}, nil
	}

	start := current
	if restoreTo > 0 {
		out, rsub, err := s.sendChangeLocked(h, ctx, acct, sub, opRestore, []billing.ItemChange{lineTo(item, has, restoreTo)},
			map[string]int64{price: restoreTo}, current, billing.ProrateNone, now)
		if err != nil {
			return changeReply{}, err
		}
		if chargeTo == 0 {
			return s.settleSuccessLocked(h, ctx, acct, out, now, packsDone()), nil
		}
		// The charge is computed only from a definite restore applied in the
		// same period, on the item its answer names.
		if out.State != opApplied || rsub == nil {
			return s.settleChangeLocked(h, ctx, acct, out, now), nil
		}
		if !rsub.PeriodEnd.Equal(sub.PeriodEnd) {
			s.settleChangeLocked(h, ctx, acct, out, now)
			return changeFlash("err", "change.retry"), nil
		}
		it, ok := itemOfPrice(rsub, price)
		if !ok {
			s.settleChangeLocked(h, ctx, acct, out, now)
			return changeFlash("err", "change.uncertain"), nil
		}
		item, has, start, sub = it, true, it.Quantity, rsub
		if err := s.refuseOnProblemLocked(h, acct); err != nil {
			s.settleChangeLocked(h, ctx, acct, out, now)
			return changeReply{}, err
		}
	}
	out, _, err := s.sendChangeLocked(h, ctx, acct, sub, opPack, []billing.ItemChange{lineTo(item, has, chargeTo)},
		map[string]int64{price: chargeTo}, start, billing.ProrateNow, now)
	if err != nil {
		return changeReply{}, err
	}
	return s.settleSuccessLocked(h, ctx, acct, out, now, packsDone()), nil
}

// upgradeLocked is a plan upgrade (Call 4) on the fresh allowance read: one
// ProrateNow swap of the plan item's price, at quantity 1, on a subscription
// under the configured book.
func (s *Server) upgradeLocked(h billingHold, ctx context.Context, acct *Account, b *billingAccount, sub *billing.Subscription, purchase billing.Purchase, ask changeAsk, now time.Time) (changeReply, error) {
	cat, prices, book := s.cfg.PlanCatalog, s.billing.cfg.Prices, s.billing.cfg.Book
	if ask.Plan == purchase.Plan {
		return changeReply{}, errChangeNone
	}
	if purchase.Book != book.Version {
		return changeReply{}, errChangeBook
	}
	// Higher in the configured book, and offering every pack held: on the
	// subscription now, or still paid for until renewal (a pack reduced to
	// 0 keeps its paid quantity on the refreshed row).
	held := maps.Clone(b.PaidPacks)
	if held == nil {
		held = map[string]int{}
	}
	for name, q := range purchase.Packs {
		held[name] = max(held[name], q)
	}
	floor, okFrom := lowestTotal(cat, book, purchase.Plan, sub.Currency)
	total, okTo := lowestTotal(cat, book, ask.Plan, sub.Currency)
	if !okFrom || !okTo || total <= floor || !offersAll(cat.Plans[ask.Plan], heldPacks(held)) {
		return changeReply{}, errChangeBook
	}
	// Priced from the subscription's own book, which is the configured one.
	price, ok := prices.ID(billing.PriceRef{Book: purchase.Book, Kind: billing.KindPlan, Name: ask.Plan, Currency: sub.Currency})
	if !ok {
		return changeReply{}, errChangeBook
	}
	item, ok := billing.FindItem(sub, prices, billing.KindPlan, purchase.Plan)
	if !ok {
		return changeReply{}, errAllowanceMismatch
	}
	const qty = 1
	if !ask.Confirmed {
		q := changeQuote{Currency: sub.Currency}
		newAnnual, okNew := s.configuredPrice(purchase.Book, billing.KindPlan, ask.Plan, sub.Currency)
		oldAnnual, okOld := s.configuredPrice(purchase.Book, billing.KindPlan, purchase.Plan, sub.Currency)
		if diff := newAnnual*qty - oldAnnual*item.Quantity; okNew && okOld && diff > 0 {
			if pnow, err := s.providerNow(ctx); err == nil {
				q.Estimate, q.Known = prorateEstimate(diff, 1, pnow, sub.PeriodEnd), true
			}
		}
		return changeReply{Quote: &q}, nil
	}
	out, _, err := s.sendChangeLocked(h, ctx, acct, sub, opPlan,
		[]billing.ItemChange{{ItemID: item.ItemID, PriceID: price, Quantity: qty}},
		map[string]int64{price: qty, item.PriceID: 0}, item.Quantity, billing.ProrateNow, now)
	if err != nil {
		return changeReply{}, err
	}
	return s.settleSuccessLocked(h, ctx, acct, out, now, changeReply{Kind: "ok", Done: doneUpgrade,
		Text: fmt.Sprintf(billingCopy["done.upgrade.flash"], s.planLabel(ask.Plan))}), nil
}

// configuredPrice is a yearly price from the configured book, known only when
// the subscription is on that book: the console holds no earlier book's
// amounts, so a quote for one has no estimate.
func (s *Server) configuredPrice(subscriptionBook, kind, name, currency string) (int64, bool) {
	book := s.billing.cfg.Book
	if subscriptionBook != book.Version {
		return 0, false
	}
	if kind == billing.KindPlan {
		return book.PlanPrice(name, currency)
	}
	return book.PackPrice(name, currency)
}

// itemOfPrice is the subscription's line of price.
func itemOfPrice(sub *billing.Subscription, price string) (billing.Item, bool) {
	for _, it := range sub.Items {
		if it.PriceID == price {
			return it, true
		}
	}
	return billing.Item{}, false
}

// sendChangeLocked prepares one subscription change, its proration
// timestamp the request's provider time captured once into the Prepared, and
// sends it through sendOpLocked. target is what a read must show (price to
// quantity, 0 for gone); start is the changed item's quantity in the read the
// change was computed from.
func (s *Server) sendChangeLocked(h billingHold, ctx context.Context, acct *Account, sub *billing.Subscription, kind string,
	items []billing.ItemChange, target map[string]int64, start int64, proration billing.Proration, now time.Time) (opOutcome, *billing.Subscription, error) {
	pnow, err := s.providerNow(ctx)
	if err != nil {
		return opOutcome{}, nil, errNoProviderTimeRefusal
	}
	id := newOpID()
	p, err := s.billing.cfg.Provider.PrepareChange(billing.ChangeRequest{Subscription: sub.ID, Items: items,
		Proration: proration, ProrationDate: pnow, IdempotencyKey: "op:" + id})
	if err != nil {
		return opOutcome{}, nil, err
	}
	op := billingOp{ID: id, AccountID: acct.ID, Subscription: sub.ID, Kind: kind, PeriodEnd: sub.PeriodEnd,
		Target: opTarget{Quantities: target}, Prepared: p, StartQuantity: knownStart(start)}
	return s.sendOpLocked(h, ctx, op, now)
}

// settleChangeLocked refreshes the subscription after the last send, so
// the page shows what the provider holds, and answers the outcome's flash. A
// failed refresh only defers that to the next read: the outcome is recorded.
func (s *Server) settleChangeLocked(h billingHold, ctx context.Context, acct *Account, out opOutcome, now time.Time) changeReply {
	reply, _ := s.settleRefreshLocked(h, ctx, acct, out, now)
	return reply
}

// settleSuccessLocked is settleChangeLocked for a raise or an upgrade:
// applied, with the refresh read, it answers done, the success screen's
// marker and fallback flash. Anything else (pending, declined, uncertain)
// keeps its flash. So does an applied change whose refresh failed or found
// no subscription: the page would show the plan as it was before, and the
// screen would name it.
func (s *Server) settleSuccessLocked(h billingHold, ctx context.Context, acct *Account, out opOutcome, now time.Time, done changeReply) changeReply {
	reply, refreshed := s.settleRefreshLocked(h, ctx, acct, out, now)
	if out.State == opApplied && refreshed {
		return done
	}
	return reply
}

// settleRefreshLocked is the refresh and outcome flash both settle
// helpers share, and whether the refresh read the subscription: no error
// and a subscription read. A provider with no subscription is no error
// (refreshLocked records it as a problem and returns no read), and it
// confirms nothing.
func (s *Server) settleRefreshLocked(h billingHold, ctx context.Context, acct *Account, out opOutcome, now time.Time) (changeReply, bool) {
	_, sub, err := s.refreshLocked(h, ctx, acct, now)
	if err != nil {
		log.Printf("console: billing change %s: refresh after the change: %v", acct.Sqid, err)
	}
	kind, key := outcomeCopy(out)
	return changeFlash(kind, key), err == nil && sub != nil
}

// packsDone is the answer to a pack raise the provider applied: the packs
// success screen, with its flash as the fallback.
func packsDone() changeReply {
	return changeReply{Kind: "ok", Text: billingCopy["done.packs.flash"], Done: donePacks}
}

// ---- renewal --------------------------------------------------------------

// handleBillingRenewal is POST /a/{sqid}/billing/renewal with
// renewal=stop|resume: an owner stops or resumes renewal. No sign-in proof:
// it charges nothing (Call 6). Billing off answers 404, a member 404, no CSRF
// 403.
func (s *Server) handleBillingRenewal(w http.ResponseWriter, r *http.Request) {
	_, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.billingCSRFRefused(w, r)
		return
	}
	back := billingPagePath(acct.Sqid)
	v := r.PostFormValue("renewal")
	if !s.billing.ready.Load() || (v != "stop" && v != "resume") {
		s.setFlash(w, "err", billingCopy["change.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	reply, err := s.renewalLocked(h, ctx, acct, v == "resume", now)
	release()
	if err != nil {
		reply = changeReply{Kind: "err", Text: changeText(acct.Sqid, err)}
	}
	s.setFlash(w, reply.Kind, reply.Text)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// renewalText is the flash for renewal set as asked.
func renewalText(renew bool, periodEnd time.Time) changeReply {
	if renew {
		return changeFlash("ok", "renewal.resumed")
	}
	return changeReply{Kind: "ok", Text: fmt.Sprintf(billingCopy["renewal.stopped"], billingDate(periodEnd))}
}

// renewalLocked is stopping (renew false) or resuming renewal under the
// hold: refused while retiring; an outstanding operation is finished first;
// then a refresh, and one renewal operation unless the subscription is
// already as asked; then the subscription is refreshed again. An open billing
// problem never refuses it: renewal prepares no charge or quantity raise
// (refuseOnProblemLocked is only for flows that can).
func (s *Server) renewalLocked(h billingHold, ctx context.Context, acct *Account, renew bool, now time.Time) (changeReply, error) {
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return changeReply{}, err
	} else if retiring {
		return changeReply{}, errBillingRetiring
	}
	if err := s.finishOutstandingLocked(h, ctx, acct, now); err != nil {
		return changeReply{}, err
	}
	_, sub, err := s.refreshLocked(h, ctx, acct, now)
	if err != nil {
		return changeReply{}, err
	}
	if sub == nil || !sub.Live {
		return changeReply{}, errChangeFailed
	}
	if sub.CancelAtPeriodEnd == !renew {
		return renewalText(renew, sub.PeriodEnd), nil
	}
	id := newOpID()
	p, err := s.billing.cfg.Provider.PrepareRenewal(sub.ID, renew, "op:"+id)
	if err != nil {
		return changeReply{}, err
	}
	op := billingOp{ID: id, AccountID: acct.ID, Subscription: sub.ID, Kind: opRenewal, PeriodEnd: sub.PeriodEnd,
		Target: opTarget{Renewal: true, CancelAtPeriodEnd: !renew}, Prepared: p}
	out, _, err := s.sendOpLocked(h, ctx, op, now)
	if err != nil {
		return changeReply{}, err
	}
	reply := s.settleChangeLocked(h, ctx, acct, out, now)
	switch out.State {
	case opApplied:
		return renewalText(renew, sub.PeriodEnd), nil
	case opFailed:
		return changeFlash("err", "change.failed"), nil
	}
	return reply, nil
}
