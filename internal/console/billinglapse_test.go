package console

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// billingLapseFixture is lapseFixture's account (two apps, three
// instances: one more running thing than free covers... and more), with
// billing on and the account bound to cus_1 and paying for Personal
// through subscription sub_1. No operator ever set its plan.
func billingLapseFixture(t *testing.T) (*billingFixture, *fakeConsoleMail) {
	t.Helper()
	fx := newConsoleFixture(t)
	fake := enableBilling(t, fx.srv)
	mailer := &fakeConsoleMail{ready: true}
	fx.srv.consoleMail = mailer
	fx.srv.sendFederated = nil
	acct := planAccount(t, fx, 501)
	lapseApp_(t, fx, acct, "shop", at(-100))
	lapseInstanceRec(t, fx, acct, "shop", "shop-0.example.com", at(-100).Add(time.Minute))
	lapseInstanceRec(t, fx, acct, "shop", "shop-1.example.com", at(-99))
	lapseApp_(t, fx, acct, "blog", at(-98))
	lapseInstanceRec(t, fx, acct, "blog", "blog-0.example.com", at(-98).Add(time.Minute))
	lapseInstanceRec(t, fx, acct, "blog", "blog-1.example.com", at(-97))
	lapseInstanceRec(t, fx, acct, "shop", "shop-2.example.com", at(-96))
	if err := fx.st.SetBillingCustomer(acct.ID, "cus_1", planNow.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	bf := &billingFixture{consoleFixture: fx, fake: fake, acct: acct}
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := fx.srv.syncSubscription(context.Background(), "sub_1", planNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row == nil || row.Plan != "personal" || row.Source != PlanSourceBilling || !row.LapseSince.IsZero() {
		t.Fatalf("fixture plan row = %+v", row)
	}
	return bf, mailer
}

// Plan 4d's lifecycle through billing (Astra finding 5): a cancellation is
// a fall from a paid assignment, so it starts a lapse exactly as the
// operator door's applyAccountPlan does.
func TestBillingCancellationStartsALapse(t *testing.T) {
	bf, _ := billingLapseFixture(t)
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", planNow); err != nil {
		t.Fatal(err)
	}
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	if row.Plan != "free" || !row.LapseSince.Equal(planNow) {
		t.Fatalf("cancellation: plan %q lapse_since %v, want free and %v", row.Plan, row.LapseSince, planNow)
	}
}

// A pack reduction at renewal is a fall too.
func TestBillingPackReductionAtRenewalStartsALapse(t *testing.T) {
	bf, _ := billingLapseFixture(t)
	bf.put(bf.personalSub("sub_1", "active", map[string]int64{"apps": 2}))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", planNow.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// 26 running things: more than Personal alone covers, so the lapse
	// outlives the sync's own re-converge.
	for i := 0; i < 21; i++ {
		lapseApp_(t, bf.consoleFixture, bf.acct, fmt.Sprintf("app%02d", i), at(-90+i))
	}
	renewed := bf.personalSub("sub_1", "active", nil)
	renewed.PeriodEnd = periodEnd.AddDate(1, 0, 0)
	bf.put(renewed)
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", planNow); err != nil {
		t.Fatal(err)
	}
	if got := lapseSince(t, bf.consoleFixture, bf.acct); !got.Equal(planNow) {
		t.Fatalf("pack reduction at renewal: lapse_since = %v, want %v", got, planNow)
	}
}

// Paying again turns what the lapse turned off back on in the same sync,
// and the record the boxes read carries it.
func TestBillingRepaymentTurnsThingsBackOn(t *testing.T) {
	bf, _ := billingLapseFixture(t)
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", planNow); err != nil {
		t.Fatal(err)
	}
	bf.srv.planGracePass(context.Background(), planNow.Add(week))
	if got, want := disabledOf(t, bf.consoleFixture, bf.acct), []string{"blog-1.example.com", "shop-2.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("after grace: disabled = %v, want %v", got, want)
	}
	bf.put(bf.personalSub("sub_2", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_2", planNow.Add(week+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := disabledOf(t, bf.consoleFixture, bf.acct); got != nil {
		t.Fatalf("after paying again: disabled = %v", got)
	}
	if got := publishedDisabled(t, bf.consoleFixture, bf.acct); got != nil {
		t.Fatalf("record not republished in the same sync: Disabled = %v", got)
	}
	if got := lapseSince(t, bf.consoleFixture, bf.acct); !got.IsZero() {
		t.Fatalf("lapse not ended: %v", got)
	}
}

// The billing sync (account lock, then the lapse lock, then its store
// transaction), the billing pass, the grace pass (lapse lock) and the
// operator door (lapse lock, through applyAccountPlan) on one account
// never wait on each other in a cycle.
func TestBillingSyncGracePassAndOperatorDoNotDeadlock(t *testing.T) {
	bf, _ := billingLapseFixture(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < 15; i++ {
					now := planNow.Add(time.Duration(i) * time.Minute)
					switch g {
					case 0:
						_ = bf.srv.syncSubscription(context.Background(), "sub_1", now)
					case 1:
						bf.srv.planGracePass(context.Background(), now)
					case 2:
						bf.srv.billingSyncPass(context.Background(), now)
					case 3:
						// The operator door: the lapse lock, without the billing lock.
						plan := "personal"
						if i%2 == 1 {
							plan = "free"
						}
						if err := bf.srv.applyAccountPlan(context.Background(), bf.acct, plan, nil, PlanSourceOperator, nil, "race", "ops@example.com", now); err != nil {
							t.Errorf("applyAccountPlan: %v", err)
						}
					}
				}
			}(g)
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("billing sync, grace pass and sync pass deadlocked")
	}
}
