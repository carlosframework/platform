package console

import (
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/billing"
)

// boxesSection is the Billing page's Boxes section, "" for none.
func (o *boxFixture) boxesSection(t *testing.T) string {
	t.Helper()
	r := o.request(t, http.MethodGet, o.billingBase(), nil)
	if r.Status != http.StatusOK {
		t.Fatalf("the billing page answered %d", r.Status)
	}
	// BOX_PAGES=<dir> keeps each page a test renders, for a look at it.
	if dir := os.Getenv("BOX_PAGES"); dir != "" {
		name := strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()) + ".html"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(r.Body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, rest, ok := strings.Cut(r.Body, `<section class="billing-boxes"`)
	if !ok {
		return ""
	}
	section, _, _ := strings.Cut(rest, `</section>`)
	return section
}

func TestBillingPageBoxes(t *testing.T) {
	const buy, stop = `/billing/boxes"`, `/billing/boxes/stop"`
	const date = "DATE" // the month's end, filled in below
	copyOf := func(key string, args ...any) string {
		if len(args) == 0 {
			return billingCopy[key]
		}
		return fmt.Sprintf(billingCopy[key], args...)
	}
	for _, tc := range []struct {
		name  string
		owned int
		edit  func(t *testing.T, o *boxFixture, sub string)
		has   []string
		not   []string
		none  bool
	}{
		{name: "none yet", has: []string{copyOf("boxes.lede"), copyOf("boxes.use_none"), copyOf("boxes.price", "$30"), buy, copyOf("boxes.buy"), "2 GB of memory"}, not: []string{stop}},
		{name: "a payment page open", edit: func(t *testing.T, o *boxFixture, _ string) {
			if _, err := o.buy(t, boxAsk{Size: "small", Places: 2}); err != nil {
				t.Fatal(err)
			}
		}, has: []string{copyOf("boxes.state_open", 2, "small boxes"), buy}, not: []string{stop}},
		{name: "paid and in use", owned: 3, edit: func(t *testing.T, o *boxFixture, _ string) {
			if err := o.reserve("one", "production", "small", 2); err != nil {
				t.Fatal(err)
			}
		}, has: []string{copyOf("boxes.use", 2, 3), copyOf("boxes.renews", date), buy, stop, copyOf("boxes.stop_hint", date),
			copyOf("boxes.stop_names", "production/box-1, production/box-2"), `value="3" min="3" max="5"`}, not: []string{copyOf("boxes.lede")}},
		{name: "not paid", owned: 1, edit: func(t *testing.T, o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.ProviderStatus, s.PeriodPaid, s.Collecting = "past_due", false, true })
			o.sync(t, sub)
		}, has: []string{copyOf("boxes.state_unpaid"), stop, copyOf("boxes.stop_hint_retrying", date)},
			not: []string{buy, copyOf("boxes.renews", date), copyOf("boxes.stop_hint", date)}},
		{name: "not paid and set to stop", owned: 1, edit: func(t *testing.T, o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.ProviderStatus, s.PeriodPaid, s.Collecting = "past_due", false, true })
			if r, err := o.stop(t); err != nil || r.Text != copyOf("boxes.stopped_retrying", billingDate(o.boxes(t).PeriodEnd)) {
				t.Fatalf("stop = %+v, %v", r, err)
			}
		}, has: []string{copyOf("boxes.state_unpaid"), copyOf("boxes.state_ending_retrying", date)},
			not: []string{buy, stop, copyOf("boxes.state_ending", date)}},
		// The first payment failed and its payment page is still open: buying
		// again replaces both.
		{name: "the first payment failed", edit: func(t *testing.T, o *boxFixture, _ string) {
			if _, err := o.buy(t, boxAsk{Size: "small", Places: 2}); err != nil {
				t.Fatal(err)
			}
			o.put(o.boxSub("sub_box", "incomplete", map[string]int64{"small": 2}))
			o.sync(t, "sub_box")
		}, has: []string{copyOf("boxes.state_open", 2, "small boxes"), copyOf("boxes.use_none"), buy, copyOf("boxes.buy")},
			not: []string{stop, copyOf("boxes.state_waiting"), copyOf("boxes.use", 0, 2)}},
		{name: "the first payment failed and its page closed", edit: func(t *testing.T, o *boxFixture, _ string) {
			o.put(o.boxSub("sub_box", "incomplete", map[string]int64{"small": 2}))
			o.sync(t, "sub_box")
		}, has: []string{copyOf("boxes.state_waiting")}, not: []string{buy, stop}},
		{name: "ended with boxes running", owned: 3, edit: func(t *testing.T, o *boxFixture, sub string) {
			if err := o.reserve("one", "production", "small", 2); err != nil {
				t.Fatal(err)
			}
			o.put(o.boxSub(sub, "canceled", map[string]int64{"small": 3}))
			o.sync(t, sub)
		}, has: []string{copyOf("boxes.state_ended"), copyOf("boxes.use_unpaid", 2), `value="2" min="1" max="5"`, buy},
			not: []string{stop, copyOf("boxes.lede"), copyOf("boxes.use", 2, 0)}},
		{name: "ended with none left", owned: 1, edit: func(t *testing.T, o *boxFixture, sub string) {
			if err := o.reserve("one", "production", "small", 1); err != nil {
				t.Fatal(err)
			}
			o.setBox(t, "production", "box-1", "terminated", "$.x", "1")
			o.put(o.boxSub(sub, "canceled", map[string]int64{"small": 1}))
			o.sync(t, sub)
		}, has: []string{copyOf("boxes.lede"), copyOf("boxes.use_none"), buy}, not: []string{stop, copyOf("boxes.state_ended")}},
		{name: "a payment waiting", owned: 1, edit: func(t *testing.T, o *boxFixture, _ string) {
			o.fake.Lock()
			o.fake.FailPayment = 1
			o.fake.Unlock()
			if _, err := o.buy(t, boxAsk{Size: "small", Places: 2, From: 1, Confirmed: true}); err != nil {
				t.Fatal(err)
			}
		}, has: []string{copyOf("boxes.state_waiting")}, not: []string{buy, stop}},
		{name: "set to stop", owned: 1, edit: func(t *testing.T, o *boxFixture, _ string) {
			if _, err := o.stop(t); err != nil {
				t.Fatal(err)
			}
		}, has: []string{copyOf("boxes.state_ending", date)}, not: []string{buy, stop}},
		{name: "an earlier price", owned: 1, edit: func(t *testing.T, o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.Items[0].PriceID = "price_boxsu0" })
			o.sync(t, sub)
		}, has: []string{copyOf("boxes.use", 0, 1), copyOf("boxes.price", "$90")}, not: []string{copyOf("boxes.price", "$30")}},
		{name: "sales off", owned: 1, edit: func(_ *testing.T, o *boxFixture, _ string) { o.srv.billing.cfg.Boxes.Sell = false },
			has: []string{copyOf("boxes.state_off"), stop}, not: []string{buy}},
		{name: "the plan ended", owned: 1, edit: func(t *testing.T, o *boxFixture, _ string) {
			o.editSub("sub_1", func(s *billing.Subscription) {
				s.ProviderStatus, s.State, s.Live, s.Billable = "canceled", billing.StateEnded, false, false
			})
			o.sync(t, "sub_1")
		}, has: []string{copyOf("boxes.state_no_plan"), stop}, not: []string{buy}},
		{name: "a member", owned: 1, edit: func(t *testing.T, o *boxFixture, _ string) {
			if _, err := o.st.db.Exec(`UPDATE memberships SET role = ? WHERE account_id = ?`, RoleMember, o.acct.ID); err != nil {
				t.Fatal(err)
			}
		}, has: []string{copyOf("boxes.use", 0, 1)}, not: []string{buy, stop}},
		{name: "none and sales off", edit: func(_ *testing.T, o *boxFixture, _ string) { o.srv.billing.cfg.Boxes.Sell = false }, none: true},
		{name: "none and not allowed", edit: func(_ *testing.T, o *boxFixture, _ string) {
			o.snap.Config.AllowAccounts = []string{}
			o.srv.managed.snapshot = o.snap
		}, none: true},
		{name: "never sold", edit: func(_ *testing.T, o *boxFixture, _ string) { o.srv.billing.cfg.Boxes = nil }, none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newPlaceFixture(t)
			sub := ""
			if tc.owned > 0 {
				sub = o.owned(t, tc.owned)
			}
			if tc.edit != nil {
				tc.edit(t, o, sub)
			}
			o.reset()
			section := o.boxesSection(t)
			if b := o.boxes(t); b != nil {
				section = strings.ReplaceAll(section, billingDate(b.PeriodEnd), date)
			}
			if c := o.counts(); len(c) != 0 {
				t.Fatalf("a page view asked the provider: %v", c)
			}
			if (section == "") != tc.none {
				t.Fatalf("section = %q", section)
			}
			for _, want := range tc.has {
				if !strings.Contains(section, want) && !strings.Contains(section, html.EscapeString(want)) {
					t.Errorf("missing %q in\n%s", want, section)
				}
			}
			for _, no := range tc.not {
				if strings.Contains(section, no) || strings.Contains(section, html.EscapeString(no)) {
					t.Errorf("has %q in\n%s", no, section)
				}
			}
		})
	}
}
