package console

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

const testBoxPrices = `{"sell":true,"about":{"small":"2 GB of memory","large":"8 GB of memory"},"sizes":{
 "small":{"usd":{"price":"price_boxsu","amount":3000,"earlier":["price_boxsu0"]},"eur":{"price":"price_boxse","amount":2700},"gbp":{"price":"price_boxsg","amount":2400}},
 "large":{"usd":{"price":"price_boxlu","amount":9000},"eur":{"price":"price_boxle","amount":8100},"gbp":{"price":"price_boxlg","amount":7200}}}}`

// sellBoxes gives the fixture's console box prices the provider agrees with.
func (bf *billingFixture) sellBoxes(t *testing.T) {
	t.Helper()
	p, err := billing.ParseBoxPrices(testBoxPrices)
	if err != nil {
		t.Fatal(err)
	}
	bf.srv.billing.cfg.Boxes = p
	bf.srv.billing.boxesReady.Store(true)
}

// boxSub is a box subscription on cus_1, paid for this month when active.
func (bf *billingFixture) boxSub(id, status string, places map[string]int64) *billing.Subscription {
	sub := bf.personalSub(id, status, nil)
	sub.Role, sub.PeriodPaid = billing.RoleBoxes, status == "active"
	sub.PeriodStart, sub.PeriodEnd = billingNow, billingNow.AddDate(0, 1, 0)
	sub.Items = nil
	for size, q := range places {
		sub.Items = append(sub.Items, billing.Item{ItemID: "si_" + size, PriceID: map[string]string{"small": "price_boxsu", "large": "price_boxlu"}[size],
			Quantity: q, Currency: sub.Currency})
	}
	return sub
}

func (bf *billingFixture) sync(t *testing.T, id string) {
	t.Helper()
	if err := bf.srv.syncSubscription(context.Background(), id, billingNow); err != nil {
		t.Fatalf("syncing %s: %v", id, err)
	}
}

func (bf *billingFixture) boxes(t *testing.T) *boxBilling {
	t.Helper()
	b, err := bf.st.BoxBilling(t.Context(), bf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (bf *billingFixture) problems(t *testing.T) []string {
	t.Helper()
	p, err := bf.st.OpenBillingProblemReasons(bf.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecideBoxes(t *testing.T) {
	live := &boxBilling{AccountID: 7, Subscription: "sub_a", ProviderStatus: "active", Live: true, PeriodPaid: true, Places: map[string]int{"small": 1}}
	ended := &boxBilling{AccountID: 7, Subscription: "sub_a", ProviderStatus: "canceled"}
	for _, tc := range []struct {
		name    string
		prev    *boxBilling
		id      string
		status  string
		unknown error
		edit    func(*billing.Subscription)
		save    bool
		places  int
		problem string
	}{
		{name: "the first", id: "sub_b", status: "active", save: true, places: 2},
		{name: "the other mode", id: "sub_b", status: "active", edit: func(s *billing.Subscription) { s.LiveMode = true }, problem: problemModeMismatch},
		{name: "another account", id: "sub_b", status: "active", edit: func(s *billing.Subscription) { s.Account = "zzz" }, problem: problemAccountMismatch},
		{name: "a second one", prev: live, id: "sub_b", status: "active", problem: problemSecondSubscription},
		{name: "an old one ending", prev: live, id: "sub_b", status: "canceled"},
		{name: "one never seen, ended", id: "sub_b", status: "canceled"},
		{name: "a replacement", prev: ended, id: "sub_b", status: "active", save: true, places: 2},
		{name: "the recorded one ending", prev: live, id: "sub_a", status: "canceled", save: true, places: 2},
		{name: "unknown and live", id: "sub_b", status: "unpaid", unknown: billing.ErrUnrecognised, problem: problemUnrecognised},
		{name: "unknown and live beside a live one", prev: live, id: "sub_b", status: "active", unknown: billing.ErrUnrecognised, problem: problemUnrecognised},
		{name: "unknown and ended", id: "sub_b", status: "canceled", unknown: billing.ErrUnrecognised},
		{name: "the recorded one edited", prev: live, id: "sub_a", status: "active", unknown: billing.ErrUnrecognised, save: true, problem: problemUnrecognised},
		{name: "the recorded one edited, then ended", prev: live, id: "sub_a", status: "canceled", unknown: billing.ErrUnrecognised, save: true},
	} {
		sub := paidSub(tc.id, tc.status, nil)
		sub.Live = billingLiveFor(tc.status)
		in := boxInput{Prev: tc.prev, AccountID: 7, Sub: sub, AccountSqid: sub.Account, Unknown: tc.unknown, Now: billingNow}
		if tc.unknown == nil {
			in.Places = map[string]int{"small": 2}
		}
		if tc.edit != nil {
			tc.edit(sub)
		}
		d := decideBoxes(in)
		reason := ""
		if d.Problem != nil {
			reason = d.Problem.Reason
		}
		if d.Save != tc.save || reason != tc.problem || d.Next.Places["small"] != tc.places {
			t.Errorf("%s: %+v (%q), want save %v, places %d, problem %q", tc.name, d, reason, tc.save, tc.places, tc.problem)
		}
		if d.Save && d.Next.Live != sub.Live {
			t.Errorf("%s: live = %v", tc.name, d.Next.Live)
		}
	}
}

// Every order of the two subscriptions' events leaves each as its own events
// alone would, with box prices configured, without them, and with a box
// subscription that isn't one.
func TestAnotherSubscriptionNeverMovesThePlan(t *testing.T) {
	for _, mode := range []string{"sold", "not configured", "wrong role", "no role"} {
		for _, order := range [][]string{
			{"boxes bought", "plan bought", "boxes ended", "plan ended"},
			{"boxes bought", "plan bought", "plan ended", "boxes ended"},
			{"boxes bought", "boxes ended", "plan bought", "plan ended"},
			{"plan bought", "boxes bought", "plan ended", "boxes ended"},
			{"plan bought", "boxes bought", "boxes ended", "plan ended"},
			{"plan bought", "plan ended", "boxes bought", "boxes ended"},
		} {
			bf := newBillingFixture(t)
			if mode != "not configured" {
				bf.sellBoxes(t)
			}
			plan, live := "", false
			for _, step := range order {
				switch step {
				case "plan bought":
					bf.put(bf.personalSub("sub_plan", "active", nil))
					plan = "personal"
				case "plan ended":
					bf.put(bf.personalSub("sub_plan", "canceled", nil))
					plan = "free"
				default:
					status := map[string]string{"boxes bought": "active", "boxes ended": "canceled"}[step]
					sub := bf.boxSub("sub_boxes", status, map[string]int64{"small": 2})
					switch mode {
					case "wrong role":
						sub.Role = "bozes"
					case "no role":
						sub.Role = ""
					}
					bf.put(sub)
					live = status == "active"
				}
				for _, id := range []string{"sub_boxes", "sub_plan", "sub_boxes"} {
					bf.sync(t, id)
				}
				if got := bf.plan(t); got != plan {
					t.Errorf("%s, %v: after %q the plan is %q, want %q", mode, order, step, got, plan)
				}
				if b, _ := bf.st.BillingAccount(bf.acct.ID); b.Subscription == "sub_boxes" {
					t.Errorf("%s, %v: after %q the boxes were recorded as the plan", mode, order, step)
				}
				want := map[string]int{}
				if mode == "sold" && live {
					want["small"] = 2
				}
				if got := bf.boxes(t).granted(); !maps.Equal(got, want) {
					t.Errorf("%s, %v: after %q the places are %v, want %v", mode, order, step, got, want)
				}
				if p := bf.problems(t); mode == "sold" && len(p) > 0 {
					t.Errorf("%s, %v: after %q problems %v", mode, order, step, p)
				} else if mode != "sold" && live && len(p) != 1 {
					t.Errorf("%s, %v: after %q problems %v, want one", mode, order, step, p)
				}
			}
		}
	}
}

// A plan someone edits by hand into something else gains nothing more, keeps
// what it had, and still ends.
func TestEditedPlanGrantsNothingNew(t *testing.T) {
	for name, edit := range map[string]func(*billing.Subscription){
		"a role": func(s *billing.Subscription) { s.Role = "boxes" },
		"a box price": func(s *billing.Subscription) {
			s.Items = append(s.Items, billing.Item{ItemID: "si_x", PriceID: "price_boxsu", Quantity: 1, Currency: s.Currency})
		},
	} {
		bf := newBillingFixture(t)
		bf.sellBoxes(t)
		bf.put(bf.personalSub("sub_plan", "active", map[string]int64{"apps": 1}))
		bf.sync(t, "sub_plan")
		sub := bf.personalSub("sub_plan", "active", map[string]int64{"apps": 5})
		edit(sub)
		bf.put(sub)
		bf.sync(t, "sub_plan")
		row, _ := bf.st.AccountPlan(bf.acct.ID)
		if row.Plan != "personal" || row.Packs["apps"] != 1 || bf.boxes(t) != nil {
			t.Errorf("%s: plan row %+v, boxes %+v", name, row, bf.boxes(t))
		}
		if p := bf.problems(t); len(p) != 1 || p[0] != problemUnrecognised {
			t.Errorf("%s: problems %v", name, p)
		}
		// Put right, the problem goes and the raise counts.
		bf.put(bf.personalSub("sub_plan", "active", map[string]int64{"apps": 5}))
		bf.sync(t, "sub_plan")
		if row, _ = bf.st.AccountPlan(bf.acct.ID); row.Packs["apps"] != 5 || len(bf.problems(t)) != 0 {
			t.Errorf("%s: put right: %+v, %v", name, row, bf.problems(t))
		}
		sub = bf.personalSub("sub_plan", "canceled", nil)
		edit(sub)
		bf.put(sub)
		bf.sync(t, "sub_plan")
		if got := bf.plan(t); got != "free" {
			t.Errorf("%s: after it ended the plan is %q", name, got)
		}
	}
}

// Box prices that can't be used leave what is on record alone.
func TestBrokenBoxPricesTouchNothing(t *testing.T) {
	bf := newBillingFixture(t)
	bf.sellBoxes(t)
	bf.put(bf.boxSub("sub_boxes", "active", map[string]int64{"small": 2}))
	bf.sync(t, "sub_boxes")
	bf.srv.billing.cfg.Boxes, bf.srv.billing.cfg.BoxesBroken = nil, true
	bf.put(bf.boxSub("sub_boxes", "active", map[string]int64{"small": 5}))
	bf.sync(t, "sub_boxes")
	if b := bf.boxes(t); b.Places["small"] != 2 || len(bf.problems(t)) != 0 {
		t.Errorf("row %+v, problems %v", b, bf.problems(t))
	}
}

func TestBoxSubscriptionGoneFromTheProvider(t *testing.T) {
	bf := newBillingFixture(t)
	bf.sellBoxes(t)
	bf.put(bf.boxSub("sub_boxes", "active", map[string]int64{"small": 2}))
	bf.sync(t, "sub_boxes")
	bf.fake.Lock()
	delete(bf.fake.Subs, "sub_boxes")
	bf.fake.Unlock()
	if err := bf.srv.syncSubscription(t.Context(), "sub_boxes", billingNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b := bf.boxes(t); b.Live || len(b.granted()) != 0 {
		t.Errorf("row %+v", b)
	}
}

// The hourly pass reads a recorded box subscription once, and costs an
// account without one nothing.
func TestBoxSyncPass(t *testing.T) {
	bf := newBillingFixture(t)
	bf.sellBoxes(t)
	bf.ready(t)
	reads := func() int {
		bf.fake.Lock()
		defer bf.fake.Unlock()
		return bf.fake.CallsBy["Subscription"]
	}
	before := reads()
	bf.srv.boxSyncPass(context.Background(), billingNow, map[string]bool{})
	if n := reads() - before; n != 0 {
		t.Errorf("no boxes: %d reads", n)
	}
	bf.put(bf.boxSub("sub_boxes", "active", map[string]int64{"small": 2}))
	bf.sync(t, "sub_boxes")
	past := bf.boxSub("sub_boxes", "past_due", map[string]int64{"small": 2})
	bf.put(past)
	synced := map[string]bool{}
	bf.srv.boxSyncPass(context.Background(), billingNow.Add(time.Hour), synced)
	if b := bf.boxes(t); !b.Live || b.PeriodPaid || len(b.granted()) != 0 || !synced["sub_boxes"] {
		t.Errorf("row %+v, synced %v", b, synced)
	}
}

func TestAccountSubscribedCountsBoxes(t *testing.T) {
	bf := newBillingFixture(t)
	bf.sellBoxes(t)
	is := func() bool {
		t.Helper()
		ok, err := bf.srv.accountSubscribed(t.Context(), bf.acct.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if is() {
		t.Error("subscribed with nothing bought")
	}
	bf.put(bf.boxSub("sub_boxes", "past_due", map[string]int64{"small": 1}))
	bf.sync(t, "sub_boxes")
	if !is() {
		t.Error("boxes don't count")
	}
	bf.put(bf.boxSub("sub_boxes", "canceled", map[string]int64{"small": 1}))
	bf.sync(t, "sub_boxes")
	if is() {
		t.Error("ended boxes count")
	}
	// Something is being paid for, and the console doesn't know what.
	odd := bf.boxSub("sub_odd", "active", map[string]int64{"small": 1})
	odd.Role = "bozes"
	bf.put(odd)
	bf.sync(t, "sub_odd")
	if !is() {
		t.Error("an unrecognised live subscription doesn't count")
	}
}

// hangsUp is a provider whose caller goes away as soon as a subscription has
// been read.
type hangsUp struct {
	billing.Provider
	gone context.CancelFunc
}

func (p hangsUp) Subscription(ctx context.Context, id string) (*billing.Subscription, error) {
	sub, err := p.Provider.Subscription(ctx, id)
	p.gone()
	return sub, err
}

// A first box subscription that was read is recorded, even when the browser
// that came back from the payment has gone: no regular pass would find it.
func TestAReadBoxSubscriptionIsKeptWhenTheCallerLeaves(t *testing.T) {
	o := newBoxFixture(t)
	_, sub := o.firstBoxes(t, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o.srv.billing.cfg.Provider = hangsUp{Provider: o.srv.billing.cfg.Provider, gone: cancel}
	if err := o.srv.syncSubscription(ctx, sub, billingNow); err != nil {
		t.Logf("the rest of the sync: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("the caller never left")
	}
	o.wantPlaces(t, 2)
}
