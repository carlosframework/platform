package console

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/billing"
)

// No billing write while billing isn't ready (plans 6b branch review, P1;
// 6a's readiness). Readiness has failed, so the provider's prices may not be
// what the configured book says; subscriptions stay readable and the Fake
// would accept every write. Nothing reaches the provider's Send, and
// deletion is refused. Reads, joins and removals still go through.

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

// A join and a removal need no billing write (#1033), so they go through
// while billing isn't ready, and nothing is sent.
func TestJoinAndRemovalGoThroughWhileNotReady(t *testing.T) {
	o := newTeamsFixture(t, 11)
	in := o.invitee(t, "kim@example.com")
	tok := o.plainInvite(t, in.addr)
	o.notReady()
	o.wantJoined(t, o.accept(in, tok))
	if r := o.removeMember(t, "m100@example.com"); r.Status != http.StatusSeeOther || r.Flash != "ok" {
		t.Fatalf("remove = %+v", r)
	}
	o.wantNoSend(t)
	if o.members(t) != 11 || o.planQty(t) != 1 || len(o.ops(t)) != 0 {
		t.Fatalf("members %d plan qty %d ops %d", o.members(t), o.planQty(t), len(o.ops(t)))
	}
}

func TestRecoveryResendsNothingWhileNotReady(t *testing.T) {
	o := newOpsFixture(t, map[string]int64{"apps": 1})
	o.signInOwner(t)
	o.observe()
	op := o.packOp(t, "op_ready", "sub_1", "apps", 2, billing.ProrateNow, opPack)
	o.unresolved(t, op)
	o.notReady()
	// Confirm now.
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	o.wantNoSend(t)
	// finishOpLocked itself, as a change and the retirement gate reach it.
	o.fresh()
	if _, err := o.finish(t, op.ID); !errors.Is(err, errBillingNotReady) {
		t.Fatalf("finish = %v, want errBillingNotReady", err)
	}
	o.wantNoSend(t)
	if got := o.op(t, op.ID); got.State != opUnresolved {
		t.Fatalf("op = %+v, want still unresolved", got)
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
