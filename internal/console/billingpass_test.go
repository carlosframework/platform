package console

import (
	"context"
	"testing"
	"time"
)

func TestBillingSyncPassCatchesMissedEvents(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	bf.put(bf.personalSub("sub_1", "active", map[string]int64{"apps": 1}))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	// The quantity changes at the provider and the event is lost.
	bf.put(bf.personalSub("sub_1", "active", map[string]int64{"apps": 4}))
	bf.srv.billingSyncPass(context.Background(), billingNow.Add(time.Hour))
	row, _ := bf.st.AccountPlan(bf.acct.ID)
	if row.Packs["apps"] != 4 {
		t.Fatalf("packs = %v, want apps 4", row.Packs)
	}
}

func TestBillingSyncPassPagesPastErrors(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	old := billingSyncBatch
	billingSyncBatch = 1
	t.Cleanup(func() { billingSyncBatch = old })

	second := planAccount(t, bf.consoleFixture, 502)
	if err := bf.st.SetBillingCustomer(second.ID, "cus_2", billingNow); err != nil {
		t.Fatal(err)
	}
	// The first account records a subscription the provider no longer has.
	if err := bf.st.PutBillingState(billingAccount{AccountID: bf.acct.ID, Subscription: "sub_gone", State: "paid", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	sub := bf.personalSub("sub_2", "active", nil)
	sub.Customer, sub.Account = "cus_2", second.Sqid
	bf.put(sub)
	if err := bf.st.PutBillingState(billingAccount{AccountID: second.ID, Subscription: "sub_2", State: "pending", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	bf.srv.billingSyncPass(context.Background(), billingNow)
	row, _ := bf.st.AccountPlan(second.ID)
	if row == nil || row.Plan != "personal" {
		t.Fatalf("second account not synced: %+v", row)
	}
}

func TestStartBillingSyncPassOffReturns(t *testing.T) {
	fx := newConsoleFixture(t)
	done := make(chan struct{})
	go func() { fx.srv.StartBillingSyncPass(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StartBillingSyncPass with billing off did not return")
	}
}

func TestStartBillingSyncPassChecksThenSyncs(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.st.PutBillingState(billingAccount{AccountID: bf.acct.ID, Subscription: "sub_1", State: "pending", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { bf.srv.StartBillingSyncPass(ctx); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for bf.plan(t) != "personal" {
		if time.Now().After(deadline) {
			t.Fatal("the pass never synced")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !bf.srv.billing.ready.Load() {
		t.Error("synced without being ready")
	}
	cancel()
	<-done
}
