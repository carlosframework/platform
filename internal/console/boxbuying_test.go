package console

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/plans"
)

// boxFixture is a paid account on a console that sells managed boxes.
type boxFixture struct {
	*opsFixture
	snap managedConfigSnapshot
}

func newBoxFixture(t *testing.T) *boxFixture {
	t.Helper()
	o := &boxFixture{opsFixture: newChangeFixture(t, nil)}
	o.sellBoxes(t)
	o.snap.Config = validManagedConfig()
	o.snap.Config.AccountLimit = 5
	o.snap.Config.Regions["eu-west-1"].Sizes["small"] = "t4g.small"
	o.managed()
	return o
}

// managed gives the server the fixture's managed fleet settings.
func (o *boxFixture) managed() {
	o.srv.cfg.ManagedCompute, o.srv.cfg.ManagedStorage = compute.NewFake(), fleetstore.NewFake()
	o.srv.managed.watch = &managedTestWatch{ok: true}
	o.srv.managed.snapshot, o.srv.managed.read = o.snap, true
}

func (o *boxFixture) buy(t *testing.T, ask boxAsk) (boxReply, error) {
	t.Helper()
	o.fresh()
	if ask.Confirmed && ask.Until == 0 {
		if b := o.boxes(t); b != nil {
			ask.Until = b.PeriodEnd.Unix()
		}
	}
	h, release := o.hold()
	defer release()
	return o.srv.buyBoxesLocked(h, o.ctx, o.acct, o.snap, ask, billingNow)
}

func (o *boxFixture) stop(t *testing.T) (changeReply, error) {
	t.Helper()
	o.fresh()
	h, release := o.hold()
	defer release()
	return o.srv.stopBoxesLocked(h, o.ctx, o.acct, billingNow)
}

func (o *boxFixture) boxIntent(t *testing.T) *checkoutIntent {
	t.Helper()
	ci, err := o.st.CheckoutIntentOf(o.acct.ID, billing.RoleBoxes)
	if err != nil {
		t.Fatal(err)
	}
	return ci
}

// firstBoxes buys n small boxes and pays, without the console hearing.
func (o *boxFixture) firstBoxes(t *testing.T, n int) (session, sub string) {
	t.Helper()
	r, err := o.buy(t, boxAsk{Size: "small", Places: n})
	if err != nil || r.URL == "" {
		t.Fatalf("the first purchase = %+v %v", r, err)
	}
	session = o.boxIntent(t).Session
	sub, err = o.fake.CompleteCheckout(session)
	if err != nil {
		t.Fatal(err)
	}
	return session, sub
}

// owned is firstBoxes with the console told.
func (o *boxFixture) owned(t *testing.T, n int) string {
	t.Helper()
	_, sub := o.firstBoxes(t, n)
	o.sync(t, sub)
	o.wantPlaces(t, n)
	o.reset()
	return sub
}

func (o *boxFixture) wantPlaces(t *testing.T, small int) {
	t.Helper()
	if got := o.boxes(t).granted()["small"]; got != small {
		t.Fatalf("places = %d, want %d", got, small)
	}
}

func (o *boxFixture) wantRefusal(t *testing.T, ask boxAsk, want error) {
	t.Helper()
	r, err := o.buy(t, ask)
	if !errors.Is(err, want) || r.URL != "" || r.Change != (changeReply{}) {
		t.Fatalf("reply = %+v %v, want %v", r, err, want)
	}
}

func TestBuyBoxesRefusals(t *testing.T) {
	small := boxAsk{Size: "small", Places: 1}
	for _, tc := range []struct {
		name string
		ask  boxAsk
		edit func(t *testing.T, o *boxFixture)
		want error
	}{
		{name: "sales off", edit: func(_ *testing.T, o *boxFixture) { o.srv.billing.cfg.Boxes.Sell = false }, want: errBoxesOff},
		{name: "no prices", edit: func(_ *testing.T, o *boxFixture) { o.srv.billing.cfg.Boxes = nil }, want: errBoxesOff},
		{name: "prices not checked", edit: func(_ *testing.T, o *boxFixture) { o.srv.billing.boxesReady.Store(false) }, want: errBoxesOff},
		{name: "managed fleets off", edit: func(_ *testing.T, o *boxFixture) { o.snap.Config.Enabled = false }, want: errBoxesOff},
		{name: "no cloud", edit: func(_ *testing.T, o *boxFixture) { o.srv.cfg.ManagedCompute = nil }, want: errBoxesOff},
		{name: "no storage", edit: func(_ *testing.T, o *boxFixture) { o.srv.cfg.ManagedStorage = nil }, want: errBoxesOff},
		{name: "a size with no price", ask: boxAsk{Size: "medium", Places: 1}, edit: func(_ *testing.T, o *boxFixture) {
			o.snap.Config.Regions["eu-west-1"].Sizes["medium"] = "m7g.medium"
		}, want: errBoxesOff},
		{name: "a size in no region", edit: func(_ *testing.T, o *boxFixture) {
			delete(o.snap.Config.Regions["eu-west-1"].Sizes, "small")
		}, want: errBoxesOff},
		{name: "account not allowed", edit: func(_ *testing.T, o *boxFixture) { o.snap.Config.AllowAccounts = []string{} }, want: errBoxesNotAllowed},
		{name: "an unpaid plan", edit: func(t *testing.T, o *boxFixture) {
			o.editSub("sub_1", func(s *billing.Subscription) {
				s.ProviderStatus, s.State = "incomplete", billingStateFor("incomplete")
			})
			o.sync(t, "sub_1")
		}, want: errBoxesPlan},
		{name: "a plan without fleets", edit: func(t *testing.T, o *boxFixture) {
			p := o.srv.cfg.PlanCatalog.Plans["personal"]
			p.Limits.Fleets = false
			o.srv.cfg.PlanCatalog.Plans["personal"] = p
		}, want: errBoxesPlan},
		{name: "over the account's limit", ask: boxAsk{Size: "small", Places: 6}, want: errBoxesLimit},
		{name: "a billing problem", edit: func(t *testing.T, o *boxFixture) {
			if _, err := o.st.OpenBillingProblem(o.acct.ID, "sub_x", problemUnrecognised, "test", billingNow); err != nil {
				t.Fatal(err)
			}
		}, want: errCheckoutProblem},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newBoxFixture(t)
			if tc.edit != nil {
				tc.edit(t, o)
			}
			if tc.ask.Size == "" {
				tc.ask = small
			}
			o.reset()
			o.wantRefusal(t, tc.ask, tc.want)
			if c := o.counts(); len(c) != 0 {
				t.Fatalf("the refusal made provider requests: %v", c)
			}
			if o.boxIntent(t) != nil {
				t.Fatal("the refusal left a checkout")
			}
		})
	}
}

func TestBuyFirstBoxes(t *testing.T) {
	o := newBoxFixture(t)
	r, err := o.buy(t, boxAsk{Size: "small", Places: 2})
	if err != nil || r.URL == "" {
		t.Fatalf("reply = %+v %v", r, err)
	}
	ci := o.boxIntent(t)
	if ci == nil || ci.State != intentOpen || ci.URL != r.URL || ci.Role != billing.RoleBoxes || ci.Plan != "" || ci.Currency != "usd" || ci.Packs["small"] != 2 {
		t.Fatalf("intent = %+v", ci)
	}
	if o.intent(t) != nil {
		t.Fatal("a box purchase wrote the plan's intent")
	}
	req := o.session(ci.Session).Request
	if req.Role != billing.RoleBoxes || len(req.Items) != 1 || req.Items[0] != (billing.CheckoutItem{PriceID: "price_boxsu", Quantity: 2}) {
		t.Fatalf("session = %+v", req)
	}
	// Any later request replaces it, the same one too.
	again, err := o.buy(t, boxAsk{Size: "small", Places: 2})
	if err != nil || again.URL == "" || again.URL == r.URL || o.sessions() != 2 || o.session(ci.Session).State != billing.CheckoutExpired {
		t.Fatalf("again = %+v %v with %d sessions, first %v", again, err, o.sessions(), o.session(ci.Session).State)
	}
	ci = o.boxIntent(t)
	other, err := o.buy(t, boxAsk{Size: "large", Places: 1})
	if err != nil || other.URL == r.URL || o.session(ci.Session).State != billing.CheckoutExpired {
		t.Fatalf("another = %+v %v, first session %v", other, err, o.session(ci.Session).State)
	}
	if o.boxes(t) != nil {
		t.Fatal("places before the payment")
	}
	session := o.boxIntent(t).Session
	if _, err := o.fake.CompleteCheckout(session); err != nil {
		t.Fatal(err)
	}
	back := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+session, nil)
	o.wantFlash(t, back, "ok", billingCopy["boxes.done"])
	if got := o.boxes(t).granted(); len(got) != 1 || got["large"] != 1 {
		t.Fatalf("places = %v", got)
	}
	if p := o.planRow(t); p.Plan != "personal" {
		t.Fatalf("plan = %+v", p)
	}
}

// Nothing is sold twice when the console never heard about a purchase.
func TestBuyBoxesNeverTwice(t *testing.T) {
	t.Run("a lost webhook", func(t *testing.T) {
		o := newBoxFixture(t)
		o.firstBoxes(t, 2)
		o.wantRefusal(t, boxAsk{Size: "small", Places: 2}, errBoxesSame)
		o.wantPlaces(t, 2)
		if o.sessions() != 1 {
			t.Fatalf("%d sessions", o.sessions())
		}
	})
	forget := func(t *testing.T, o *boxFixture) {
		t.Helper()
		if _, err := o.st.db.Exec(`DELETE FROM billing_box_checkout_intents`); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a restore, paid", func(t *testing.T) {
		o := newBoxFixture(t)
		o.firstBoxes(t, 2)
		forget(t, o)
		o.wantRefusal(t, boxAsk{Size: "small", Places: 1}, errBoxesFewer)
		o.wantPlaces(t, 2)
	})
	t.Run("a restore, still open", func(t *testing.T) {
		o := newBoxFixture(t)
		if _, err := o.buy(t, boxAsk{Size: "small", Places: 2}); err != nil {
			t.Fatal(err)
		}
		forget(t, o)
		o.wantRefusal(t, boxAsk{Size: "small", Places: 2}, errBoxesOpen)
		if o.sessions() != 1 {
			t.Fatalf("%d sessions", o.sessions())
		}
	})
	t.Run("paid between the two reads", func(t *testing.T) {
		o := newBoxFixture(t)
		if _, err := o.buy(t, boxAsk{Size: "small", Places: 2}); err != nil {
			t.Fatal(err)
		}
		session := o.boxIntent(t).Session
		// The change of mind expires the open session, and the buyer pays
		// it first.
		o.armOnce(billing.PreparedExpire, func(f *billingtest.Fake) {
			f.Unlock()
			defer f.Lock()
			if _, err := f.CompleteCheckout(session); err != nil {
				t.Error(err)
			}
		})
		r, err := o.buy(t, boxAsk{Size: "small", Places: 3})
		if err != nil || r.URL != "" || r.Change.Quote == nil || o.sessions() != 1 {
			t.Fatalf("reply = %+v %v with %d sessions, want a quote for one more", r, err, o.sessions())
		}
		o.wantPlaces(t, 2)
	})
}

// An open session for something else, a card or a domain, is no box purchase.
func TestOtherOpenSessionsDontBlockBoxes(t *testing.T) {
	o := newBoxFixture(t)
	o.fake.AddSession(&billingtest.Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_1", State: billing.CheckoutOpen, ExpiresAt: o.providerClock().Add(time.Hour)}})
	if r, err := o.buy(t, boxAsk{Size: "small", Places: 1}); err != nil || r.URL == "" {
		t.Fatalf("reply = %+v %v", r, err)
	}
}

func TestBuyBoxesRefusesAnUnreadProvider(t *testing.T) {
	for _, method := range []string{"CustomerCheckouts", "LiveSubscriptions"} {
		o := newBoxFixture(t)
		o.failNext(method, 1)
		if r, err := o.buy(t, boxAsk{Size: "small", Places: 1}); err == nil || r.URL != "" || o.sessions() != 0 {
			t.Errorf("%s failing: %+v %v with %d sessions", method, r, err, o.sessions())
		}
	}
}

func TestRaiseBoxes(t *testing.T) {
	more := boxAsk{Size: "small", Places: 3, From: 1, Confirmed: true}
	t.Run("a quote, then one charge", func(t *testing.T) {
		o := newBoxFixture(t)
		sub := o.owned(t, 1)
		r, err := o.buy(t, boxAsk{Size: "small", Places: 3})
		if err != nil || r.Change.Quote == nil || !r.Change.Quote.Known || r.Change.Quote.Estimate != 6000 || len(o.sent()) != 0 {
			t.Fatalf("quote = %+v %v, sent %d", r.Change.Quote, err, len(o.sent()))
		}
		if r, err = o.buy(t, more); err != nil || r.Change.Kind != "ok" {
			t.Fatalf("reply = %+v %v", r, err)
		}
		o.wantPlaces(t, 3)
		op := o.lastOp(t)
		if op.Kind != opBoxes || op.State != opApplied || op.Subscription != sub || len(o.sent()) != 1 {
			t.Fatalf("op = %+v, sent %d", op, len(o.sent()))
		}
		if body := changeBodyOf(t, op.Prepared); body.Proration != billing.ProrateNow || len(body.Items) != 1 || body.Items[0].Quantity != 3 || body.Items[0].ItemID == "" {
			t.Fatalf("change = %+v", body)
		}
		// Sent again, as by a double click, it charges nothing.
		o.wantRefusal(t, more, errBoxesSame)
	})
	t.Run("another size is a new line", func(t *testing.T) {
		o := newBoxFixture(t)
		o.owned(t, 1)
		if r, err := o.buy(t, boxAsk{Size: "large", Places: 1, Confirmed: true}); err != nil || r.Change.Kind != "ok" {
			t.Fatalf("reply = %+v %v", r, err)
		}
		if got := o.boxes(t).granted(); got["small"] != 1 || got["large"] != 1 {
			t.Fatalf("places = %v", got)
		}
		o.wantRefusal(t, boxAsk{Size: "small", Places: 5}, errBoxesLimit)
	})
	t.Run("an earlier price keeps its line", func(t *testing.T) {
		o := newBoxFixture(t)
		sub := o.owned(t, 1)
		o.editSub(sub, func(s *billing.Subscription) { s.Items[0].PriceID = "price_boxsu0" })
		if r, err := o.buy(t, boxAsk{Size: "small", Places: 3}); err != nil || r.Change.Quote == nil || r.Change.Quote.Known {
			t.Fatalf("quote = %+v %v, want one without an amount", r.Change.Quote, err)
		}
		if r, err := o.buy(t, more); err != nil || r.Change.Kind != "ok" {
			t.Fatalf("reply = %+v %v", r, err)
		}
		if items := o.sub(sub).Items; len(items) != 1 || items[0].PriceID != "price_boxsu0" || items[0].Quantity != 3 {
			t.Fatalf("items = %+v", items)
		}
		o.wantPlaces(t, 3)
	})
	t.Run("declined", func(t *testing.T) {
		o := newBoxFixture(t)
		o.owned(t, 1)
		o.fake.Lock()
		o.fake.DeclineHard = 1
		o.fake.Unlock()
		if r, err := o.buy(t, more); err != nil || r.Change.Kind != "err" {
			t.Fatalf("reply = %+v %v", r, err)
		}
		o.wantPlaces(t, 1)
	})
	t.Run("a payment that waits", func(t *testing.T) {
		o := newBoxFixture(t)
		sub := o.owned(t, 1)
		o.fake.Lock()
		o.fake.FailPayment = 1
		o.fake.Unlock()
		if _, err := o.buy(t, more); err != nil {
			t.Fatal(err)
		}
		o.wantPlaces(t, 1)
		o.wantRefusal(t, more, errBoxesOutstanding)
		if n := len(o.sent()); n != 1 {
			t.Fatalf("sent %d", n)
		}
		if err := o.fake.PayPending(sub); err != nil {
			t.Fatal(err)
		}
		o.sync(t, sub)
		o.wantPlaces(t, 3)
	})
	t.Run("a lost answer", func(t *testing.T) {
		o := newBoxFixture(t)
		o.owned(t, 1)
		o.fake.Lock()
		o.fake.LoseNextResponse = true
		o.fake.Unlock()
		if _, err := o.buy(t, more); err != nil {
			t.Fatal(err)
		}
		charges := o.invoices(billingtest.ReasonUpdate)
		o.wantRefusal(t, more, errBoxesSame)
		o.wantPlaces(t, 3)
		if n := o.invoices(billingtest.ReasonUpdate); n != 1 || charges != 1 {
			t.Fatalf("%d charges, then %d", charges, n)
		}
	})
	t.Run("a request that never arrived", func(t *testing.T) {
		o := newBoxFixture(t)
		o.owned(t, 1)
		o.fake.Lock()
		o.fake.CrashBeforeSend = true
		o.fake.Unlock()
		if _, err := o.buy(t, more); err == nil {
			t.Fatal("the crash was swallowed")
		}
		o.restart(t)
		o.srv.billing.boxesReady.Store(true)
		o.managed()
		o.wantRefusal(t, more, errBoxesOutstanding)
		if n := len(o.sent()); n != 0 {
			t.Fatalf("sent %d: a charge was sent again", n)
		}
		o.wantPlaces(t, 1)
	})
	for _, tc := range []struct {
		name string
		ask  boxAsk
		edit func(*billing.Subscription)
		want error
	}{
		{"an unpaid month", more, func(s *billing.Subscription) { s.PeriodPaid = false }, errBoxesUnpaid},
		{"set to stop", more, func(s *billing.Subscription) { s.CancelAtPeriodEnd = true }, errBoxesEnding},
		{"a payment being collected", more, func(s *billing.Subscription) { s.Collecting = true }, errBoxesOutstanding},
		{"fewer", boxAsk{Size: "small", Places: 0}, nil, errBoxesFewer},
		{"the month turned", boxAsk{Size: "small", Places: 3, From: 1, Until: 1, Confirmed: true}, nil, errBoxesChanged},
		{"the number moved", boxAsk{Size: "small", Places: 3, From: 2, Confirmed: true}, nil, errBoxesChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newBoxFixture(t)
			sub := o.owned(t, 1)
			if tc.edit != nil {
				o.editSub(sub, tc.edit)
			}
			o.wantRefusal(t, tc.ask, tc.want)
			if n := len(o.sent()); n != 0 {
				t.Fatalf("sent %d", n)
			}
		})
	}
}

func TestStopBoxes(t *testing.T) {
	for name, edit := range map[string]func(t *testing.T, o *boxFixture){
		"":          func(*testing.T, *boxFixture) {},
		"sales off": func(_ *testing.T, o *boxFixture) { o.srv.billing.cfg.Boxes.Sell = false },
		"a problem": func(t *testing.T, o *boxFixture) {
			if _, err := o.st.OpenBillingProblem(o.acct.ID, "sub_x", problemUnrecognised, "test", billingNow); err != nil {
				t.Fatal(err)
			}
		},
		"the plan ended": func(t *testing.T, o *boxFixture) {
			o.editSub("sub_1", func(s *billing.Subscription) {
				s.ProviderStatus, s.State, s.Live, s.Billable = "canceled", billingStateFor("canceled"), false, false
			})
			o.sync(t, "sub_1")
		},
	} {
		t.Run("stops/"+name, func(t *testing.T) {
			o := newBoxFixture(t)
			sub := o.owned(t, 2)
			edit(t, o)
			o.reset()
			r, err := o.stop(t)
			if err != nil || r.Kind != "ok" || !o.sub(sub).CancelAtPeriodEnd || o.sub("sub_1").CancelAtPeriodEnd {
				t.Fatalf("reply = %+v %v", r, err)
			}
			o.wantPlaces(t, 2) // paid for until the month ends
			if again, err := o.stop(t); err != nil || again != r || len(o.sent()) != 1 {
				t.Fatalf("again = %+v %v, sent %d", again, err, len(o.sent()))
			}
		})
	}
	t.Run("a lost answer", func(t *testing.T) {
		o := newBoxFixture(t)
		sub := o.owned(t, 2)
		o.fake.Lock()
		o.fake.FailBeforeDelivery = 5
		o.fake.Unlock()
		if _, err := o.stop(t); err != nil {
			t.Fatal(err)
		}
		o.fake.Lock()
		o.fake.FailBeforeDelivery = 0
		o.fake.Unlock()
		if r, err := o.stop(t); err != nil || r.Kind != "ok" || !o.sub(sub).CancelAtPeriodEnd {
			t.Fatalf("reply = %+v %v", r, err)
		}
	})
	t.Run("none", func(t *testing.T) {
		if _, err := newBoxFixture(t).stop(t); !errors.Is(err, errBoxesNone) {
			t.Fatal(err)
		}
	})
}

func TestProrateMonthly(t *testing.T) {
	start := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	for _, tc := range []struct {
		now         time.Time
		amount, qty int64
		want        int64
	}{
		{start, 2800, 1, 2800},
		{start.AddDate(0, 0, 14), 2800, 2, 2800},
		{start.AddDate(0, 0, 27), 2800, 1, 100},
		{end.Add(-time.Second), 2800, 1, 1},
		{end, 2800, 1, 0},
		{start.Add(-time.Hour), 2800, 1, 2800},
	} {
		if got := prorateMonthly(tc.amount, tc.qty, tc.now, start, end); got != tc.want {
			t.Errorf("%v: %d, want %d", tc.now, got, tc.want)
		}
	}
	if got := prorateMonthly(2800, 1, start, time.Time{}, time.Time{}); got != 0 {
		t.Errorf("no month: %d", got)
	}
}

// The doors: a first purchase goes to the payment page, more need a confirm
// page and a fresh sign-in, and stopping needs neither.
func TestBoxDoors(t *testing.T) {
	o := newBoxFixture(t)
	post := func(kv ...string) billingReply {
		t.Helper()
		form := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			form.Set(kv[i], kv[i+1])
		}
		return o.request(t, http.MethodPost, o.billingBase()+"/boxes", form)
	}
	for _, bad := range [][]string{{}, {"size", "small"}, {"size", "../x", "places", "1"}, {"size", "small", "places", "-1"}, {"size", "small", "places", "2", "confirmed", "1"}} {
		o.wantRefused(t, post(bad...), billingCopy["change.failed"])
	}
	if r := post("size", "small", "places", "1"); r.Loc == "" && r.Flash == "" && r.Status == http.StatusSeeOther || o.boxIntent(t) != nil {
		t.Fatalf("bought without a fresh sign-in: %+v", r)
	}
	o.stepUp(t)
	wantSession(t, post("size", "small", "places", "1"))
	sub, err := o.fake.CompleteCheckout(o.boxIntent(t).Session)
	if err != nil {
		t.Fatal(err)
	}
	o.sync(t, sub)

	line := fmt.Sprintf(billingCopy["boxes.confirm_line"], plans.FormatMinor("usd", 3000))
	r := post("size", "small", "places", "2")
	wantQuote(t, r, line)
	if !strings.Contains(r.Body, html.EscapeString(fmt.Sprintf(billingCopy["boxes.confirm_what"], "small", 1, 2))) || !strings.Contains(r.Body, `name="from" value="1"`) {
		t.Fatalf("confirm page:\n%s", r.Body)
	}
	until := fmt.Sprint(o.boxes(t).PeriodEnd.Unix())
	if !strings.Contains(r.Body, `name="until" value="`+until+`"`) {
		t.Fatalf("confirm page:\n%s", r.Body)
	}
	if err := o.st.ClearStepUp(o.csrf); err != nil {
		t.Fatal(err)
	}
	post("size", "small", "places", "2", "from", "1", "until", until, "confirmed", "1")
	o.wantPlaces(t, 1) // no fresh sign-in
	o.stepUp(t)
	o.wantFlash(t, post("size", "small", "places", "2", "from", "1", "until", until, "confirmed", "1"), "ok", billingCopy["boxes.done"])
	o.wantPlaces(t, 2)

	if r := o.request(t, http.MethodPost, o.billingBase()+"/boxes/stop", nil); r.Flash != "ok" || !o.sub(sub).CancelAtPeriodEnd {
		t.Fatalf("stop = %+v", r)
	}
	o.wantRefused(t, post("size", "small", "places", "3"), billingCopy["boxes.ending"])
}

// Deleting the account settles an open box checkout first.
func TestRetireExpiresABoxCheckout(t *testing.T) {
	o := newBoxFixture(t)
	o.setRenewal(t, "sub_1", false)
	if _, err := o.buy(t, boxAsk{Size: "small", Places: 1}); err != nil {
		t.Fatal(err)
	}
	h, release := o.hold()
	defer release()
	if err := o.srv.retireGateLocked(h, o.ctx, o.acct, billingNow); err != nil {
		t.Fatal(err)
	}
	if ci := o.boxIntent(t); !intentTerminal(ci) || o.session(ci.Session).State != billing.CheckoutExpired {
		t.Fatalf("intent = %+v", ci)
	}
}

// A house account's boxes carry the house coupon, as its plan does.
func TestBuyBoxesHouseCoupon(t *testing.T) {
	o := newBoxFixture(t)
	if err := o.st.SetBillingHouse(o.acct.ID, true, "op@example.com", "house", time.Now()); err != nil {
		t.Fatal(err)
	}
	if r, err := o.buy(t, boxAsk{Size: "small", Places: 1}); err == nil || r.URL != "" {
		t.Fatalf("sold without the coupon: %+v %v", r, err)
	}
	o.srv.billing.cfg.HouseCoupon = "co_house"
	if r, err := o.buy(t, boxAsk{Size: "small", Places: 1}); err != nil || r.URL == "" {
		t.Fatalf("reply = %+v %v", r, err)
	}
	if got := o.session(o.boxIntent(t).Session).Request.Coupon; got != "co_house" {
		t.Fatalf("coupon = %q", got)
	}
}

// A checkout only the provider knows about, after a restored database, keeps
// the account from being deleted.
func TestRetireFindsAForgottenBoxCheckout(t *testing.T) {
	o := newBoxFixture(t)
	o.setRenewal(t, "sub_1", false)
	if _, err := o.buy(t, boxAsk{Size: "small", Places: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.db.Exec(`DELETE FROM billing_box_checkout_intents`); err != nil {
		t.Fatal(err)
	}
	h, release := o.hold()
	defer release()
	if err := o.srv.retireGateLocked(h, o.ctx, o.acct, billingNow); !errors.Is(err, errDeleteCheckout) {
		t.Fatalf("err = %v, want %v", err, errDeleteCheckout)
	}
}

func (o *boxFixture) endPlanUnheard() {
	o.editSub("sub_1", func(s *billing.Subscription) {
		s.ProviderStatus, s.State, s.Live, s.Billable = "canceled", billing.StateEnded, false, false
	})
}

// The plan ended and the console never heard, with an earlier checkout still
// open or never sent: no payment page is answered and none is left open.
func TestAnEarlierCheckoutNeverOutlivesThePlan(t *testing.T) {
	for _, crash := range []bool{false, true} {
		o := newBoxFixture(t)
		ask := boxAsk{Size: "small", Places: 2}
		o.fake.Lock()
		o.fake.CrashBeforeSend = crash
		o.fake.Unlock()
		if _, err := o.buy(t, ask); (err != nil) != crash {
			t.Fatalf("crash %v: the first purchase = %v", crash, err)
		}
		if want := map[bool]string{false: intentOpen, true: intentCreating}[crash]; o.boxIntent(t).State != want {
			t.Fatalf("crash %v: the first checkout is %s", crash, o.boxIntent(t).State)
		}
		if crash {
			o.restart(t)
			o.srv.billing.boxesReady.Store(true)
			o.managed()
		}
		o.endPlanUnheard()
		o.wantRefusal(t, ask, errBoxesPlan)
		ci := o.boxIntent(t)
		if !intentTerminal(ci) || ci.Session != "" && o.session(ci.Session).State != billing.CheckoutExpired {
			t.Fatalf("crash %v: the checkout is still %s", crash, ci.State)
		}
	}
}

// The plan ended and the console never heard: a purchase finds out.
func TestBuyBoxesAfterAMissedPlanEnd(t *testing.T) {
	o := newBoxFixture(t)
	o.endPlanUnheard()
	o.wantRefusal(t, boxAsk{Size: "small", Places: 1}, errBoxesPlan)
	if o.sessions() != 0 {
		t.Fatal("a payment page was opened")
	}
}

// A stop that never arrived is sent before a raise is judged.
func TestALostStopBeatsARaise(t *testing.T) {
	o := newBoxFixture(t)
	sub := o.owned(t, 1)
	o.fake.Lock()
	o.fake.CrashBeforeSend = true
	o.fake.Unlock()
	if _, err := o.stop(t); err == nil {
		t.Fatal("the crash was swallowed")
	}
	o.wantRefusal(t, boxAsk{Size: "small", Places: 2, From: 1, Confirmed: true}, errBoxesEnding)
	if !o.sub(sub).CancelAtPeriodEnd || o.invoices(billingtest.ReasonUpdate) != 0 {
		t.Fatalf("subscription = %+v", o.sub(sub))
	}
}

// A charge nobody has settled blocks a new subscription after its own ended.
func TestAnUnsettledRaiseOutlivesItsSubscription(t *testing.T) {
	o := newBoxFixture(t)
	sub := o.owned(t, 1)
	o.fake.Lock()
	o.fake.CrashBeforeSend = true
	o.fake.Unlock()
	if _, err := o.buy(t, boxAsk{Size: "small", Places: 2, From: 1, Confirmed: true}); err == nil {
		t.Fatal("the crash was swallowed")
	}
	o.editSub(sub, func(s *billing.Subscription) {
		s.ProviderStatus, s.State, s.Live, s.Billable, s.PeriodPaid = "canceled", billing.StateEnded, false, false, false
	})
	before := o.sessions()
	o.wantRefusal(t, boxAsk{Size: "small", Places: 1}, errBoxesOutstanding)
	if o.sessions() != before {
		t.Fatal("a second subscription could start")
	}
	// Nor does the page offer it.
	section := o.boxesSection(t)
	if !strings.Contains(section, html.EscapeString(billingCopy["boxes.state_waiting"])) || strings.Contains(section, `/billing/boxes"`) {
		t.Fatalf("section = %s", section)
	}
}

// With our own box prices broken, a live subscription with any role may be a
// plan, so no second plan is sold.
func TestBrokenBoxPricesNeverHideAPlan(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.srv.billing.cfg.BoxesBroken = true
	sub := o.personalSub("sub_9", "active", nil)
	sub.Role = "something"
	o.put(sub)
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.already"])
	if o.sessions() != 0 {
		t.Fatal("a second plan was offered")
	}
}
