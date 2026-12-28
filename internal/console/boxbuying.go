package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

// Buying box places (managed box billing, rules 4 to 9).
//
// An owner pays for a number of boxes of a size, by the month. The first
// purchase goes through a Checkout session. More are charged at once on the
// same subscription, and count only when that charge succeeds. Every purchase
// asks the provider what the account already has, sessions before
// subscriptions, so that nothing is sold twice after a lost webhook, a crash
// or a restored database.

// The refusals, each a billingCopy key.
var (
	errBoxesOff         = billingRefusal{Key: "boxes.off"}
	errBoxesNotAllowed  = billingRefusal{Key: "boxes.not_allowed"}
	errBoxesPlan        = billingRefusal{Key: "boxes.plan"}
	errBoxesLimit       = billingRefusal{Key: "boxes.limit"}
	errBoxesOpen        = billingRefusal{Key: "boxes.checkout_open"}
	errBoxesUnread      = billingRefusal{Key: "boxes.unread"}
	errBoxesUnpaid      = billingRefusal{Key: "boxes.payment_due"}
	errBoxesOutstanding = billingRefusal{Key: "boxes.outstanding"}
	errBoxesEnding      = billingRefusal{Key: "boxes.ending"}
	errBoxesFewer       = billingRefusal{Key: "boxes.fewer"}
	errBoxesSame        = billingRefusal{Key: "boxes.same"}
	errBoxesChanged     = billingRefusal{Key: "boxes.changed"}
	errBoxesNone        = billingRefusal{Key: "boxes.none"}
)

// boxBook is what a box checkout has where a plan's has its price book.
const boxBook = "boxes"

// boxAsk is a purchase: Places is the new number of boxes of Size. From and
// Until are what the owner was looking at when they confirmed the charge: the
// number they had, and when the paid month ends (Unix seconds). The amount
// they were shown holds only while both do.
type boxAsk struct {
	Size         string
	Places, From int
	Until        int64
	Confirmed    bool
}

// boxReply is the answer: a payment page to go to, or a change's reply.
type boxReply struct {
	URL    string
	Change changeReply
}

// accountLimit is how many boxes one account may have.
func (snap managedConfigSnapshot) accountLimit() int {
	if snap.Config.AccountLimit > 0 {
		return snap.Config.AccountLimit
	}
	return snap.Config.Ceiling
}

// offersSize is whether some region can launch the size.
func (snap managedConfigSnapshot) offersSize(size string) bool {
	for _, r := range snap.Config.Regions {
		if r.Sizes[size] != "" {
			return true
		}
	}
	return false
}

// boxSaleRefusal is why the account can't buy a box of size now, nil when it
// can: we don't sell a place that can't be used. It makes no provider
// request.
func (s *Server) boxSaleRefusal(acct *Account, b *billingAccount, snap managedConfigSnapshot, size string) error {
	cfg := s.billing.cfg
	switch {
	case cfg.Boxes == nil || !cfg.Boxes.Sell || !s.billing.boxesReady.Load(),
		s.cfg.HostClaim || s.cfg.ManagedCompute == nil || s.cfg.ManagedStorage == nil,
		!snap.Config.Enabled || !snap.offersSize(size) || len(cfg.Boxes.Sizes[size]) == 0:
		return errBoxesOff
	case !snap.allowsAccount(acct.Sqid):
		return errBoxesNotAllowed
	}
	return s.boxPlanRefusal(acct, b)
}

// boxPlanRefusal is whether the account has the plan boxes need: one it has
// paid for, which includes fleets. Buying a place and creating a box both ask
// it, each after reading every subscription at the provider.
func (s *Server) boxPlanRefusal(acct *Account, b *billingAccount) error {
	if b == nil || b.Customer == "" || b.Subscription == "" || b.State != billing.StatePaid {
		return errBoxesPlan
	}
	err := s.checkFleets(acct)
	if isPlanCap(err) {
		return errBoxesPlan
	}
	return err
}

// boxLimitRefusal is whether the account's places, with size at places, stay
// within its own limit. What other accounts pay for isn't counted: an operator
// lets accounts in one by one and sets the deployment's total to cover them,
// and that total is enforced when a box is created.
func boxLimitRefusal(snap managedConfigSnapshot, have map[string]int, size string, places int) error {
	total := places
	for name, n := range have {
		if name != size {
			total += n
		}
	}
	if total > snap.accountLimit() {
		return errBoxesLimit
	}
	return nil
}

// readBoxesLocked asks the provider for every live subscription of the
// account's customer and syncs each, and the plan's and the boxes' on record
// if they aren't among them, so a missed end is seen here. It answers what
// the account pays for its boxes on: the row as it now stands and the read
// that made it, or nil for none. Anything it can't read or believe is an
// error, never "none" and never what was stored before. read is every
// subscription read, by ID.
func (s *Server) readBoxesLocked(h billingHold, ctx context.Context, acct *Account, b *billingAccount, now time.Time) (box *boxBilling, sub *billing.Subscription, read map[string]*billing.Subscription, err error) {
	ids, err := s.billing.cfg.Provider.LiveSubscriptions(ctx, b.Customer)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("billing: listing the subscriptions of %s: %w", acct.Sqid, err)
	}
	read = map[string]*billing.Subscription{}
	for _, id := range ids {
		sub, _, err := s.syncSubscriptionReadLocked(h, ctx, acct, id, now)
		if err != nil {
			return nil, nil, nil, err
		}
		if sub == nil {
			return nil, nil, nil, fmt.Errorf("billing: subscription %s was listed and can't be read", id)
		}
		read[id] = sub
	}
	if b.Subscription != "" && liveState(b.State) && read[b.Subscription] == nil {
		if read[b.Subscription], _, err = s.syncSubscriptionReadLocked(h, ctx, acct, b.Subscription, now); err != nil {
			return nil, nil, nil, err
		}
	}
	box, err = s.store.BoxBilling(ctx, acct.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	if box == nil {
		return nil, nil, read, nil
	}
	sub = read[box.Subscription]
	if sub == nil && box.Live {
		// The list no longer has it: record its end.
		if err := s.syncSubscriptionLocked(h, ctx, acct, box.Subscription, now); err != nil {
			return nil, nil, nil, err
		}
	}
	if sub == nil || !sub.Live {
		return nil, nil, read, nil
	}
	// Such a read saves nothing, so the row is from before it.
	if p := identityProblem(sub, acct.Sqid, s.billing.cfg.LiveMode); p != nil {
		return nil, nil, nil, fmt.Errorf("billing: box subscription %s: %s", sub.ID, p.Detail)
	}
	return box, sub, read, nil
}

// buyBoxesLocked is a purchase under the account's billing hold.
func (s *Server) buyBoxesLocked(h billingHold, ctx context.Context, acct *Account, snap managedConfigSnapshot, ask boxAsk, now time.Time) (boxReply, error) {
	if err := s.changeRefusalsLocked(h, acct, now); err != nil {
		return boxReply{}, err
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return boxReply{}, err
	}
	if err := s.boxSaleRefusal(acct, b, snap, ask.Size); err != nil {
		return boxReply{}, err
	}
	if err := boxLimitRefusal(snap, nil, ask.Size, ask.Places); err != nil {
		return boxReply{}, err
	}

	// Sessions first, then subscriptions: one that completes in between is
	// seen as a subscription.
	if err := s.closeBoxCheckoutLocked(h, ctx, acct, now); err != nil {
		return boxReply{}, err
	}
	if err := s.refuseOpenBoxSessionLocked(h, ctx, b.Customer); err != nil {
		return boxReply{}, err
	}
	if err := s.finishBoxStopLocked(h, ctx, acct, now); err != nil {
		return boxReply{}, err
	}
	box, sub, _, err := s.readBoxesLocked(h, ctx, acct, b, now)
	if err != nil {
		log.Printf("console: billing boxes %s: %v", acct.Sqid, err)
		return boxReply{}, errBoxesUnread
	}
	if err := s.refuseOnProblemLocked(h, acct); err != nil {
		return boxReply{}, err
	}
	// On any subscription, one that has ended too: its charge isn't settled.
	if err := s.refuseBoxOpsLocked(h, ctx, acct); err != nil {
		return boxReply{}, err
	}
	// The reads above can end the plan.
	if b, err = s.store.BillingAccount(acct.ID); err != nil {
		return boxReply{}, err
	}
	if err := s.boxSaleRefusal(acct, b, snap, ask.Size); err != nil {
		return boxReply{}, err
	}
	if sub != nil {
		if err := boxLimitRefusal(snap, box.Places, ask.Size, ask.Places); err != nil {
			return boxReply{}, err
		}
		reply, err := s.raiseBoxesLocked(h, ctx, acct, box, sub, ask, now)
		return boxReply{Change: reply}, err
	}
	if ask.Places < 1 {
		return boxReply{}, errBoxesSame
	}
	want := checkoutIntent{ID: newIntentID(), AccountID: acct.ID, Role: billing.RoleBoxes, Book: boxBook, Currency: b.Currency,
		Packs: map[string]int{ask.Size: ask.Places}}
	if err := s.createSessionLocked(h, ctx, acct, &want, now); err != nil {
		return boxReply{}, err
	}
	switch {
	case want.State == intentOpen && want.URL != "":
		return boxReply{URL: want.URL}, nil
	case want.State == intentCreating:
		return boxReply{}, errCheckoutUncertain
	}
	return boxReply{}, errCheckoutFailed
}

// closeBoxCheckoutLocked closes the account's own box checkout, if one isn't
// history yet. An address is only ever answered for a checkout made after the
// plan was read, so an earlier one is never handed back, whatever it was for.
// Nothing is left open or unclear when it answers no error; one that was paid
// first shows in the subscriptions read next.
func (s *Server) closeBoxCheckoutLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) error {
	prior, err := s.store.CheckoutIntentOf(acct.ID, billing.RoleBoxes)
	if err != nil || prior == nil || intentTerminal(prior) {
		return err
	}
	if err := s.observeIntentLocked(h, ctx, acct, prior, now); err != nil {
		return err
	}
	if err := s.replaceIntentLocked(h, ctx, acct, prior, now); err != nil {
		return err
	}
	if !intentTerminal(prior) {
		return errCheckoutUncertain
	}
	return nil
}

// refuseOpenBoxSessionLocked refuses while the customer has an open box
// checkout the console has no record of, as after a restored database. It
// can still be paid, until it expires within checkoutLifetime. Other open
// sessions, for a card or a domain, have no role and don't matter.
func (s *Server) refuseOpenBoxSessionLocked(h billingHold, ctx context.Context, customer string) error {
	_ = h
	pnow, err := s.providerNow(ctx)
	if err != nil {
		return errNoProviderTimeRefusal
	}
	// A minute more than a session lives.
	list, err := s.billing.cfg.Provider.CustomerCheckouts(ctx, customer, pnow.Add(-checkoutLifetime-time.Minute))
	if err != nil {
		log.Printf("console: billing boxes: listing the sessions of %s: %v", customer, err)
		return errBoxesUnread
	}
	for _, info := range list {
		if info.Role == billing.RoleBoxes && info.State == billing.CheckoutOpen {
			return errBoxesOpen
		}
	}
	return nil
}

// raiseBoxesLocked buys more places on the subscription just read.
func (s *Server) raiseBoxesLocked(h billingHold, ctx context.Context, acct *Account, box *boxBilling, sub *billing.Subscription, ask boxAsk, now time.Time) (changeReply, error) {
	current := box.Places[ask.Size]
	switch {
	case sub.PendingUpdate || (sub.Collecting && sub.PeriodPaid):
		return changeReply{}, errBoxesOutstanding
	case !sub.PeriodPaid:
		return changeReply{}, errBoxesUnpaid
	case sub.CancelAtPeriodEnd:
		return changeReply{}, errBoxesEnding
	case ask.Places == current:
		return changeReply{}, errBoxesSame
	case ask.Places < current:
		return changeReply{}, errBoxesFewer
	case ask.Confirmed && (ask.From != current || ask.Until != sub.PeriodEnd.Unix()):
		return changeReply{}, errBoxesChanged
	}
	prices := s.billing.cfg.Boxes
	price := prices.Sizes[ask.Size][sub.Currency]
	item, has := billing.BoxItem(sub, prices, ask.Size)
	if !ask.Confirmed {
		q := changeQuote{Currency: sub.Currency}
		if pnow, err := s.providerNow(ctx); err == nil && (!has || item.PriceID == price.Price) {
			q.Estimate, q.Known = prorateMonthly(price.Amount, int64(ask.Places-current), pnow, sub.PeriodStart, sub.PeriodEnd), true
		}
		return changeReply{Quote: &q}, nil
	}
	change := billing.ItemChange{PriceID: price.Price, Quantity: int64(ask.Places)}
	if has {
		change = billing.ItemChange{ItemID: item.ItemID, Quantity: int64(ask.Places)}
		price.Price = item.PriceID
	}
	out, _, err := s.sendChangeLocked(h, ctx, acct, sub, opBoxes, []billing.ItemChange{change},
		map[string]int64{price.Price: int64(ask.Places)}, int64(current), billing.ProrateNow, now)
	if err != nil {
		return changeReply{}, err
	}
	if err := s.syncSubscriptionLocked(h, ctx, acct, sub.ID, now); err != nil {
		log.Printf("console: billing boxes %s: reading after the change: %v", acct.Sqid, err)
	}
	if out.State == opApplied {
		return changeFlash("ok", "boxes.done"), nil
	}
	kind, key := outcomeCopy(out)
	return changeFlash(kind, key), nil
}

// finishBoxStopLocked sends a stop that got no answer again, before the
// subscription is read: it is free, and the read must show it. A charge is
// never sent again (finishOpLocked).
func (s *Server) finishBoxStopLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) error {
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil || box == nil {
		return err
	}
	op, err := s.store.OutstandingOp(box.Subscription)
	if err != nil || op == nil || op.Kind != opRenewal || op.State == opPending {
		return err
	}
	_, err = s.finishOpLocked(h, ctx, acct, op, now)
	return err
}

// refuseBoxOpsLocked refuses while a change to the account's boxes isn't
// settled. The reads before it settled what the provider shows.
func (s *Server) refuseBoxOpsLocked(h billingHold, ctx context.Context, acct *Account) error {
	_ = h
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil {
		return err
	}
	ops, err := s.store.OutstandingOpsForAccount(acct.ID)
	if err != nil {
		return err
	}
	for _, op := range ops {
		if op.Kind == opBoxes || box != nil && op.Subscription == box.Subscription {
			return errBoxesOutstanding
		}
	}
	return nil
}

// stopBoxesLocked ends the box subscription when the paid month does. It
// charges nothing, so it is allowed while nothing can be bought: with sales
// off, the plan ended, or a billing problem open.
func (s *Server) stopBoxesLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (changeReply, error) {
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return changeReply{}, err
	} else if retiring {
		return changeReply{}, errBillingRetiring
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return changeReply{}, err
	}
	if b == nil || b.Customer == "" {
		return changeReply{}, errBoxesNone
	}
	if err := s.finishBoxStopLocked(h, ctx, acct, now); err != nil {
		return changeReply{}, err
	}
	box, sub, _, err := s.readBoxesLocked(h, ctx, acct, b, now)
	if err != nil {
		log.Printf("console: billing boxes %s: %v", acct.Sqid, err)
		return changeReply{}, errBoxesUnread
	}
	if sub == nil {
		return changeReply{}, errBoxesNone
	}
	if sub.State == billing.StatePending {
		return changeReply{}, errBoxesOutstanding // the provider changes nothing before the first payment
	}
	stopped := changeReply{Kind: "ok", Text: fmt.Sprintf(billingCopy[monthKey("boxes.stopped", sub.PeriodPaid)], billingDate(sub.PeriodEnd))}
	if box.ended() { // the 7 days run already
		stopped = changeFlash("ok", "boxes.stopped_unpaid")
	}
	if sub.CancelAtPeriodEnd {
		return stopped, nil
	}
	if err := s.refuseBoxOpsLocked(h, ctx, acct); err != nil {
		return changeReply{}, err
	}
	id := newOpID()
	p, err := s.billing.cfg.Provider.PrepareRenewal(sub.ID, false, "op:"+id)
	if err != nil {
		return changeReply{}, err
	}
	out, _, err := s.sendOpLocked(h, ctx, billingOp{ID: id, AccountID: acct.ID, Subscription: sub.ID, Kind: opRenewal, PeriodEnd: sub.PeriodEnd,
		Target: opTarget{Renewal: true, CancelAtPeriodEnd: true}, Prepared: p}, now)
	if err != nil {
		return changeReply{}, err
	}
	if err := s.syncSubscriptionLocked(h, ctx, acct, sub.ID, now); err != nil {
		log.Printf("console: billing boxes %s: reading after the stop: %v", acct.Sqid, err)
	}
	switch out.State {
	case opApplied:
		return stopped, nil
	case opFailed:
		return changeFlash("err", "change.failed"), nil
	}
	kind, key := outcomeCopy(out)
	return changeFlash(kind, key), nil
}

// prorateMonthly is what qty more places at amount a month cost for the rest
// of the month, to the second and rounded up: what the page says, never what
// is charged. The provider computes the charge.
func prorateMonthly(amount, qty int64, now, start, end time.Time) int64 {
	whole, left := int64(end.Sub(start)/time.Second), int64(end.Sub(now)/time.Second)
	if amount <= 0 || qty <= 0 || whole <= 0 || left <= 0 {
		return 0
	}
	left = min(left, whole)
	return (amount*qty*left + whole - 1) / whole
}

// boxCheckoutItems is a box checkout's lines: each size at the price it is
// sold at today.
func (s *Server) boxCheckoutItems(ci *checkoutIntent) ([]billing.CheckoutItem, error) {
	var items []billing.CheckoutItem
	for _, size := range heldPacks(ci.Packs) {
		price, ok := s.billing.cfg.Boxes.Sizes[size][ci.Currency]
		if !ok {
			return nil, errCheckoutFailed
		}
		items = append(items, billing.CheckoutItem{PriceID: price.Price, Quantity: int64(ci.Packs[size])})
	}
	if len(items) == 0 {
		return nil, errCheckoutFailed
	}
	return items, nil
}

// ---- the doors ------------------------------------------------------------

var boxSizeAsked = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func parseBoxForm(r *http.Request) (boxAsk, bool) {
	ask := boxAsk{Size: r.PostFormValue("size"), Confirmed: confirmed(r)}
	n, err := strconv.Atoi(r.PostFormValue("places"))
	if err != nil || n < 0 || n > 1000 || !boxSizeAsked.MatchString(ask.Size) {
		return ask, false
	}
	ask.Places = n
	if ask.Confirmed {
		if ask.From, err = strconv.Atoi(r.PostFormValue("from")); err != nil {
			return ask, false
		}
		if ask.Until, err = strconv.ParseInt(r.PostFormValue("until"), 10, 64); err != nil {
			return ask, false
		}
	}
	return ask, true
}

// handleBillingBoxes is POST /a/{sqid}/billing/boxes: an owner buys places.
// The first purchase goes to the payment page, where a saved card may be one
// click away, and more answer the confirm page first. All of it needs a fresh
// sign-in, taken before the hold as for a pack.
func (s *Server) handleBillingBoxes(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.billingCSRFRefused(w, r)
		return
	}
	back := billingPagePath(acct.Sqid)
	fail := func(kind, text string) {
		s.setFlash(w, kind, text)
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	ask, valid := parseBoxForm(r)
	if !s.billing.ready.Load() || !valid {
		fail("err", billingCopy["change.failed"])
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	// Read under the hold, so an operator's change made during the wait for it
	// applies.
	var reply boxReply
	snap, err := s.managedSnapshot(r.Context())
	if err != nil {
		log.Printf("console: billing boxes %s: managed fleet settings: %v", acct.Sqid, err)
		err = errBoxesOff
	} else {
		reply, err = s.buyBoxesLocked(h, ctx, acct, snap, ask, now)
	}
	if err == nil && reply.Change.Quote != nil {
		var box *boxBilling
		if box, err = s.store.BoxBilling(ctx, acct.ID); err == nil && box != nil {
			ask.From, ask.Until = box.Places[ask.Size], box.PeriodEnd.Unix()
		}
	}
	release()
	switch {
	case err != nil:
		fail("err", boxText(acct.Sqid, err))
	case reply.URL != "":
		http.Redirect(w, r, reply.URL, http.StatusSeeOther)
	case reply.Change.Quote != nil:
		s.renderBoxConfirm(w, r, addr, raw, acct, ask, *reply.Change.Quote)
	default:
		fail(reply.Change.Kind, reply.Change.Text)
	}
}

// boxText is changeText, which also knows a fixed currency's refusal.
func boxText(sqid string, err error) string {
	if errors.Is(err, errCheckoutFailed) || errors.Is(err, errCheckoutUncertain) {
		return checkoutRefusalText(err)
	}
	return changeText(sqid, err)
}

func (s *Server) renderBoxConfirm(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, ask boxAsk, q changeQuote) {
	line := billingCopy["boxes.no_estimate"]
	if q.Known {
		line = fmt.Sprintf(billingCopy["boxes.confirm_line"], plans.FormatMinor(q.Currency, q.Estimate))
	}
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = billingCopy["confirm.title"]
	p.AppName = acct.Name
	p.ActiveNav = "billing"
	p.mobileParentSection("billing")
	p.Confirm = &ConfirmView{
		Title:  billingCopy["confirm.title"],
		Lines:  []string{fmt.Sprintf(billingCopy["boxes.confirm_what"], ask.Size, ask.From, ask.Places), line},
		Action: billingPagePath(acct.Sqid) + "/boxes",
		Fields: [][2]string{{"csrf", csrfToken(raw)}, {"size", ask.Size}, {"places", strconv.Itoa(ask.Places)}, {"from", strconv.Itoa(ask.From)}, {"until", strconv.FormatInt(ask.Until, 10)}},
		Button: billingCopy["confirm.button"], CancelURL: billingPagePath(acct.Sqid),
	}
	s.render(w, http.StatusOK, "confirm_action", p)
}

// handleBillingBoxesStop is POST /a/{sqid}/billing/boxes/stop.
func (s *Server) handleBillingBoxesStop(w http.ResponseWriter, r *http.Request) {
	_, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.billingCSRFRefused(w, r)
		return
	}
	reply := changeFlash("err", "change.failed")
	if s.billing.ready.Load() {
		h, release, err := s.holdBilling(acct)
		if err != nil {
			s.holdRefused(w, r, acct, err)
			return
		}
		reply, err = s.stopBoxesLocked(h, s.billingClock(r.Context()), acct, time.Now())
		release()
		if err != nil {
			reply = changeReply{Kind: "err", Text: boxText(acct.Sqid, err)}
		}
	}
	s.setFlash(w, reply.Kind, reply.Text)
	http.Redirect(w, r, billingPagePath(acct.Sqid), http.StatusSeeOther)
}
