package console

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/plans"
)

// ---- fixture -----------------------------------------------------------------

// newSeatsFixture is an ops fixture whose account is on a Community
// subscription with seats on its plan item, members people in the account
// (the owner included), synced, the owner signed in with no fresh sign-in
// proof, counters reset.
func newSeatsFixture(t *testing.T, members int, seats int64) *opsFixture {
	t.Helper()
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	o := &opsFixture{billingFixture: bf}
	o.wire()
	fillMembers(t, bf.consoleFixture, bf.acct.ID, members)
	bf.put(bf.teamSub("sub_1", "community", "active", seats))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.signInOwner(t)
	if err := o.st.ClearStepUp(o.csrf); err != nil {
		t.Fatal(err)
	}
	o.reset()
	return o
}

func communityPrice() string { return testPriceID("example-v1/community/usd") }

func (o *opsFixture) ownerAddr() string { return "owner" + o.acct.Sqid + "@example.com" }

// seatQty is the plan item's quantity at the provider.
func (o *opsFixture) seatQty(t *testing.T) int64 {
	t.Helper()
	for _, it := range o.sub("sub_1").Items {
		if it.PriceID == communityPrice() {
			return it.Quantity
		}
	}
	t.Fatal("no plan item")
	return 0
}

// setSeats moves the plan item at the provider (a change the console did not
// make) and syncs it, so the period's paid seats keep their highest.
func (o *opsFixture) setSeats(t *testing.T, q int64) {
	t.Helper()
	o.setQuantity("sub_1", communityPrice(), q)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.reset()
}

func (o *opsFixture) billingRow(t *testing.T) *billingAccount {
	t.Helper()
	b, err := o.st.BillingAccount(o.acct.ID)
	if err != nil || b == nil {
		t.Fatalf("billing row %+v: %v", b, err)
	}
	return b
}

func (o *opsFixture) members(t *testing.T) int { return memberCount(t, o.consoleFixture, o.acct.ID) }

type invitee struct {
	c          *http.Client
	csrf, addr string
}

// invitee signs addr in with a browser of its own.
func (o *opsFixture) invitee(t *testing.T, addr string) invitee {
	t.Helper()
	o.setUser(addr)
	c := newBrowser(t)
	signUp(t, o.consoleFixture, c, "code-"+addr)
	in := invitee{c: c, csrf: sessionToken(t, o.consoleFixture, c), addr: addr}
	o.setUser(o.ownerAddr())
	return in
}

// plainInvite is an invite with no seat authorisation.
func (o *opsFixture) plainInvite(t *testing.T, addr string) string {
	t.Helper()
	tok, err := o.st.CreateInvite(o.acct.ID, addr, o.ownerAddr(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// authorisedInvite is an invite carrying the owner's authorisation for a
// Community seat at the configured book's price.
func (o *opsFixture) authorisedInvite(t *testing.T, addr string) string {
	t.Helper()
	tok := o.plainInvite(t, addr)
	book := o.srv.billing.cfg.Book
	price, _ := book.PlanPrice("community", "usd")
	if err := o.st.SetInviteSeatAuthorisation(tok, seatAuthorisation{Plan: "community", Book: book.Version, Currency: "usd",
		PriceMinor: price, By: o.ownerAddr(), At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return tok
}

func (o *opsFixture) authorisation(t *testing.T, tok string) *seatAuthorisation {
	t.Helper()
	a, err := o.st.InviteSeatAuthorisation(tok)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// accept is in's Join button for tok, served by the current server.
func (o *opsFixture) accept(in invitee, tok string) billingReply {
	form := url.Values{"csrf": {in.csrf}}
	req := httptest.NewRequest(http.MethodPost, o.ts.URL+"/invite/"+url.PathEscape(tok), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range in.c.Jar.Cookies(u) {
		if ck.Name != flashCookie {
			req.AddCookie(ck)
		}
	}
	rr := httptest.NewRecorder()
	o.srv.ServeHTTP(rr, req)
	return billingReply{Status: rr.Code, Loc: rr.Header().Get("Location"), Body: rr.Body.String()}
}

func (o *opsFixture) wantJoined(t *testing.T, r billingReply) {
	t.Helper()
	if r.Status != http.StatusSeeOther || r.Loc != "/a/"+o.acct.Sqid+"/" {
		t.Fatalf("accept = %d %q, want joined\n%s", r.Status, r.Loc, r.Body)
	}
}

func wantAdmit(t *testing.T, r billingReply, key string) {
	t.Helper()
	if r.Status != http.StatusConflict || !strings.Contains(r.Body, html.EscapeString(billingCopy[key])) {
		t.Fatalf("accept = %d %q, want 409 with %s\n%s", r.Status, r.Loc, key, r.Body)
	}
}

func (o *opsFixture) teamPath(op string) string { return "/a/" + o.acct.Sqid + op }

func (o *opsFixture) removeMember(t *testing.T, addr string) billingReply {
	t.Helper()
	o.stepUp(t)
	return o.request(t, http.MethodPost, o.teamPath("/members/remove"), url.Values{"address": {addr}})
}

func (o *opsFixture) revoke(t *testing.T, tok string) billingReply {
	t.Helper()
	return o.request(t, http.MethodPost, o.teamPath("/invite/revoke"), url.Values{"token": {tok}})
}

func (o *opsFixture) pendingInvite(t *testing.T, tok string) bool {
	t.Helper()
	_, ok := o.st.PendingInviteAddress(tok, time.Now())
	return ok
}

func (o *opsFixture) seatsUnpaidOpen(t *testing.T) bool {
	t.Helper()
	for _, r := range o.openProblems(t) {
		if r == problemSeatsUnpaid {
			return true
		}
	}
	return false
}

// ---- invites ---------------------------------------------------------------------

func TestInviteRecordsSeatAuthorisation(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	to := "new@example.com"
	invite := func(confirmed bool) billingReply {
		form := url.Values{"address": {to}}
		if confirmed {
			form.Set("confirmed", "1")
		}
		return o.request(t, http.MethodPost, o.teamPath("/invite"), form)
	}

	// A new paid seat: the confirm page with the per-seat estimate, and no
	// invite yet. One read.
	r := invite(false)
	price, _ := o.srv.billing.cfg.Book.PlanPrice("community", "usd")
	if r.Status != http.StatusOK || !strings.Contains(r.Body, `name="confirmed" value="1"`) || !strings.Contains(r.Body, `value="`+to+`"`) {
		t.Fatalf("unconfirmed invite = %d %q\n%s", r.Status, r.Loc, r.Body)
	}
	want := prorateEstimate(price, 1, o.providerClock(), periodEnd)
	if est := fmt.Sprintf(billingCopy["seats.invite_line"], to, plans.FormatMinor("usd", want)); !strings.Contains(r.Body, html.EscapeString(est)) {
		t.Fatalf("the confirm page lacks the estimate %q\n%s", est, r.Body)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	if inv, _ := o.st.PendingInvites(o.acct.ID); len(inv) != 0 {
		t.Fatalf("an unconfirmed paid seat created an invite: %+v", inv)
	}

	// Confirmed without a fresh sign-in proof: no invite.
	if r := invite(true); r.Status == http.StatusSeeOther && r.Loc == o.teamPath("/team") {
		t.Fatalf("a confirmed invite went through without a fresh proof: %+v", r)
	}
	if inv, _ := o.st.PendingInvites(o.acct.ID); len(inv) != 0 {
		t.Fatalf("an invite without a fresh proof: %+v", inv)
	}

	// Confirmed with one: the invite and its authorisation.
	o.stepUp(t)
	if r := invite(true); r.Status != http.StatusSeeOther || r.Loc != o.teamPath("/team") {
		t.Fatalf("confirmed invite = %+v", r)
	}
	inv, _ := o.st.PendingInvites(o.acct.ID)
	if len(inv) != 1 || inv[0].Address != to {
		t.Fatalf("invites = %+v", inv)
	}
	a := o.authorisation(t, inv[0].Token)
	if a == nil || a.Plan != "community" || a.Book != o.srv.billing.cfg.Book.Version || a.Currency != "usd" || a.PriceMinor != price ||
		a.By != o.ownerAddr() || a.At.IsZero() || !a.ConsumedAt.IsZero() {
		t.Fatalf("authorisation = %+v", a)
	}

	// With a seat to spare (12 seats, 10 members, and that invite pending),
	// an invite needs no confirmation and carries no authorisation.
	o.setSeats(t, 12)
	r = o.request(t, http.MethodPost, o.teamPath("/invite"), url.Values{"address": {"spare@example.com"}})
	if r.Status != http.StatusSeeOther || r.Loc != o.teamPath("/team") {
		t.Fatalf("spare-seat invite = %+v", r)
	}
	inv, _ = o.st.PendingInvites(o.acct.ID)
	for _, i := range inv {
		if i.Address == "spare@example.com" && o.authorisation(t, i.Token) != nil {
			t.Fatal("a spare seat's invite carries an authorisation")
		}
	}
}

// ---- admission -------------------------------------------------------------------

func TestJoinChargesAuthorisedSeat(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	o.reset()
	o.wantJoined(t, o.accept(in, tok))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
	if o.members(t) != 11 || o.seatQty(t) != 11 {
		t.Fatalf("members %d seats %d, want 11 and 11", o.members(t), o.seatQty(t))
	}
	op := o.lastOp(t)
	if op.Kind != opSeat || op.State != opApplied || op.InviteToken != tok || op.AuthorisedBy != tok ||
		op.StartQuantity == nil || *op.StartQuantity != 10 || changeBodyOf(t, op.Prepared).Proration != billing.ProrateNow {
		t.Fatalf("op = %+v", op)
	}
	if a := o.authorisation(t, tok); a == nil || a.ConsumedAt.IsZero() {
		t.Fatalf("authorisation not consumed: %+v", a)
	}
	if b := o.billingRow(t); b.PaidSeats != 11 || b.Seats != 11 {
		t.Fatalf("billing row seats %d paid %d", b.Seats, b.PaidSeats)
	}
}

func TestJoinWaitsForPayment(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	o.fake.Lock()
	o.fake.FailPayment = 1
	o.fake.Unlock()
	wantAdmit(t, o.accept(in, tok), "seats.join_wait")
	if o.members(t) != 10 || !o.pendingInvite(t, tok) || o.lastOp(t).State != opPending {
		t.Fatalf("members %d invite pending %v op %+v", o.members(t), o.pendingInvite(t, tok), o.lastOp(t))
	}
	// Still waiting: the same answer, nothing sent.
	o.reset()
	wantAdmit(t, o.accept(in, tok), "seats.join_wait")
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	// Paid later: the next accept settles it and joins with no new charge.
	if err := o.fake.PayPending("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.reset()
	o.wantJoined(t, o.accept(in, tok))
	if c := o.counts(); c["Send"] != 0 || o.members(t) != 11 {
		t.Fatalf("after payment: counts %v members %d", c, o.members(t))
	}
	if a := o.authorisation(t, tok); a.ConsumedAt.IsZero() {
		t.Fatal("the paid seat did not consume its authorisation")
	}
}

func TestJoinNeedsConsentWithoutAuthorisation(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.plainInvite(t, in.addr)
	o.reset()
	wantAdmit(t, o.accept(in, tok), "seats.join_consent")
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	if o.members(t) != 10 || len(o.ops(t)) != 0 || !o.pendingInvite(t, tok) {
		t.Fatalf("members %d ops %d", o.members(t), len(o.ops(t)))
	}
}

func TestJoinNeedsConsentAfterPlanSwitch(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	// The account moves to Business after the invite was authorised.
	o.put(o.teamSub("sub_1", "business", "active", 10))
	if err := o.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.reset()
	wantAdmit(t, o.accept(in, tok), "seats.join_consent")
	if c := o.counts(); c["Send"] != 0 || o.members(t) != 10 {
		t.Fatalf("counts %v members %d", c, o.members(t))
	}
}

func TestConcurrentJoinsShareNoSeat(t *testing.T) {
	o := newSeatsFixture(t, 10, 11) // one paid seat to spare
	a, b := o.invitee(t, "a@example.com"), o.invitee(t, "b@example.com")
	ta, tb := o.plainInvite(t, a.addr), o.plainInvite(t, b.addr)
	o.reset()
	var wg sync.WaitGroup
	replies := make([]billingReply, 2)
	for i, p := range []struct {
		in  invitee
		tok string
	}{{a, ta}, {b, tb}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies[i] = o.accept(p.in, p.tok)
		}()
	}
	wg.Wait()
	joined, consent := 0, 0
	for _, r := range replies {
		switch {
		case r.Status == http.StatusSeeOther:
			joined++
		case r.Status == http.StatusConflict && strings.Contains(r.Body, html.EscapeString(billingCopy["seats.join_consent"])):
			consent++
		}
	}
	if joined != 1 || consent != 1 || o.members(t) != 11 || o.counts()["Send"] != 0 {
		t.Fatalf("joined %d consent %d members %d counts %v", joined, consent, o.members(t), o.counts())
	}
}

// failJoins makes every membership insert fail until the returned func
// drops the trigger.
func (o *opsFixture) failJoins(t *testing.T) func() {
	t.Helper()
	if _, err := o.st.db.Exec(`CREATE TRIGGER fail_join BEFORE INSERT ON memberships BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := o.st.db.Exec(`DROP TRIGGER fail_join`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppliedInviteChargeIsACreditNotAPass(t *testing.T) { appliedChargeIsACredit(t, nil) }

// appliedChargeIsACredit: A's charge applies on the definite path, then A's
// membership write fails; B joins on that seat with no write (at provider
// time beforeB, when set); A's retry needs consent. One Send in all.
func appliedChargeIsACredit(t *testing.T, beforeB func(o *opsFixture)) {
	o := newSeatsFixture(t, 10, 10)
	a, b := o.invitee(t, "a@example.com"), o.invitee(t, "b@example.com")
	ta, tb := o.authorisedInvite(t, a.addr), o.plainInvite(t, b.addr)
	o.reset()
	restore := o.failJoins(t)
	wantAdmit(t, o.accept(a, ta), "seats.join_uncertain")
	restore()
	if o.members(t) != 10 || o.seatQty(t) != 11 || o.lastOp(t).State != opApplied {
		t.Fatalf("after A: members %d seats %d op %+v", o.members(t), o.seatQty(t), o.lastOp(t))
	}
	if au := o.authorisation(t, ta); au.ConsumedAt.IsZero() {
		t.Fatal("A's applied charge did not consume its authorisation")
	}
	if beforeB != nil {
		beforeB(o)
	}
	o.wantJoined(t, o.accept(b, tb))
	wantAdmit(t, o.accept(a, ta), "seats.join_consent")
	if o.members(t) != 11 || o.billingRow(t).PaidSeats != 11 || o.seatQty(t) != 11 {
		t.Fatalf("members %d paid %d seats %d", o.members(t), o.billingRow(t).PaidSeats, o.seatQty(t))
	}
	if n := o.counts()["Send"]; n != 1 {
		t.Fatalf("Send = %d in total, want 1", n)
	}
}

func TestJoinUsesPresentPaidSeatInsideMargin(t *testing.T) {
	appliedChargeIsACredit(t, func(o *opsFixture) {
		// B accepts a day before the renewal, in provider time.
		o.fake.SetProviderClock(periodEnd.Add(-24 * time.Hour))
	})
}

func TestJoinNeverReduces(t *testing.T) {
	o := newSeatsFixture(t, 10, 13)
	in := o.invitee(t, "kim@example.com")
	tok := o.plainInvite(t, in.addr)
	o.reset()
	before := o.fake.Writes()
	o.wantJoined(t, o.accept(in, tok))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	if o.fake.Writes() != before || o.seatQty(t) != 13 || o.members(t) != 11 {
		t.Fatalf("writes %d->%d seats %d members %d", before, o.fake.Writes(), o.seatQty(t), o.members(t))
	}
	b := o.billingRow(t)
	if b.SeatDriftAt.IsZero() || b.SeatDriftMembers != 11 {
		t.Fatalf("drift not recorded: %+v", b)
	}
	page := o.request(t, http.MethodGet, o.billingBase(), nil)
	if notice := fmt.Sprintf(billingCopy["notice.seat_drift"], 13, 11); !strings.Contains(page.Body, html.EscapeString(notice)) {
		t.Fatalf("the page does not show the drift %q", notice)
	}
}

func TestConsumptionIsAtomicWithApplied(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	tok := o.authorisedInvite(t, "kim@example.com")
	op := billingOp{ID: "op_seat", AccountID: o.acct.ID, Subscription: "sub_1", Kind: opSeat, PeriodEnd: periodEnd,
		Target: opTarget{Quantities: map[string]int64{communityPrice(): 11}}, Prepared: billing.Prepared{Key: "op:op_seat"},
		InviteToken: tok, AuthorisedBy: tok, StartQuantity: knownStart(10), CreatedAt: billingNow}
	o.unresolved(t, op)
	// The consumption fails: the operation is not applied either.
	if _, err := o.st.db.Exec(`CREATE TRIGGER fail_consume BEFORE UPDATE OF seat_consumed_at ON invites BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := o.st.MarkOpApplied("op_seat", periodEnd, billingNow); err == nil {
		t.Fatal("applied without consuming the authorisation")
	}
	if got := o.op(t, "op_seat"); got.State != opUnresolved {
		t.Fatalf("op = %+v, want unresolved", got)
	}
	if a := o.authorisation(t, tok); !a.ConsumedAt.IsZero() {
		t.Fatal("consumed without applying")
	}
	if _, err := o.st.db.Exec(`DROP TRIGGER fail_consume`); err != nil {
		t.Fatal(err)
	}
	if err := o.st.MarkOpApplied("op_seat", periodEnd, billingNow); err != nil {
		t.Fatal(err)
	}
	if got, a := o.op(t, "op_seat"), o.authorisation(t, tok); got.State != opApplied || !a.ConsumedAt.Equal(time.Unix(billingNow.Unix(), 0)) {
		t.Fatalf("op %+v authorisation %+v", got, a)
	}
	// Single use: a second application consumes nothing more and an
	// authorisation is never renewed in place.
	if err := o.st.SetInviteSeatAuthorisation(tok, seatAuthorisation{Plan: "community", Book: "example-v1", Currency: "usd", PriceMinor: 1}); err == nil {
		t.Fatal("a consumed authorisation was replaced")
	}
}

// unresolvedSeat is A's authorised accept whose charge never reaches the
// provider (every handler retry lost): the op is left unresolved.
func (o *opsFixture) unresolvedSeat(t *testing.T, in invitee) string {
	t.Helper()
	tok := o.authorisedInvite(t, in.addr)
	o.fake.Lock()
	o.fake.FailBeforeDelivery = handlerRetries + 1
	o.fake.Unlock()
	wantAdmit(t, o.accept(in, tok), "seats.join_uncertain")
	if op := o.lastOp(t); op.State != opUnresolved || op.InviteToken != tok {
		t.Fatalf("op = %+v, want this invite's unresolved seat", op)
	}
	return tok
}

func TestRevokeRefusedWhileUnresolved(t *testing.T) {
	wantRevokeWait := func(t *testing.T, o *opsFixture, tok string) {
		t.Helper()
		r := o.revoke(t, tok)
		if r.Status != http.StatusSeeOther || r.Flash != "err" || r.FlashMsg != billingCopy["seats.revoke_wait"] || !o.pendingInvite(t, tok) {
			t.Fatalf("revoke = %+v pending %v", r, o.pendingInvite(t, tok))
		}
	}
	t.Run("unresolved", func(t *testing.T) {
		o := newSeatsFixture(t, 10, 10)
		tok := o.unresolvedSeat(t, o.invitee(t, "kim@example.com"))
		wantRevokeWait(t, o, tok)
	})
	t.Run("pending", func(t *testing.T) {
		o := newSeatsFixture(t, 10, 10)
		in := o.invitee(t, "kim@example.com")
		tok := o.authorisedInvite(t, in.addr)
		o.fake.Lock()
		o.fake.FailPayment = 1
		o.fake.Unlock()
		wantAdmit(t, o.accept(in, tok), "seats.join_wait")
		wantRevokeWait(t, o, tok)
	})
	t.Run("sending", func(t *testing.T) {
		o := newSeatsFixture(t, 10, 10)
		tok := o.authorisedInvite(t, "kim@example.com")
		if err := o.st.BeginBillingOp(billingOp{ID: "op_s", AccountID: o.acct.ID, Subscription: "sub_1", Kind: opSeat, PeriodEnd: periodEnd,
			Target: opTarget{Quantities: map[string]int64{communityPrice(): 11}}, Prepared: billing.Prepared{Key: "op:op_s"},
			InviteToken: tok, AuthorisedBy: tok, StartQuantity: knownStart(10), CreatedAt: billingNow}); err != nil {
			t.Fatal(err)
		}
		wantRevokeWait(t, o, tok)
	})
	t.Run("settled", func(t *testing.T) {
		o := newSeatsFixture(t, 10, 10)
		in := o.invitee(t, "kim@example.com")
		tok := o.authorisedInvite(t, in.addr)
		o.fake.Lock()
		o.fake.DeclineHard = 1
		o.fake.Unlock()
		wantAdmit(t, o.accept(in, tok), "seats.join_wait")
		if r := o.revoke(t, tok); r.Flash != "ok" || o.pendingInvite(t, tok) {
			t.Fatalf("a declined seat's invite was not revoked: %+v", r)
		}
	})
}

func TestConfirmNeverSendsForAGoneInvite(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	tok := o.unresolvedSeat(t, o.invitee(t, "kim@example.com"))
	opID := o.lastOp(t).ID
	// The invite expires.
	if _, err := o.st.db.Exec(`UPDATE invites SET expires_at = 1 WHERE token = ?`, tok); err != nil {
		t.Fatal(err)
	}
	o.reset()
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	other := o.invitee(t, "lee@example.com")
	wantAdmit(t, o.accept(other, o.authorisedInvite(t, other.addr)), "seats.join_busy")
	if c := o.counts(); c["Send"] != 0 {
		t.Fatalf("a gone invite's request was sent: %v", c)
	}
	if op := o.op(t, opID); op.State != opUnresolved {
		t.Fatalf("op = %+v, want still unresolved", op)
	}
	// A positive read still settles it.
	o.setQuantity("sub_1", communityPrice(), 11)
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	if op := o.op(t, opID); op.State != opApplied {
		t.Fatalf("op = %+v, want applied by the read", op)
	}
	if c := o.counts(); c["Send"] != 0 {
		t.Fatalf("counts = %v", c)
	}
}

func TestJoinUnresolvedFinishedOnRetry(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.unresolvedSeat(t, in)
	o.reset()
	o.wantJoined(t, o.accept(in, tok))
	// F (one read, one resend of the stored bytes), then the allowance read:
	// the seat is now there, so the join writes nothing more.
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
	if o.members(t) != 11 || o.seatQty(t) != 11 || o.lastOp(t).State != opApplied || len(o.ops(t)) != 1 {
		t.Fatalf("members %d seats %d ops %+v", o.members(t), o.seatQty(t), o.ops(t))
	}
}

func TestJoinFailBeforeDeliveryResent(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	o.fake.Lock()
	o.fake.FailBeforeDelivery = 1
	o.fake.Unlock()
	o.reset()
	o.wantJoined(t, o.accept(in, tok))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 3, "Send": 2})
	sent := o.sent()
	if len(sent) != 2 || sent[0].Key != sent[1].Key || string(sent[0].Body) != string(sent[1].Body) {
		t.Fatalf("resend not verbatim: %+v", sent)
	}
	if o.members(t) != 11 || o.seatQty(t) != 11 {
		t.Fatalf("members %d seats %d", o.members(t), o.seatQty(t))
	}
}

func TestSeatRestoreRefusedNearRenewal(t *testing.T) {
	o := newSeatsFixture(t, 10, 11)
	o.setSeats(t, 10) // paid 11, the plan item at 10
	in := o.invitee(t, "kim@example.com")
	tok := o.plainInvite(t, in.addr)
	o.fake.SetProviderClock(periodEnd.Add(-24 * time.Hour))
	o.reset()
	wantAdmit(t, o.accept(in, tok), "seats.join_near_renewal")
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	if len(o.ops(t)) != 0 || o.members(t) != 10 {
		t.Fatalf("ops %+v members %d", o.ops(t), o.members(t))
	}
	// Outside the margin it is a free restore.
	o.fake.SetProviderClock(periodEnd.Add(-26 * time.Hour))
	o.wantJoined(t, o.accept(in, tok))
	if op := o.lastOp(t); op.Kind != opRestore || o.seatQty(t) != 11 || changeBodyOf(t, op.Prepared).Proration != billing.ProrateNone {
		t.Fatalf("op = %+v seats %d", op, o.seatQty(t))
	}
}

func TestRevokedInviteStartsNoPurchase(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	if r := o.revoke(t, tok); r.Flash != "ok" {
		t.Fatalf("revoke = %+v", r)
	}
	o.reset()
	if r := o.accept(in, tok); r.Status != http.StatusGone {
		t.Fatalf("accept of a revoked invite = %d", r.Status)
	}
	wantCounts(t, o.counts(), map[string]int{})
	if o.members(t) != 10 || len(o.ops(t)) != 0 {
		t.Fatalf("members %d ops %d", o.members(t), len(o.ops(t)))
	}
}

func TestJoinAfterDelayedRenewal(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	// The subscription renews; the console has not seen it.
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	o.reset()
	o.wantJoined(t, o.accept(in, tok))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
	renewed := periodEnd.AddDate(1, 0, 0)
	if op := o.lastOp(t); op.Kind != opSeat || !op.PeriodEnd.Equal(renewed) || op.State != opApplied {
		t.Fatalf("op = %+v, want a charge in the renewed period", op)
	}
	if b := o.billingRow(t); !b.PaidPeriodEnd.Equal(renewed) || b.PaidSeats != 11 {
		t.Fatalf("billing row = %+v", b)
	}
}

func TestRejoinRestoresBeforeAdmission(t *testing.T) {
	o := newSeatsFixture(t, 11, 11)
	if r := o.removeMember(t, "m100@example.com"); r.Status != http.StatusSeeOther {
		t.Fatalf("remove = %+v", r)
	}
	if o.seatQty(t) != 10 || o.billingRow(t).PaidSeats != 11 || o.members(t) != 10 {
		t.Fatalf("after leaving: seats %d paid %d members %d", o.seatQty(t), o.billingRow(t).PaidSeats, o.members(t))
	}
	// The rejoin's invite needs no confirmation: the seat is paid for.
	r := o.request(t, http.MethodPost, o.teamPath("/invite"), url.Values{"address": {"m100@example.com"}})
	if r.Status != http.StatusSeeOther || r.Loc != o.teamPath("/team") {
		t.Fatalf("invite = %+v", r)
	}
	inv, _ := o.st.PendingInvites(o.acct.ID)
	if len(inv) != 1 || o.authorisation(t, inv[0].Token) != nil {
		t.Fatalf("invites = %+v", inv)
	}
	in := o.invitee(t, "m100@example.com")
	o.reset()
	o.wantJoined(t, o.accept(in, inv[0].Token))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
	op := o.lastOp(t)
	if op.Kind != opRestore || op.InviteToken != inv[0].Token || op.AuthorisedBy != "" || op.State != opApplied ||
		changeBodyOf(t, op.Prepared).Proration != billing.ProrateNone || o.seatQty(t) != 11 || o.members(t) != 11 {
		t.Fatalf("op %+v seats %d members %d", op, o.seatQty(t), o.members(t))
	}
}

// ---- leaving, drift and Match seats ------------------------------------------

func TestLeaveReducesAtRenewal(t *testing.T) {
	o := newSeatsFixture(t, 11, 11)
	if r := o.removeMember(t, "m100@example.com"); r.Status != http.StatusSeeOther || r.Flash != "ok" {
		t.Fatalf("remove = %+v", r)
	}
	op := o.lastOp(t)
	if op.Kind != opSeat || op.InviteToken != "" || changeBodyOf(t, op.Prepared).Proration != billing.ProrateNone || o.seatQty(t) != 10 {
		t.Fatalf("op %+v seats %d", op, o.seatQty(t))
	}
	// The period keeps its paid seats; the plan row too.
	if b, row := o.billingRow(t), o.planRow(t); b.PaidSeats != 11 || row.Seats != 11 {
		t.Fatalf("paid %d row seats %d, want 11 until renewal", b.PaidSeats, row.Seats)
	}
	if err := o.fake.Renew("sub_1"); err != nil {
		t.Fatal(err)
	}
	if err := o.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if b, row := o.billingRow(t), o.planRow(t); b.PaidSeats != 10 || row.Seats != 10 {
		t.Fatalf("after renewal: paid %d row seats %d, want 10", b.PaidSeats, row.Seats)
	}
	o.fake.Lock()
	defer o.fake.Unlock()
	for _, inv := range o.fake.Invoices {
		if inv.Reason == billingtest.ReasonCycle {
			for _, l := range inv.Lines {
				if l.PriceID == communityPrice() && l.Quantity != 10 {
					t.Fatalf("the renewal billed %d seats, want 10", l.Quantity)
				}
			}
		}
	}
}

func TestDriftPassOnlyObserves(t *testing.T) {
	o := newSeatsFixture(t, 10, 13)
	before := o.fake.Writes()
	t0 := time.Now()
	o.pass(t0)
	b := o.billingRow(t)
	if b.SeatDriftAt.Unix() != t0.Unix() || b.SeatDriftMembers != 10 {
		t.Fatalf("drift = %v %d", b.SeatDriftAt, b.SeatDriftMembers)
	}
	o.pass(t0.Add(time.Hour))
	if b := o.billingRow(t); b.SeatDriftAt.Unix() != t0.Unix() {
		t.Fatalf("the drift mark moved: %v", b.SeatDriftAt)
	}
	if o.fake.Writes() != before || o.seatQty(t) != 13 || o.seatsUnpaidOpen(t) {
		t.Fatalf("writes %d->%d seats %d problems %v", before, o.fake.Writes(), o.seatQty(t), o.openProblems(t))
	}
}

func TestMatchSeatsReduces(t *testing.T) {
	o := newSeatsFixture(t, 10, 13)
	o.pass(time.Now())
	o.reset()
	r := o.request(t, http.MethodPost, o.billingBase()+"/seats", nil)
	o.wantFlash(t, r, "ok", billingCopy["change.done"])
	wantCounts(t, o.counts(), map[string]int{"Subscription": 2, "Send": 1})
	op := o.lastOp(t)
	if o.seatQty(t) != 10 || op.Kind != opSeat || changeBodyOf(t, op.Prepared).Proration != billing.ProrateNone {
		t.Fatalf("seats %d op %+v", o.seatQty(t), op)
	}
	if b := o.billingRow(t); !b.SeatDriftAt.IsZero() || b.PaidSeats != 13 {
		t.Fatalf("billing row = %+v", b)
	}
	// Nothing left to match: one read, no flash.
	o.reset()
	r = o.request(t, http.MethodPost, o.billingBase()+"/seats", nil)
	if r.Status != http.StatusSeeOther || r.Flash != "" {
		t.Fatalf("second match = %+v", r)
	}
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})

	// The doors: no CSRF 403; billing off 404.
	form := url.Values{"csrf": {"wrong"}}
	req := httptest.NewRequest(http.MethodPost, o.ts.URL+o.billingBase()+"/seats", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range o.owner.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
	// The refusal's text comes from the copy map: a changed entry shows.
	saved := billingCopy["refused.csrf"]
	billingCopy["refused.csrf"] = "copy-map refusal"
	rr := httptest.NewRecorder()
	o.srv.ServeHTTP(rr, req)
	billingCopy["refused.csrf"] = saved
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "copy-map refusal") {
		t.Fatalf("no csrf = %d, want 403 with the copy map's refusal\n%s", rr.Code, rr.Body.String())
	}
	rt := o.srv.billing
	o.srv.billing = nil
	if r := o.request(t, http.MethodPost, o.billingBase()+"/seats", nil); r.Status != http.StatusNotFound {
		t.Fatalf("billing off = %d", r.Status)
	}
	o.srv.billing = rt
}

// TestMatchSeatsRefusedByAProblemItsReadOpens: a seat restore held until
// the renewal applies after it (Risk R1). Nothing is open before the
// request; Match seats' own reads (finishing the restore, the allowance)
// flag restore_after_renewal, and that stops the reduction before anything
// is prepared.
func TestMatchSeatsRefusedByAProblemItsReadOpens(t *testing.T) {
	o := newSeatsFixture(t, 10, 11)
	o.setSeats(t, 10) // paid 11, the plan item at 10
	o.observe()
	item := o.sub("sub_1").Items[0]
	p, err := o.fake.PrepareChange(billing.ChangeRequest{Subscription: "sub_1", Items: []billing.ItemChange{{ItemID: item.ItemID, Quantity: 11}},
		Proration: billing.ProrateNone, ProrationDate: o.providerClock(), IdempotencyKey: "op:op_held"})
	if err != nil {
		t.Fatal(err)
	}
	o.fake.ApplyAfterRenewal(p.Key)
	h, release := o.hold()
	out, _, err := o.srv.sendOpLocked(h, o.ctx, billingOp{ID: "op_held", AccountID: o.acct.ID, Subscription: "sub_1", Kind: opRestore,
		PeriodEnd: periodEnd, Target: opTarget{Quantities: map[string]int64{communityPrice(): 11}}, Prepared: p, StartQuantity: knownStart(10)}, billingNow)
	release()
	if err != nil || out.State != opUnresolved {
		t.Fatalf("held restore: %+v %v", out, err)
	}
	if err := o.fake.Renew("sub_1"); err != nil { // the renewal bills 10, then the held restore applies
		t.Fatal(err)
	}
	if probs := o.openProblems(t); len(probs) != 0 {
		t.Fatalf("problems before the request = %v", probs)
	}
	o.reset()
	r := o.request(t, http.MethodPost, o.billingBase()+"/seats", nil)
	o.wantFlash(t, r, "err", billingCopy[errCheckoutProblem.Key])
	if got := o.openProblems(t); len(got) != 1 || got[0] != problemRestoreAfterRenewal {
		t.Fatalf("problems = %v, want restore_after_renewal from the request's own read", got)
	}
	if c := o.counts(); c["Send"] != 0 || o.seatQty(t) != 11 {
		t.Fatalf("counts %v seats %d", c, o.seatQty(t))
	}
}

// ---- seats_unpaid ----------------------------------------------------------------

func TestPassOpensAndClosesSeatsUnpaid(t *testing.T) {
	o := newSeatsFixture(t, 11, 11)
	// An operator adds a member: never charged.
	addMembers(t, o.consoleFixture, o.acct.ID, 200, 1)
	before := o.fake.Writes()
	t0 := time.Now()
	o.pass(t0)
	if !o.seatsUnpaidOpen(t) {
		t.Fatalf("problems = %v, want seats_unpaid", o.openProblems(t))
	}
	if err := o.st.RemoveMember(o.acct.ID, "m200@example.com"); err != nil {
		t.Fatal(err)
	}
	o.pass(t0.Add(25 * time.Hour))
	if o.seatsUnpaidOpen(t) {
		t.Fatalf("problems = %v, want seats_unpaid closed", o.openProblems(t))
	}
	if o.fake.Writes() != before {
		t.Fatal("the pass wrote to the provider")
	}
	page := o.request(t, http.MethodGet, o.billingBase(), nil)
	if strings.Contains(page.Body, html.EscapeString(billingCopy["notice.seats_unpaid"])) {
		t.Fatal("the page still shows seats_unpaid")
	}
}

func TestSeatsUnpaidRecheckedDaily(t *testing.T) {
	o := newSeatsFixture(t, 11, 11)
	addMembers(t, o.consoleFixture, o.acct.ID, 200, 1)
	t0 := time.Now()
	o.pass(t0)
	if !o.seatsUnpaidOpen(t) {
		t.Fatal("not opened")
	}
	if err := o.st.RemoveMember(o.acct.ID, "m200@example.com"); err != nil {
		t.Fatal(err)
	}
	o.pass(t0.Add(time.Hour))
	if !o.seatsUnpaidOpen(t) {
		t.Fatal("closed within the day")
	}
	o.pass(t0.Add(24 * time.Hour))
	if o.seatsUnpaidOpen(t) {
		t.Fatal("not closed after a day")
	}
}

func TestSeatsUnpaidCloseDoor(t *testing.T) {
	o := newSeatsFixture(t, 11, 11)
	addMembers(t, o.consoleFixture, o.acct.ID, 200, 1)
	o.pass(time.Now())
	open, _ := o.st.BillingProblems(false)
	if len(open) != 1 || open[0].Reason != problemSeatsUnpaid {
		t.Fatalf("problems = %+v", open)
	}
	op := planOperatorToken(t, o.consoleFixture, "ops@keymail.dev", "code-seats-close")
	note := map[string]any{"note": "checked the members"}
	if status, out := postJSON(t, billingCloseURL(o.consoleFixture, open[0].ID), note, op); status != http.StatusConflict || out["error"] != billingCopySeatsStillOver {
		t.Fatalf("over: %d %v", status, out)
	}
	if err := o.st.RemoveMember(o.acct.ID, "m200@example.com"); err != nil {
		t.Fatal(err)
	}
	if status, out := postJSON(t, billingCloseURL(o.consoleFixture, open[0].ID), note, op); status != http.StatusOK || out["closed_by"] != "ops@keymail.dev" {
		t.Fatalf("within: %d %v", status, out)
	}
	if o.seatsUnpaidOpen(t) {
		t.Fatal("still open")
	}
	// Other reasons keep their gates: subscription_missing still refuses
	// while the subscription is live.
	if _, err := o.st.OpenBillingProblem(o.acct.ID, "sub_1", problemSubscriptionMissing, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	open, _ = o.st.BillingProblems(false)
	if status, out := postJSON(t, billingCloseURL(o.consoleFixture, open[0].ID), note, op); status != http.StatusConflict || out["error"] != billingCopyStillLive {
		t.Fatalf("subscription_missing while live: %d %v", status, out)
	}
}

// ---- timeouts --------------------------------------------------------------------

func TestAcceptAndRemoveReturnUnderTimeout(t *testing.T) {
	within := func(t *testing.T, what string, f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); f() }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatalf("%s did not return", what)
		}
	}
	t.Run("accept", func(t *testing.T) {
		t.Parallel()
		o := newSeatsFixture(t, 10, 10)
		o.srv.billing.wait = nil // the real backoff
		in := o.invitee(t, "kim@example.com")
		tok := o.authorisedInvite(t, in.addr)
		o.fake.Lock()
		o.fake.FailBeforeDelivery = 100
		o.fake.Unlock()
		var r billingReply
		within(t, "accept", func() { r = o.accept(in, tok) })
		wantAdmit(t, r, "seats.join_uncertain")
	})
	t.Run("remove", func(t *testing.T) {
		t.Parallel()
		o := newSeatsFixture(t, 11, 11)
		o.srv.billing.wait = nil
		o.stepUp(t)
		o.fake.Lock()
		o.fake.FailBeforeDelivery = 100
		o.fake.Unlock()
		var r billingReply
		within(t, "remove", func() {
			r = o.request(t, http.MethodPost, o.teamPath("/members/remove"), url.Values{"address": {"m100@example.com"}})
		})
		if r.Status != http.StatusSeeOther || o.members(t) != 10 {
			t.Fatalf("remove = %+v members %d", r, o.members(t))
		}
	})
}

// TestSeatConsentNeedsAKnownPrice: on a subscription whose book is not the
// configured one the console holds no per-seat price, so an invite that
// needs a new paid seat records no consent (change.book), and an
// authorisation with no known price never covers a charge.
func TestSeatConsentNeedsAKnownPrice(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	o.srv.billing.cfg.Prices = subscriptionsBookPrices(t, o.srv.billing.cfg.Book)
	s := o.teamSub("sub_1", "community", "active", 10)
	s.Items[0].PriceID = testPriceID("example-v0/community/usd")
	o.put(s)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if b := o.billingRow(t); b.Book != "example-v0" || b.Plan != "community" {
		t.Fatalf("billing row = %+v", b)
	}
	o.stepUp(t)
	for _, confirmed := range []bool{false, true} {
		form := url.Values{"address": {"new@example.com"}}
		if confirmed {
			form.Set("confirmed", "1")
		}
		r := o.request(t, http.MethodPost, o.teamPath("/invite"), form)
		if r.Status != http.StatusSeeOther || r.Flash != "err" || r.FlashMsg != billingCopy["change.book"] {
			t.Fatalf("confirmed=%v: invite = %+v, want the change.book refusal", confirmed, r)
		}
		if inv, _ := o.st.PendingInvites(o.acct.ID); len(inv) != 0 {
			t.Fatalf("confirmed=%v: an invite with no known seat price: %+v", confirmed, inv)
		}
	}
	// An authorisation on that book (however recorded) with no price the
	// console can verify covers nothing: zero, or any amount off the
	// configured book.
	for _, price := range []int64{0, 1_000_000} {
		in := o.invitee(t, fmt.Sprintf("p%d@example.com", price))
		tok := o.plainInvite(t, in.addr)
		if err := o.st.SetInviteSeatAuthorisation(tok, seatAuthorisation{Plan: "community", Book: "example-v0", Currency: "usd",
			PriceMinor: price, By: o.ownerAddr(), At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		o.reset()
		wantAdmit(t, o.accept(in, tok), "seats.join_consent")
		if n := o.counts()["Send"]; n != 0 || o.members(t) != 10 {
			t.Fatalf("price %d: sends %d members %d", price, n, o.members(t))
		}
	}
}

// TestAdmissionReadFailureNeverJoins: a failed read while finishing the
// subscription's outstanding work answers join_uncertain, never the joined
// flow, and writes no membership.
func TestAdmissionReadFailureNeverJoins(t *testing.T) {
	for _, table := range []string{"billing_accounts", "billing_operations"} {
		t.Run(table, func(t *testing.T) {
			o := newSeatsFixture(t, 10, 11)
			in := o.invitee(t, "kim@example.com")
			tok := o.plainInvite(t, in.addr)
			// The read fails: the table is not there for this request.
			if _, err := o.st.db.Exec(`ALTER TABLE ` + table + ` RENAME TO hidden_` + table); err != nil {
				t.Fatal(err)
			}
			r := o.accept(in, tok)
			if _, err := o.st.db.Exec(`ALTER TABLE hidden_` + table + ` RENAME TO ` + table); err != nil {
				t.Fatal(err)
			}
			wantAdmit(t, r, "seats.join_uncertain")
			if o.members(t) != 10 || !o.pendingInvite(t, tok) {
				t.Fatalf("members %d invite pending %v", o.members(t), o.pendingInvite(t, tok))
			}
			// The same accept with the reads back joins.
			o.wantJoined(t, o.accept(in, tok))
		})
	}
}

// ---- unit --------------------------------------------------------------------------

func TestSeatCovered(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	book := o.srv.billing.cfg.Book
	price, _ := book.PlanPrice("community", "usd")
	row := &billingAccount{Plan: "community", Book: book.Version, Currency: "usd"}
	good := seatAuthorisation{Plan: "community", Book: book.Version, Currency: "usd", PriceMinor: price}
	for _, c := range []struct {
		name string
		edit func(a *seatAuthorisation)
		want bool
	}{
		{"matching", func(a *seatAuthorisation) {}, true},
		{"consumed", func(a *seatAuthorisation) { a.ConsumedAt = billingNow }, false},
		{"other plan", func(a *seatAuthorisation) { a.Plan = "business" }, false},
		{"other book", func(a *seatAuthorisation) { a.Book = "example-v0" }, false},
		{"other currency", func(a *seatAuthorisation) { a.Currency = "eur" }, false},
		{"price above what was agreed", func(a *seatAuthorisation) { a.PriceMinor = price - 1 }, false},
		{"agreed above the price", func(a *seatAuthorisation) { a.PriceMinor = price + 1 }, true},
		{"no recorded price", func(a *seatAuthorisation) { a.PriceMinor = 0 }, false},
	} {
		a := good
		c.edit(&a)
		if got := seatCovered(&a, row, book); got != c.want {
			t.Errorf("%s: seatCovered = %v, want %v", c.name, got, c.want)
		}
	}
	if seatCovered(nil, row, book) {
		t.Error("no authorisation covered a seat")
	}
	// A subscription and authorisation on a book the console no longer
	// holds: no verifiable price, so not covered.
	old := &billingAccount{Plan: "community", Book: "example-v0", Currency: "usd"}
	if a := (seatAuthorisation{Plan: "community", Book: "example-v0", Currency: "usd", PriceMinor: price}); seatCovered(&a, old, book) {
		t.Error("an authorisation off the configured book covered a seat")
	}
}

// ---- consent quantity (plans 6b branch review, P1) ------------------------------

// operatorAdds adds a member the way the console CLI does (cmd/console
// member add): a membership transition with no billing step. Call 11: such a
// member is never charged.
func (o *opsFixture) operatorAdds(t *testing.T, addr string) {
	t.Helper()
	old, err := o.st.AccountPlan(o.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.MembershipTransition(o.acct.ID, o.srv.cfg.PlanCatalog, old, AddMemberWrite(o.acct.ID, addr, RoleMember, time.Now()), time.Now()); err != nil {
		t.Fatal(err)
	}
}

// TestJoinNeverChargesForUncoveredMembers is the review's scenario: ten
// members and ten paid seats, one authorised invite, then an operator adds a
// member, then the invitee accepts before any pass has run. One
// authorisation must not pay for two seats: nothing is charged, seats_unpaid
// opens in the same request, and the invitee is told an owner must act.
func TestJoinNeverChargesForUncoveredMembers(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	o.operatorAdds(t, "added@example.com")
	if o.seatsUnpaidOpen(t) {
		t.Fatal("seats_unpaid open before the accept: the scenario needs no pass to have run")
	}
	o.reset()
	wantAdmit(t, o.accept(in, tok), "seats.join_consent")
	if c := o.counts(); c["Send"] != 0 {
		t.Fatalf("counts %v: a join charged for a member nobody authorised", c)
	}
	if !o.seatsUnpaidOpen(t) {
		t.Fatalf("problems = %v, want seats_unpaid opened by the accept", o.openProblems(t))
	}
	if o.members(t) != 11 || o.seatQty(t) != 10 || len(o.ops(t)) != 0 || !o.pendingInvite(t, tok) {
		t.Fatalf("members %d seats %d ops %d pending %v", o.members(t), o.seatQty(t), len(o.ops(t)), o.pendingInvite(t, tok))
	}
	if a := o.authorisation(t, tok); a == nil || !a.ConsumedAt.IsZero() {
		t.Fatalf("authorisation = %+v, want unspent", a)
	}
}

// TestSeatJoinTargetChargesAtMostOneCoveredSeat is the guard on the one
// function that decides a join's seat change: a charge raises the paid seats
// by at most one over max(cur, paid), and only when the members before the
// join are covered (billed at or below max(cur, paid)); otherwise it refuses
// with errSeatsUncovered and plans nothing.
func TestSeatJoinTargetChargesAtMostOneCoveredSeat(t *testing.T) {
	for _, minMembers := range []int{1, 3, 10} {
		team := &plans.Team{MinMembers: minMembers}
		for members := 0; members <= 16; members++ {
			for cur := int64(0); cur <= 16; cur++ {
				for paid := int64(0); paid <= 16; paid++ {
					restoreTo, chargeTo, err := seatJoinTarget(team, members, cur, paid)
					capacity := max(cur, paid)
					need := int64(team.Billed(members + 1))
					covered := int64(team.Billed(members)) <= capacity
					name := fmt.Sprintf("min %d members %d cur %d paid %d", minMembers, members, cur, paid)
					switch {
					case need <= cur:
						if err != nil || restoreTo != 0 || chargeTo != 0 {
							t.Fatalf("%s: free join = %d %d %v, want nothing", name, restoreTo, chargeTo, err)
						}
					case !covered:
						if !errors.Is(err, errSeatsUncovered) || restoreTo != 0 || chargeTo != 0 {
							t.Fatalf("%s: uncovered members = %d %d %v, want errSeatsUncovered and nothing", name, restoreTo, chargeTo, err)
						}
					default:
						wr, wc := quantityPlan(cur, need, paid)
						if err != nil || restoreTo != wr || chargeTo != wc {
							t.Fatalf("%s: = %d %d %v, want %d %d", name, restoreTo, chargeTo, err, wr, wc)
						}
					}
					if chargeTo > capacity+1 {
						t.Fatalf("%s: charge to %d, more than one seat over %d", name, chargeTo, capacity)
					}
					if chargeTo > 0 && !covered {
						t.Fatalf("%s: a charge with uncovered members", name)
					}
					if restoreTo > paid {
						t.Fatalf("%s: restore to %d above the paid %d", name, restoreTo, paid)
					}
				}
			}
		}
	}
}
