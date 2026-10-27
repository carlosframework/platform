package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

// No billing write while billing isn't ready (plans 6b branch review, P1;
// 6a's readiness). Readiness has failed, so the provider's prices may not be
// what the configured book says; subscriptions stay readable and the Fake
// would accept every write. Nothing reaches the provider's Send, no seat
// authorisation is recorded against the unverified price, and deletion is
// refused. Reads, and a join that needs no write, still go through.

// notReady marks billing not ready on the fixture's server and resets the
// counters.
func (o *opsFixture) notReady() {
	o.srv.billing.ready.Store(false)
	o.reset()
}

func (o *opsFixture) wantNoSend(t *testing.T) {
	t.Helper()
	if c := o.counts(); c["Send"] != 0 {
		t.Fatalf("counts %v: a provider write while billing isn't ready", c)
	}
	if n := len(o.sent()); n != 0 {
		t.Fatalf("%d prepared requests sent while billing isn't ready", n)
	}
}

func TestInviteRecordsNoSeatAuthorisationWhileNotReady(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	o.stepUp(t)
	o.notReady()
	for _, confirmed := range []bool{false, true} {
		form := url.Values{"address": {"new@example.com"}}
		if confirmed {
			form.Set("confirmed", "1")
		}
		r := o.request(t, http.MethodPost, o.teamPath("/invite"), form)
		if r.Status != http.StatusSeeOther || r.Flash != "err" || r.FlashMsg != billingCopy["notice.not_ready"] {
			t.Fatalf("confirmed=%v: invite = %d %q flash %s:%q, want the not-ready refusal", confirmed, r.Status, r.Loc, r.Flash, r.FlashMsg)
		}
		if inv, _ := o.st.PendingInvites(o.acct.ID); len(inv) != 0 {
			t.Fatalf("confirmed=%v: an invite needing a paid seat was created while billing isn't ready: %+v", confirmed, inv)
		}
	}
	o.wantNoSend(t)
	// An invite that needs no new seat is not billing's business.
	o.srv.billing.ready.Store(true)
	o.setSeats(t, 12)
	o.notReady()
	if r := o.request(t, http.MethodPost, o.teamPath("/invite"), url.Values{"address": {"spare@example.com"}}); r.Status != http.StatusSeeOther || r.Loc != o.teamPath("/team") {
		t.Fatalf("spare-seat invite = %+v", r)
	}
}

func TestJoinNeedingAChargeSendsNothingWhileNotReady(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	tok := o.authorisedInvite(t, in.addr)
	o.notReady()
	wantAdmit(t, o.accept(in, tok), "seats.join_uncertain")
	o.wantNoSend(t)
	if o.members(t) != 10 || o.seatQty(t) != 10 || len(o.ops(t)) != 0 || !o.pendingInvite(t, tok) {
		t.Fatalf("members %d seats %d ops %d pending %v", o.members(t), o.seatQty(t), len(o.ops(t)), o.pendingInvite(t, tok))
	}
	if a := o.authorisation(t, tok); a == nil || !a.ConsumedAt.IsZero() {
		t.Fatalf("authorisation = %+v, want unspent", a)
	}
	// Once ready, the same accept charges and joins.
	o.srv.billing.ready.Store(true)
	o.wantJoined(t, o.accept(in, tok))
}

func TestFreeJoinGoesThroughWhileNotReady(t *testing.T) {
	o := newSeatsFixture(t, 10, 11)
	in := o.invitee(t, "kim@example.com")
	tok := o.plainInvite(t, in.addr)
	o.notReady()
	o.wantJoined(t, o.accept(in, tok))
	o.wantNoSend(t)
	if o.members(t) != 11 {
		t.Fatalf("members %d", o.members(t))
	}
}

func TestRecoveryResendsNothingWhileNotReady(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	in := o.invitee(t, "kim@example.com")
	o.unresolvedSeat(t, in)
	opID := o.lastOp(t).ID
	o.notReady()
	// Confirm now.
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	o.wantNoSend(t)
	// finishOpLocked itself, as admission, removal, Match seats and the
	// retirement gate reach it.
	o.fresh()
	if _, err := o.finish(t, opID); !errors.Is(err, errBillingNotReady) {
		t.Fatalf("finish = %v, want errBillingNotReady", err)
	}
	o.wantNoSend(t)
	if op := o.op(t, opID); op.State != opUnresolved {
		t.Fatalf("op = %+v, want still unresolved", op)
	}
}

func TestMatchSeatsSendsNothingWhileNotReady(t *testing.T) {
	o := newSeatsFixture(t, 10, 13)
	o.notReady()
	o.request(t, http.MethodPost, o.billingBase()+"/seats", nil)
	o.wantNoSend(t)
	// The reduction itself, as a removal reaches it.
	o.fresh()
	h, release := o.hold()
	_, err := o.srv.reconcileSeatsLocked(h, o.ctx, o.acct, 10, time.Now())
	release()
	if !errors.Is(err, errBillingNotReady) {
		t.Fatalf("reconcile = %v, want errBillingNotReady", err)
	}
	o.wantNoSend(t)
	if o.seatQty(t) != 13 || len(o.ops(t)) != 0 {
		t.Fatalf("seats %d ops %d", o.seatQty(t), len(o.ops(t)))
	}
}

func TestRemovalWhileNotReadyRemovesAndSendsNothing(t *testing.T) {
	o := newSeatsFixture(t, 11, 11)
	o.notReady()
	if r := o.removeMember(t, "m100@example.com"); r.Status != http.StatusSeeOther || r.Flash != "ok" {
		t.Fatalf("remove = %+v", r)
	}
	o.wantNoSend(t)
	if o.members(t) != 10 || o.seatQty(t) != 11 || len(o.ops(t)) != 0 {
		t.Fatalf("members %d seats %d ops %d", o.members(t), o.seatQty(t), len(o.ops(t)))
	}
	// Once ready, the pass marks the drift, so the page offers Match seats.
	o.srv.billing.ready.Store(true)
	o.pass(time.Now())
	if b := o.billingRow(t); b.SeatDriftAt.IsZero() || b.SeatDriftMembers != 10 {
		t.Fatalf("drift not recorded after the skipped reduction: %+v", b)
	}
}

// TestDeleteRefusedWhileNotReady: an account with billing state the gate
// would act on or judge is refused with no provider request.
func TestDeleteRefusedWhileNotReady(t *testing.T) {
	t.Run("recorded subscription", func(t *testing.T) {
		o := newDeleteFixture(t, nil, false)
		o.stepUp(t)
		o.notReady()
		o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.unverified"])
		wantCounts(t, o.counts(), map[string]int{})
		// Ready again, the same deletion goes through.
		o.srv.billing.ready.Store(true)
		o.stepUp(t)
		r := o.deleteAccount(t)
		o.wantDeleted(t, r.Status, r.FlashMsg)
	})
	t.Run("bound customer only", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.deletable(t)
		o.stepUp(t)
		o.notReady()
		o.wantDeleteRefused(t, o.deleteAccount(t), billingCopy["delete.unverified"])
		wantCounts(t, o.counts(), map[string]int{})
	})
}

// TestBillingFreeAccountDeletesWhileNotReady: an account with no billing
// state has nothing at the provider, so it deletes as with billing off, with
// no provider request.
func TestBillingFreeAccountDeletesWhileNotReady(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.deletable(t)
	o.stepUp(t)
	o.notReady()
	r := o.deleteAccount(t)
	o.wantDeleted(t, r.Status, r.FlashMsg)
	wantCounts(t, o.counts(), map[string]int{})
}

// TestCheckoutSendersSendNothingWhileNotReady: the customer create, the
// Checkout create and the expiry refuse before anything is stored or sent.
func TestCheckoutSendersSendNothingWhileNotReady(t *testing.T) {
	t.Run("customer", func(t *testing.T) {
		o := newCheckoutFixture(t, false)
		o.notReady()
		o.fresh()
		o.observe()
		h, release := o.hold()
		_, err := o.srv.ensureCustomerLocked(h, o.ctx, o.acct, billingNow)
		release()
		if !errors.Is(err, errBillingNotReady) {
			t.Fatalf("customer = %v, want errBillingNotReady", err)
		}
		o.wantNoSend(t)
		if b, _ := o.st.BillingAccount(o.acct.ID); b != nil && b.CustomerPrepared != nil {
			t.Fatalf("a customer create was stored while billing isn't ready: %+v", b)
		}
	})
	t.Run("create", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.notReady()
		o.fresh()
		o.observe()
		ci := &checkoutIntent{ID: "ci_ready", Book: o.srv.billing.cfg.Book.Version, Plan: "personal", Currency: "usd"}
		h, release := o.hold()
		err := o.srv.createSessionLocked(h, o.ctx, o.acct, ci, billingNow)
		release()
		if !errors.Is(err, errBillingNotReady) {
			t.Fatalf("create = %v, want errBillingNotReady", err)
		}
		o.wantNoSend(t)
		if got := o.intent(t); got != nil {
			t.Fatalf("an intent was stored while billing isn't ready: %+v", got)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
		o.notReady()
		o.fresh()
		o.observe()
		ci := o.intent(t)
		h, release := o.hold()
		err := o.srv.expireIntentLocked(h, o.ctx, o.acct, ci, billingNow)
		release()
		if !errors.Is(err, errBillingNotReady) {
			t.Fatalf("expiry = %v, want errBillingNotReady", err)
		}
		o.wantNoSend(t)
		if got := o.intent(t); got.ExpirePrepared != nil || got.State != intentOpen {
			t.Fatalf("intent = %+v, want open with no expiry stored", got)
		}
	})
	t.Run("the gate itself", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.notReady()
		p, err := o.fake.PrepareRenewal("sub_x", true, "op:x")
		if err != nil {
			t.Fatal(err)
		}
		h, release := o.hold()
		_, err = o.srv.sendPreparedLocked(h, context.Background(), p)
		release()
		if !errors.Is(err, errBillingNotReady) {
			t.Fatalf("sendPreparedLocked = %v, want errBillingNotReady", err)
		}
		o.wantNoSend(t)
		var ref billingRefusal
		if !errors.As(err, &ref) || billingCopy[ref.Key] == "" {
			t.Fatalf("the refusal %v has no copy", err)
		}
	})
}
