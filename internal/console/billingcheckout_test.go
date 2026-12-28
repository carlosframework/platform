package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/billingstripe"
)

// newCheckoutFixture is an ops fixture with no subscription: billing ready,
// the Fake's clocks wired, the owner signed in and the counters reset. With
// bound the account has customer cus_1; without, it has no billing row at
// all (a first purchase).
func newCheckoutFixture(t *testing.T, bound bool) *opsFixture {
	t.Helper()
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	if !bound {
		bf.acct = planAccount(t, bf.consoleFixture, 502)
	}
	o := &opsFixture{billingFixture: bf}
	o.wire()
	o.signInOwner(t)
	o.reset()
	return o
}

// billingReply is what one browser request to the server answered, with
// the flash it set.
type billingReply struct {
	Status          int
	Loc, Body       string
	Flash, FlashMsg string
}

// request sends one request as the owner straight to the current server
// (which may be a restarted one). A POST form gets the session's CSRF token.
func (o *opsFixture) request(t *testing.T, method, path string, form url.Values) billingReply {
	t.Helper()
	if o.owner == nil {
		o.signInOwner(t)
	}
	var body io.Reader
	if method == http.MethodPost {
		if form == nil {
			form = url.Values{}
		}
		form.Set("csrf", o.csrf)
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, o.ts.URL+path, body)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range o.owner.Jar.Cookies(u) {
		if ck.Name != flashCookie {
			req.AddCookie(ck)
		}
	}
	rr := httptest.NewRecorder()
	o.srv.ServeHTTP(rr, req)
	out := billingReply{Status: rr.Code, Loc: rr.Header().Get("Location"), Body: rr.Body.String()}
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == flashCookie && ck.Value != "" {
			v, _ := url.QueryUnescape(ck.Value)
			out.Flash, out.FlashMsg, _ = strings.Cut(v, "|")
		}
	}
	return out
}

func (o *opsFixture) billingBase() string { return "/a/" + o.acct.Sqid + "/billing" }

// checkout posts the buy form (or Start over) with kv as its fields.
func (o *opsFixture) checkout(t *testing.T, kv ...string) billingReply {
	t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}
	return o.request(t, http.MethodPost, o.billingBase()+"/checkout", form)
}

func (o *opsFixture) intent(t *testing.T) *checkoutIntent {
	t.Helper()
	ci, err := o.st.CheckoutIntent(o.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ci
}

func (o *opsFixture) sessions() int {
	o.fake.Lock()
	defer o.fake.Unlock()
	return len(o.fake.Sessions)
}

func (o *opsFixture) session(id string) billingtest.Session {
	o.fake.Lock()
	defer o.fake.Unlock()
	return *o.fake.Sessions[id]
}

// wantRefused is a redirect back to the billing page with an error flash.
func (o *opsFixture) wantRefused(t *testing.T, r billingReply, msg string) {
	t.Helper()
	if r.Status != http.StatusSeeOther || r.Loc != o.billingBase() || r.Flash != "err" || r.FlashMsg != msg {
		t.Fatalf("reply = %d %q flash %s:%q, want a refusal %q", r.Status, r.Loc, r.Flash, r.FlashMsg, msg)
	}
}

// wantSession is a redirect to the Fake's payment page.
func wantSession(t *testing.T, r billingReply) {
	t.Helper()
	if r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Loc, "https://checkout.example.test/c/") {
		t.Fatalf("reply = %d %q flash %s:%q, want a redirect to the payment page", r.Status, r.Loc, r.Flash, r.FlashMsg)
	}
}

// armOnce runs arm the first time a Send of kind reaches the Fake.
func (o *opsFixture) armOnce(kind string, arm func(f *billingtest.Fake)) {
	done := false
	o.fake.Lock()
	o.fake.BeforeSend = func(p billing.Prepared) error {
		if p.Kind == kind && !done {
			done = true
			o.fake.Lock()
			arm(o.fake)
			o.fake.Unlock()
		}
		return nil
	}
	o.fake.Unlock()
}

func (o *opsFixture) disarm() {
	o.fake.Lock()
	o.fake.BeforeSend = nil
	o.fake.Unlock()
}

// fakeCheckoutBody is the Fake's encoding of a Checkout create.
type fakeCheckoutBody struct {
	Customer    string                 `json:"customer"`
	AccountSqid string                 `json:"account_sqid"`
	IntentID    string                 `json:"intent_id"`
	Book        string                 `json:"book"`
	Currency    string                 `json:"currency"`
	Items       []billing.CheckoutItem `json:"items"`
	SuccessURL  string                 `json:"success_url"`
	CancelURL   string                 `json:"cancel_url"`
	Coupon      string                 `json:"coupon"`
	ExpiresAt   int64                  `json:"expires_at"`
}

func checkoutBodyOf(t *testing.T, p billing.Prepared) fakeCheckoutBody {
	t.Helper()
	var b fakeCheckoutBody
	if err := json.Unmarshal(p.Body, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// ---- starting a Checkout ----------------------------------------------------

func TestCheckoutStartsSession(t *testing.T) {
	o := newCheckoutFixture(t, true)
	r := o.checkout(t, "plan", "personal", "currency", "usd", "pack_apps", "2")
	wantSession(t, r)
	// L(all subs) for the bound customer, then the create; the list's Date is
	// the provider time for the stamp and expires_at, so no probe.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Send": 1})
	ci := o.intent(t)
	pnow := o.providerClock()
	if ci == nil || ci.State != intentOpen || ci.URL != r.Loc || ci.Plan != "personal" || ci.Currency != "usd" ||
		ci.Book != o.srv.billing.cfg.Book.Version || !reflect.DeepEqual(ci.Packs, map[string]int{"apps": 2}) {
		t.Fatalf("intent = %+v", ci)
	}
	if !ci.FirstSentAt.Equal(pnow) || !ci.ExpiresAt.Equal(pnow.Add(checkoutLifetime)) || ci.Prepared.Key != "checkout:"+ci.ID {
		t.Fatalf("stamps %v %v key %q, want provider %v", ci.FirstSentAt, ci.ExpiresAt, ci.Prepared.Key, pnow)
	}
	if sent := o.sent(); len(sent) != 1 || !reflect.DeepEqual(sent[0], ci.Prepared) {
		t.Fatalf("sent %+v, want the stored create", sent)
	}
	body := checkoutBodyOf(t, ci.Prepared)
	base := o.srv.cfg.Origin + o.billingBase()
	want := fakeCheckoutBody{Customer: "cus_1", AccountSqid: o.acct.Sqid, IntentID: ci.ID, Book: ci.Book, Currency: "usd",
		Items: []billing.CheckoutItem{{PriceID: testPriceID("example-v1/personal/usd"), Quantity: 1},
			{PriceID: testPriceID("example-v1/pack/apps/usd"), Quantity: 2}},
		SuccessURL: base + "/done?session={CHECKOUT_SESSION_ID}", CancelURL: base, ExpiresAt: pnow.Add(checkoutLifetime).Unix()}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("create body\n got %+v\nwant %+v", body, want)
	}
	// The page now offers Continue and Start over.
	page := o.request(t, http.MethodGet, o.billingBase(), nil)
	if !strings.Contains(page.Body, o.billingBase()+"/continue") || !strings.Contains(page.Body, `name="start_over" value="1"`) {
		t.Fatalf("page after checkout:\n%s", page.Body)
	}
}

// TestCheckoutTeamsIsFlat: Teams is bought at quantity 1 however many
// people the account has (#1033).
func TestCheckoutTeamsIsFlat(t *testing.T) {
	o := newCheckoutFixture(t, true)
	for i := 1; i < 13; i++ {
		if err := o.st.AddMember(o.acct.ID, fmt.Sprintf("m%d@example.com", i), RoleMember, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	wantSession(t, o.checkout(t, "plan", "community", "currency", "usd"))
	body := checkoutBodyOf(t, o.intent(t).Prepared)
	if len(body.Items) != 1 || body.Items[0] != (billing.CheckoutItem{PriceID: testPriceID("example-v1/community/usd"), Quantity: 1}) {
		t.Fatalf("13 people: items %+v, want community at 1", body.Items)
	}
}

func TestCheckoutContinueSameRequest(t *testing.T) {
	o := newCheckoutFixture(t, true)
	first := o.checkout(t, "plan", "personal", "currency", "usd")
	wantSession(t, first)
	o.reset()
	again := o.checkout(t, "plan", "personal", "currency", "usd")
	if again.Status != http.StatusSeeOther || again.Loc != first.Loc {
		t.Fatalf("same request = %d %q, want the open session %q", again.Status, again.Loc, first.Loc)
	}
	// S (none recorded) + L + 1 session read, whose Date serves the continue check.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 1})
	if o.sessions() != 1 {
		t.Fatalf("sessions = %d", o.sessions())
	}
	o.reset()
	r := o.request(t, http.MethodGet, o.billingBase()+"/continue", nil)
	if r.Status != http.StatusSeeOther || r.Loc != first.Loc {
		t.Fatalf("continue = %d %q", r.Status, r.Loc)
	}
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1})
	// Inside the last five minutes, Continue sends the buyer back instead.
	o.fake.AdvanceProvider(checkoutLifetime - 4*time.Minute)
	o.wantRefused(t, o.request(t, http.MethodGet, o.billingBase()+"/continue", nil), billingCopy["checkout.expired"])
}

func TestCheckoutStartOverReplaces(t *testing.T) {
	for _, tc := range []struct {
		name string
		kv   []string
	}{
		{"start over", []string{"plan", "personal", "currency", "usd", "start_over", "1"}},
		{"a different request", []string{"plan", "personal", "currency", "usd", "pack_apps", "3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newCheckoutFixture(t, true)
			first := o.checkout(t, "plan", "personal", "currency", "usd")
			wantSession(t, first)
			old := o.intent(t)
			o.reset()
			r := o.checkout(t, tc.kv...)
			wantSession(t, r)
			if r.Loc == first.Loc {
				t.Fatal("the old session was reused")
			}
			// S + L + 1 session read + the expiry + the new create.
			wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 1, "Send": 2})
			sent := o.sent()
			if sent[0].Kind != billing.PreparedExpire || sent[0].Key != "expire:"+old.ID {
				t.Fatalf("first send %+v, want the old intent's expiry", sent[0])
			}
			if o.session(old.Session).State != billing.CheckoutExpired {
				t.Fatal("the old session is still open")
			}
			ci := o.intent(t)
			if ci.ID == old.ID || ci.State != intentOpen || ci.URL != r.Loc {
				t.Fatalf("intent = %+v", ci)
			}
		})
	}
}

func TestCheckoutExpiryLosesToCompletion(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	o.reset()
	// The buyer pays just before the expiry arrives.
	o.fake.Lock()
	o.fake.BeforeSend = func(p billing.Prepared) error {
		if p.Kind == billing.PreparedExpire {
			if _, err := o.fake.CompleteCheckout(old.Session); err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	o.fake.Unlock()
	r := o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1")
	o.wantRefused(t, r, billingCopy["checkout.already"])
	// The read, the refused expiry, the read that decides, then the sync.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 2, "Send": 1, "Subscription": 1})
	if ci := o.intent(t); ci.ID != old.ID || ci.State != intentCompleted {
		t.Fatalf("intent = %+v", ci)
	}
	if o.plan(t) != "personal" || o.sessions() != 1 {
		t.Fatalf("plan %q sessions %d", o.plan(t), o.sessions())
	}
}

func TestCheckoutAfterCancellationWithOldRecorded(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.put(o.personalSub("sub_1", "canceled", nil))
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1, "LiveSubscriptions": 1, "Send": 1})
}

func TestCheckoutRefusesScheduledCancellation(t *testing.T) {
	o := newCheckoutFixture(t, true)
	sub := o.personalSub("sub_1", "active", nil)
	sub.CancelAtPeriodEnd = true
	o.put(sub)
	if err := o.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.already"])
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1})
	if ci := o.intent(t); ci != nil {
		t.Fatalf("an intent was written: %+v", ci)
	}
}

func TestCheckoutSeesLiveSubscriptionOnPageTwo(t *testing.T) {
	o := newCheckoutFixture(t, true)
	for i := 0; i < 150; i++ {
		o.put(o.personalSub(fmt.Sprintf("sub_a%03d", i), "canceled", nil))
	}
	o.put(o.personalSub("sub_z", "active", nil))
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.already"])
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 2, "Subscription": 1})
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Subscription != "sub_z" || o.plan(t) != "personal" {
		t.Fatalf("the live subscription was not synced: %+v", b)
	}
	if o.fake.Writes() != 0 {
		t.Fatalf("writes = %d", o.fake.Writes())
	}
}

func TestCheckoutRefusesIncompleteList(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.fake.PageSize = 1
	for i := 0; i < 11; i++ {
		o.put(o.personalSub(fmt.Sprintf("sub_a%03d", i), "canceled", nil))
	}
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.failed"])
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": billing.MaxListPages})
	if ci := o.intent(t); ci != nil {
		t.Fatalf("an intent was written: %+v", ci)
	}
}

// ---- an unclear create --------------------------------------------------------

func TestLostCreateResentInHandler(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.fake.FailBeforeDelivery = 1
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	// 1 + N x (L(c) + 1): one retry, its session list, then the same bytes.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Send": 2, "CustomerCheckouts": 1})
	sent := o.sent()
	if !reflect.DeepEqual(sent[0], sent[1]) || !reflect.DeepEqual(sent[0], o.intent(t).Prepared) {
		t.Fatalf("resent other bytes: %+v", sent)
	}
	if o.sessions() != 1 || o.intent(t).State != intentOpen {
		t.Fatalf("sessions %d intent %+v", o.sessions(), o.intent(t))
	}
}

// unresolvedCreate leaves the create and the handler's read after it with
// no answer: the intent stays creating and the provider made nothing.
func (o *opsFixture) unresolvedCreate(t *testing.T) *checkoutIntent {
	t.Helper()
	o.armOnce(billing.PreparedCheckout, func(f *billingtest.Fake) { f.HeaderlessTimeout = 2 })
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	o.disarm()
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Send": 1, "CustomerCheckouts": 1})
	ci := o.intent(t)
	if ci == nil || ci.State != intentCreating || ci.FirstSentAt.IsZero() || o.sessions() != 0 {
		t.Fatalf("intent %+v sessions %d", ci, o.sessions())
	}
	o.reset()
	return ci
}

func TestLostCreateContinuedFromThePage(t *testing.T) {
	o := newCheckoutFixture(t, true)
	ci := o.unresolvedCreate(t)
	page := o.request(t, http.MethodGet, o.billingBase(), nil)
	if !strings.Contains(page.Body, o.billingBase()+"/confirm") {
		t.Fatalf("the page offers no Confirm now:\n%s", page.Body)
	}
	if status, loc := o.confirm(t); status != http.StatusSeeOther || loc != o.billingBase() {
		t.Fatalf("confirm = %d %q", status, loc)
	}
	// F on the create: L(c), whose Date serves the gate, then the same bytes.
	wantCounts(t, o.counts(), map[string]int{"CustomerCheckouts": 1, "Send": 1})
	if sent := o.sent(); !reflect.DeepEqual(sent[0], ci.Prepared) {
		t.Fatalf("resent %+v, want the stored create", sent[0])
	}
	got := o.intent(t)
	if got.State != intentOpen || got.ID != ci.ID {
		t.Fatalf("intent = %+v", got)
	}
	page = o.request(t, http.MethodGet, o.billingBase(), nil)
	if !strings.Contains(page.Body, o.billingBase()+"/continue") {
		t.Fatalf("the page offers no Continue:\n%s", page.Body)
	}
	o.reset()
	r := o.request(t, http.MethodGet, o.billingBase()+"/continue", nil)
	if r.Status != http.StatusSeeOther || r.Loc != got.URL {
		t.Fatalf("continue = %d %q, want %q", r.Status, r.Loc, got.URL)
	}
	if o.sessions() != 1 {
		t.Fatalf("sessions = %d", o.sessions())
	}
}

// stubStripe is just enough of the provider's HTTP API for a house Checkout
// through the real adapter: the subscription and session lists, session
// creates, and the price the clock probe reads. While down it reads each
// request and drops the connection with no answer.
type stubStripe struct {
	mu           sync.Mutex
	down         bool
	downOnCreate bool
	creates      [][]byte
	sessions     []map[string]any
}

func (st *stubStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	st.mu.Lock()
	create := r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions"
	if create {
		st.creates = append(st.creates, body)
		if st.downOnCreate {
			st.down, st.downOnCreate = true, false
		}
	}
	if st.down {
		st.mu.Unlock()
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
		return
	}
	defer st.mu.Unlock()
	list := func(data []map[string]any) {
		if data == nil {
			data = []map[string]any{}
		}
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "has_more": false})
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions":
		list(nil)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions":
		list(st.sessions)
	case create:
		form, _ := url.ParseQuery(string(body))
		id := fmt.Sprintf("cs_test_%d", len(st.sessions)+1)
		exp, _ := strconv.ParseInt(form.Get("expires_at"), 10, 64)
		s := map[string]any{"id": id, "object": "checkout.session", "url": "https://checkout.stripe.com/c/pay/" + id, "status": "open",
			"customer": form.Get("customer"), "livemode": false, "currency": form.Get("currency"), "expires_at": exp,
			"metadata": map[string]string{"checkout_intent": form.Get("metadata[checkout_intent]")}}
		st.sessions = append(st.sessions, s)
		json.NewEncoder(w).Encode(s)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/prices/"):
		json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/v1/prices/"), "object": "price"})
	default:
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": "resource_missing"}})
	}
}

func TestCheckoutResendBytesSurviveConfigChange(t *testing.T) {
	o := newCheckoutFixture(t, true)
	stub := &stubStripe{downOnCreate: true}
	srv := httptest.NewServer(stub)
	defer srv.Close()
	adapter, err := billingstripe.NewProvider(billingstripe.ProviderConfig{
		SecretKey: "rk_test_census", Account: "acct_1", WebhookSecrets: []string{"whsec_test"}, PortalConfiguration: "bpc_1",
		PriceIDs: []string{testPriceID("example-v1/personal/usd")}, BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	o.srv.billing.cfg.Provider = adapter
	o.srv.billing.cfg.HouseCoupon = "co_house_a"
	if err := o.st.SetBillingHouse(o.acct.ID, true, "op@example.com", "house", time.Now()); err != nil {
		t.Fatal(err)
	}
	// The create reaches the provider and its answer is lost; the handler's
	// session list gets no answer either, so the create stays unresolved.
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	if ci := o.intent(t); ci == nil || ci.State != intentCreating {
		t.Fatalf("intent = %+v", ci)
	}
	// The house coupon is reconfigured; then Confirm now.
	stub.mu.Lock()
	stub.down = false
	stub.mu.Unlock()
	o.srv.billing.cfg.HouseCoupon = "co_house_b"
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.creates) != 2 || !bytes.Equal(stub.creates[0], stub.creates[1]) {
		t.Fatalf("creates on the wire:\n%q", stub.creates)
	}
	if !bytes.Contains(stub.creates[1], []byte("co_house_a")) || bytes.Contains(stub.creates[1], []byte("co_house_b")) {
		t.Fatalf("the resend is not the original house create: %s", stub.creates[1])
	}
	if ci := o.intent(t); ci.State != intentOpen || len(stub.sessions) != 1 {
		t.Fatalf("intent %+v sessions %d", ci, len(stub.sessions))
	}
}

func TestCreateCached500ObservedByIntentID(t *testing.T) {
	t.Run("before applying: abandoned", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.fake.Cached500Before = true
		o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.failed"])
		wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Send": 1, "CustomerCheckouts": 1})
		if ci := o.intent(t); ci.State != intentAbandoned || o.sessions() != 0 {
			t.Fatalf("intent %+v sessions %d", ci, o.sessions())
		}
	})
	t.Run("after applying: found by intent id", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.fake.Cached500After = true
		r := o.checkout(t, "plan", "personal", "currency", "usd")
		wantSession(t, r)
		wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Send": 1, "CustomerCheckouts": 1})
		if ci := o.intent(t); ci.State != intentOpen || ci.URL != r.Loc || o.sessions() != 1 {
			t.Fatalf("intent %+v sessions %d", ci, o.sessions())
		}
	})
}

func TestCreateWindowClosedNotFoundAbandoned(t *testing.T) {
	t.Run("confirm now", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.unresolvedCreate(t)
		o.fake.Elapse(checkoutLifetime + time.Minute)
		if status, _ := o.confirm(t); status != http.StatusSeeOther {
			t.Fatalf("confirm = %d", status)
		}
		wantCounts(t, o.counts(), map[string]int{"CustomerCheckouts": 1})
		if ci := o.intent(t); ci.State != intentAbandoned {
			t.Fatalf("intent = %+v", ci)
		}
	})
	t.Run("the pass", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.unresolvedCreate(t)
		o.fake.Elapse(checkoutLifetime + time.Minute)
		o.pass(billingNow)
		// The intent pass: a probe (the round has no observation yet), then
		// L(c); then discovery's list for the recently bound customer.
		wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "CustomerCheckouts": 1, "LiveSubscriptions": 1})
		if ci := o.intent(t); ci.State != intentAbandoned {
			t.Fatalf("intent = %+v", ci)
		}
	})
}

func TestCreateCrashRecovered(t *testing.T) {
	o := newCheckoutFixture(t, true)
	o.fake.CrashAfterSend = true
	r := o.checkout(t, "plan", "personal", "currency", "usd")
	if r.Status != http.StatusSeeOther || r.Loc != o.billingBase() {
		t.Fatalf("crash = %d %q", r.Status, r.Loc)
	}
	if ci := o.intent(t); ci.State != intentCreating || ci.FirstSentAt.IsZero() {
		t.Fatalf("intent after the crash = %+v", ci)
	}
	o.restart(t)
	o.reset()
	if status, _ := o.confirm(t); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	wantCounts(t, o.counts(), map[string]int{"CustomerCheckouts": 1})
	if ci := o.intent(t); ci.State != intentOpen || o.sessions() != 1 {
		t.Fatalf("intent %+v sessions %d", ci, o.sessions())
	}
}

func TestCreateRetryCountsSessionPages(t *testing.T) {
	o := newCheckoutFixture(t, true)
	for i := 0; i < 250; i++ {
		o.fake.AddSession(&billingtest.Session{CheckoutInfo: billing.CheckoutInfo{Customer: "cus_1", IntentID: fmt.Sprintf("ci_other%d", i),
			State: billing.CheckoutExpired}})
	}
	o.reset()
	o.fresh()
	o.observe()
	o.fake.FailBeforeDelivery = 2
	ci := &checkoutIntent{AccountID: o.acct.ID, ID: "ci_counted", Book: o.srv.billing.cfg.Book.Version, Plan: "personal", Currency: "usd"}
	h, release := o.hold()
	err := o.srv.createSessionLocked(h, o.ctx, o.acct, ci, billingNow)
	release()
	if err != nil || ci.State != intentOpen {
		t.Fatalf("create: %v, intent %+v", err, ci)
	}
	// 250 sessions since the intent, 2 retries: 1 + 2 x (3 + 1) == 9.
	wantCounts(t, o.counts(), map[string]int{"Send": 3, "CustomerCheckouts": 6})
}

// ---- the customer --------------------------------------------------------------

func TestCustomerCreateNoResponseResent(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fake.FailBeforeDelivery = 1
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	// No customer: no list read; one probe stamps the customer create, whose
	// answer then serves the create's stamp.
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 3})
	sent := o.sent()
	key := "customer:" + o.acct.Sqid + ":1"
	if sent[0].Key != key || !reflect.DeepEqual(sent[0], sent[1]) || sent[2].Kind != billing.PreparedCheckout {
		t.Fatalf("sent %+v", sent)
	}
	b, _ := o.st.BillingAccount(o.acct.ID)
	if b == nil || b.Customer == "" || b.CustomerAttempt != 1 || b.CustomerPrepared == nil || !reflect.DeepEqual(*b.CustomerPrepared, sent[0]) ||
		!b.CustomerFirstSentAt.Equal(o.providerClock()) {
		t.Fatalf("billing row = %+v", b)
	}
	if body := checkoutBodyOf(t, sent[2]); body.Customer != b.Customer {
		t.Fatalf("the create names customer %q, want %q", body.Customer, b.Customer)
	}
}

func TestCustomerCreateCached500NewAttempt(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fake.Cached500Before = true
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 3})
	sent := o.sent()
	if sent[0].Key != "customer:"+o.acct.Sqid+":1" || sent[1].Key != "customer:"+o.acct.Sqid+":2" {
		t.Fatalf("keys %q %q, want attempts 1 and 2", sent[0].Key, sent[1].Key)
	}
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Customer == "" || b.CustomerAttempt != 2 {
		t.Fatalf("billing row = %+v", b)
	}
}

func TestCustomerCreateWindowClosedNewAttempt(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fake.FailBeforeDelivery = 1 + handlerRetries
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	// Past the key lifetime from the first send: never resent; a new key.
	o.fake.Elapse(resendLifetime + time.Minute)
	o.reset()
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 2})
	if sent := o.sent(); sent[0].Key != "customer:"+o.acct.Sqid+":2" {
		t.Fatalf("sent %q first, want attempt 2", sent[0].Key)
	}
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Customer == "" || b.CustomerAttempt != 2 {
		t.Fatalf("billing row = %+v", b)
	}
}

// TestCustomerRecoverySpendsOneResend: a Checkout POST whose customer
// create gets no answer through every in-handler retry leaves the attempt
// stored; the next Checkout POST recovers it with one clock probe and at
// most one resend of the stored bytes (budget F), however many times that
// resend gets no answer.
func TestCustomerRecoverySpendsOneResend(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fake.FailBeforeDelivery = 1 + handlerRetries
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	b, _ := o.st.BillingAccount(o.acct.ID)
	if b == nil || b.Customer != "" || b.CustomerPrepared == nil {
		t.Fatalf("billing row = %+v, want a stored customer attempt", b)
	}
	o.reset()
	o.fake.FailBeforeDelivery = 10
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "Send": 1})
	for _, p := range o.sent() {
		if p.Key != b.CustomerPrepared.Key {
			t.Fatalf("sent %q, want only the stored attempt %q", p.Key, b.CustomerPrepared.Key)
		}
	}
}

func TestCustomerRetryCountsNoRead(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fresh()
	o.observe()
	o.fake.FailBeforeDelivery = 3
	h, release := o.hold()
	customer, err := o.srv.ensureCustomerLocked(h, o.ctx, o.acct, billingNow)
	release()
	if err != nil || customer == "" {
		t.Fatalf("customer %q, %v", customer, err)
	}
	// 3 retries, no read: 1 + N == 4 requests.
	wantCounts(t, o.counts(), map[string]int{"Send": 4})
}

// ---- expiry and Start over ---------------------------------------------------

func TestExpiryNoResponseResent(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	o.reset()
	o.fake.FailBeforeDelivery = 1
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"))
	// The read; the expiry (1 + 2N, N = 1); the new create.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 2, "Send": 3})
	sent := o.sent()
	if sent[0].Kind != billing.PreparedExpire || !reflect.DeepEqual(sent[0], sent[1]) {
		t.Fatalf("the expiry was not resent verbatim: %+v", sent)
	}
	if o.session(old.Session).State != billing.CheckoutExpired || o.intent(t).ID == old.ID {
		t.Fatal("the old session was not replaced")
	}
}

// TestExpiryRecoverySpendsOneResend: an expiry left without an answer is
// recovered by a later Start over with one read of the session and at most
// one resend of the stored bytes (budget F), however many times that resend
// gets no answer: no in-handler retries on a recovery.
func TestExpiryRecoverySpendsOneResend(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	o.fake.FailBeforeDelivery = handlerRetries + 1
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"), billingCopy["checkout.uncertain"])
	stored := o.intent(t)
	if stored.ID != old.ID || stored.State != intentOpen || stored.ExpirePrepared == nil {
		t.Fatalf("intent = %+v, want open with its expiry stored", stored)
	}
	o.reset()
	o.fake.FailBeforeDelivery = 10
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"), billingCopy["checkout.uncertain"])
	// L + the observation's session read, then F: the recovery's read and
	// one resend.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 2, "Send": 1})
	for _, p := range o.sent() {
		if p.Key != stored.ExpirePrepared.Key {
			t.Fatalf("sent %q, want only the stored expiry", p.Key)
		}
	}
}

// TestCheckoutExpiryNotResentPastItsWindow: the provider still shows the
// session open after the intent's provider-time ExpiresAt (its own expiry
// lags); an expiry whose first send got no answer is not resent outside its
// window, and Start over is refused rather than creating a second session.
func TestCheckoutExpiryNotResentPastItsWindow(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	o.fake.Lock()
	o.fake.Sessions[old.Session].ExpiresAt = old.ExpiresAt.Add(2 * time.Hour)
	o.fake.Unlock()
	o.fake.AdvanceProvider(checkoutLifetime + time.Minute)
	o.reset()
	o.fake.FailBeforeDelivery = 1
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"), billingCopy["checkout.uncertain"])
	// The read; the expiry, lost; the retry's read; no resend.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 2, "Send": 1})
	if ci := o.intent(t); ci.ID != old.ID || ci.State != intentOpen || ci.ExpirePrepared == nil || ci.ExpireFirstSentAt.IsZero() {
		t.Fatalf("intent = %+v", ci)
	}
	if o.sessions() != 1 {
		t.Fatalf("sessions = %d", o.sessions())
	}
}

// ---- passes, return and the webhook --------------------------------------------

func TestPassRightAfterCheckoutKeepsSession(t *testing.T) {
	o := newCheckoutFixture(t, true)
	first := o.checkout(t, "plan", "personal", "currency", "usd")
	wantSession(t, first)
	o.reset()
	o.pass(billingNow)
	// One session read for the open intent; discovery's list for the
	// recently bound customer. 0 writes.
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "LiveSubscriptions": 1})
	if ci := o.intent(t); ci.State != intentOpen || ci.URL != first.Loc {
		t.Fatalf("intent = %+v", ci)
	}
	if r := o.request(t, http.MethodGet, o.billingBase()+"/continue", nil); r.Loc != first.Loc {
		t.Fatalf("continue after the pass = %d %q", r.Status, r.Loc)
	}

	// A create still inside its window is the owner's to finish: the pass
	// learns provider time (one probe) and reads no sessions.
	t.Run("creating inside its window", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		ci := o.unresolvedCreate(t)
		o.fake.Elapse(10 * time.Minute)
		o.pass(billingNow)
		wantCounts(t, o.counts(), map[string]int{"ClockProbe": 1, "LiveSubscriptions": 1})
		if got := o.intent(t); got.State != intentCreating || got.ID != ci.ID {
			t.Fatalf("intent = %+v", got)
		}
	})
}

func TestPassObservesCompletedIntent(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	if _, err := o.fake.CompleteCheckout(ci.Session); err != nil {
		t.Fatal(err)
	}
	o.reset()
	o.pass(billingNow)
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "Subscription": 1})
	if got := o.intent(t); got.State != intentCompleted || o.plan(t) != "personal" {
		t.Fatalf("intent %+v plan %q", got, o.plan(t))
	}
}

func TestCompletedIntentDoesNotBlockNextPurchase(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	subID, err := o.fake.CompleteCheckout(old.Session)
	if err != nil {
		t.Fatal(err)
	}
	if r := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+old.Session, nil); r.Status != http.StatusSeeOther {
		t.Fatalf("done = %d", r.Status)
	}
	o.fake.Lock()
	s := o.fake.Subs[subID]
	s.Live, s.State, s.ProviderStatus = false, billing.StateEnded, "canceled"
	o.fake.Unlock()
	if err := o.srv.syncSubscription(context.Background(), subID, billingNow); err != nil {
		t.Fatal(err)
	}
	o.reset()
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	wantCounts(t, o.counts(), map[string]int{"Subscription": 1, "LiveSubscriptions": 1, "Send": 1})
	if ci := o.intent(t); ci.ID == old.ID || ci.State != intentOpen {
		t.Fatalf("intent = %+v", ci)
	}
}

func TestCheckoutDoneSyncs(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	if _, err := o.fake.CompleteCheckout(ci.Session); err != nil {
		t.Fatal(err)
	}
	o.reset()
	// Another account's session changes nothing here.
	if r := o.request(t, http.MethodGet, o.billingBase()+"/done?session=cs_someone_else", nil); r.Status != http.StatusSeeOther || r.Loc != o.billingBase() || r.Flash != "" {
		t.Fatalf("foreign session = %+v", r)
	}
	wantCounts(t, o.counts(), map[string]int{})
	r := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+ci.Session, nil)
	// A completed, paid return: the billing page with the success marker,
	// and the plain flash as its fallback.
	if r.Status != http.StatusSeeOther || r.Loc != o.billingBase()+"?done=checkout" || r.Flash != "ok" || r.FlashMsg != fmt.Sprintf(billingCopy["checkout.done"], "Personal") {
		t.Fatalf("done = %+v", r)
	}
	// Following it shows the success screen in the flash's place.
	page := o.request(t, http.MethodGet, r.Loc, nil)
	if page.Status != http.StatusOK || successScreen(page.Body) == "" {
		t.Fatalf("the page after the return has no success screen:\n%s", page.Body)
	}
	// 1 session read + S.
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "Subscription": 1})
	if got := o.intent(t); got.State != intentCompleted || got.ReturnedAt.IsZero() || o.plan(t) != "personal" {
		t.Fatalf("intent %+v plan %q", got, o.plan(t))
	}
}

func TestCheckoutDoneSettling(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	subID, err := o.fake.CompleteCheckout(ci.Session)
	if err != nil {
		t.Fatal(err)
	}
	o.fake.Lock()
	s := o.fake.Subs[subID]
	s.State, s.ProviderStatus = billing.StatePending, "incomplete"
	o.fake.Unlock()
	r := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+ci.Session, nil)
	if r.Status != http.StatusSeeOther || r.Loc != o.billingBase() || r.Flash != "" {
		t.Fatalf("done = %+v, want back to the page with no flash", r)
	}
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Subscription != subID || b.State != billing.StatePending {
		t.Fatalf("billing row = %+v", b)
	}
	page := o.request(t, http.MethodGet, o.billingBase(), nil)
	if !strings.Contains(page.Body, esc(billingCopy["notice.settling"])) {
		t.Fatalf("the page does not say it is settling:\n%s", page.Body)
	}
}

func TestCheckoutWebhookObservesIntent(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	if _, err := o.fake.CompleteCheckout(ci.Session); err != nil {
		t.Fatal(err)
	}
	o.reset()
	if status := billingDeliver(t, o.consoleFixture, "checkout", ci.Session, false); status != http.StatusNoContent {
		t.Fatalf("webhook = %d", status)
	}
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "Subscription": 1})
	if got := o.intent(t); got.State != intentCompleted || o.plan(t) != "personal" {
		t.Fatalf("intent %+v plan %q", got, o.plan(t))
	}
}

// ---- refusals ---------------------------------------------------------------------

func TestCheckoutRefusesOperatorRows(t *testing.T) {
	for _, source := range []string{PlanSourceOperator, PlanSourceSponsored} {
		t.Run(source, func(t *testing.T) {
			o := newCheckoutFixture(t, true)
			if _, err := o.st.SetAccountPlan(o.acct.ID, "personal", nil, source, nil, "set by hand", "op@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["notice.operator_plan"])
			wantCounts(t, o.counts(), map[string]int{})
		})
	}
	t.Run("retiring", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		if err := o.st.BeginBillingRetirement(o.acct.ID, "owner", time.Now()); err != nil {
			t.Fatal(err)
		}
		o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["billing.retiring"])
		wantCounts(t, o.counts(), map[string]int{})
	})
	t.Run("a problem", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		if _, err := o.st.OpenBillingProblem(o.acct.ID, "sub_x", problemUnrecognised, "census", time.Now()); err != nil {
			t.Fatal(err)
		}
		o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["notice.problem"])
		wantCounts(t, o.counts(), map[string]int{})
	})
}

func TestCheckoutNotReadyStartsNothing(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.srv.billing.ready.Store(false)
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.failed"])
	wantCounts(t, o.counts(), map[string]int{})
	if b, _ := o.st.BillingAccount(o.acct.ID); b != nil {
		t.Fatalf("a billing row was written: %+v", b)
	}
	if ci := o.intent(t); ci != nil {
		t.Fatalf("an intent was written: %+v", ci)
	}
}

func TestCheckoutHouseWithoutCoupon(t *testing.T) {
	o := newCheckoutFixture(t, false)
	if err := o.st.SetBillingHouse(o.acct.ID, true, "op@example.com", "house", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.failed"])
	wantCounts(t, o.counts(), map[string]int{})
	if b, _ := o.st.BillingAccount(o.acct.ID); b != nil {
		t.Fatalf("a customer create was prepared: %+v", b)
	}
	if ci := o.intent(t); ci != nil {
		t.Fatalf("an intent was written: %+v", ci)
	}
	// With a coupon configured, the create carries it.
	o.srv.billing.cfg.HouseCoupon = "co_house"
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	if body := checkoutBodyOf(t, o.intent(t).Prepared); body.Coupon != "co_house" {
		t.Fatalf("coupon = %q", body.Coupon)
	}
}

func TestCheckoutCurrencyRules(t *testing.T) {
	for _, tc := range []struct{ name, currency, msg string }{
		{"unsold", "chf", fmt.Sprintf(billingCopy["currency.refused"], "chf")},
		{"not as written", "USD", fmt.Sprintf(billingCopy["currency.refused"], "usd")},
		{"unshowable", "<b>", billingCopy["currency.refused_unshown"]},
		{"none chosen", "", billingCopy["currency.refused_unshown"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newCheckoutFixture(t, true)
			o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", tc.currency), tc.msg)
			wantCounts(t, o.counts(), map[string]int{})
		})
	}
	t.Run("fixed after the first purchase", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		b, _ := o.st.BillingAccount(o.acct.ID)
		b.Currency = "eur"
		if err := o.st.PutBillingState(*b); err != nil {
			t.Fatal(err)
		}
		o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), fmt.Sprintf(billingCopy["currency.fixed"], "eur"))
		wantCounts(t, o.counts(), map[string]int{})
		wantSession(t, o.checkout(t, "plan", "personal"))
		if body := checkoutBodyOf(t, o.intent(t).Prepared); body.Currency != "eur" || body.Items[0].PriceID != testPriceID("example-v1/personal/eur") {
			t.Fatalf("body = %+v", body)
		}
	})
}

func TestPutCheckoutIntentGuards(t *testing.T) {
	st, ids := planStore(t, "bab")
	ci := testIntent(ids["bab"], "ci_1")
	if err := st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(c *checkoutIntent){
		"plan":            func(c *checkoutIntent) { c.Plan = "business" },
		"currency":        func(c *checkoutIntent) { c.Currency = "eur" },
		"packs":           func(c *checkoutIntent) { c.Packs = map[string]int{"apps": 3} },
		"book":            func(c *checkoutIntent) { c.Book = "example-v2" },
		"first sent":      func(c *checkoutIntent) { c.FirstSentAt = c.FirstSentAt.Add(time.Minute) },
		"first sent gone": func(c *checkoutIntent) { c.FirstSentAt = time.Time{} },
	} {
		c := ci
		c.Packs = map[string]int{"apps": 2, "email": 1}
		edit(&c)
		if err := st.PutCheckoutIntent(c); err == nil {
			t.Errorf("%s: changed on the same intent", name)
		}
	}
	// The expiry's stamp is written once too.
	ci.State, ci.Session = intentOpen, "cs_1"
	ci.ExpireFirstSentAt = billingNow.Add(time.Minute)
	if err := st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	moved := ci
	moved.ExpireFirstSentAt = billingNow.Add(2 * time.Minute)
	if err := st.PutCheckoutIntent(moved); err == nil {
		t.Error("the expiry's first-send stamp moved")
	}
	// An indeterminate mark is never cleared (Invariant 8).
	ci.CreateIndeterminate, ci.ExpireIndeterminate = true, true
	if err := st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	for name, clear := range map[string]func(c *checkoutIntent){
		"create": func(c *checkoutIntent) { c.CreateIndeterminate = false },
		"expiry": func(c *checkoutIntent) { c.ExpireIndeterminate = false },
	} {
		c := ci
		clear(&c)
		if err := st.PutCheckoutIntent(c); err == nil {
			t.Errorf("the %s's indeterminate mark was cleared", name)
		}
	}
	// Terminal is final.
	ci.State = intentExpired
	if err := st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	ci.State = intentOpen
	if err := st.PutCheckoutIntent(ci); err == nil {
		t.Error("an expired intent was opened again")
	}
	if got, _ := st.CheckoutIntent(ids["bab"]); got.State != intentExpired || !got.ExpireFirstSentAt.Equal(billingNow.Add(time.Minute)) {
		t.Fatalf("stored = %+v", got)
	}
}

// ---- fix round 1: indeterminate requests and the return -------------------------

// flakyReads wraps the Fake so chosen session reads get no answer: fail is
// asked before each CustomerCheckouts, LiveSubscriptions or Checkout read, and a failed read
// never reaches the Fake (it is not counted).
type flakyReads struct {
	billing.Provider
	fail func(method string) bool
}

func (p flakyReads) CustomerCheckouts(ctx context.Context, customer string, after time.Time) ([]billing.CheckoutInfo, error) {
	if p.fail("CustomerCheckouts") {
		return nil, fmt.Errorf("%w: test read lost", billing.ErrNoResponse)
	}
	return p.Provider.CustomerCheckouts(ctx, customer, after)
}

func (p flakyReads) LiveSubscriptions(ctx context.Context, customer string) ([]string, error) {
	if p.fail("LiveSubscriptions") {
		return nil, fmt.Errorf("%w: test read lost", billing.ErrNoResponse)
	}
	return p.Provider.LiveSubscriptions(ctx, customer)
}

func (p flakyReads) Checkout(ctx context.Context, id string) (billing.CheckoutInfo, error) {
	if p.fail("Checkout") {
		return billing.CheckoutInfo{}, fmt.Errorf("%w: test read lost", billing.ErrNoResponse)
	}
	return p.Provider.Checkout(ctx, id)
}

// failNext fails the next n reads of method, then lets every read through.
func (o *opsFixture) failNext(method string, n int) {
	left := n
	o.srv.billing.cfg.Provider = flakyReads{Provider: o.fake, fail: func(m string) bool {
		if m == method && left > 0 {
			left--
			return true
		}
		return false
	}}
}

func (o *opsFixture) sentKeys() []string {
	var keys []string
	for _, p := range o.sent() {
		keys = append(keys, p.Key)
	}
	return keys
}

// TestCheckoutIndeterminateCreateNeverResent: a cached 5xx on the create,
// and the session list after it gets no answer. The create stays creating
// but indeterminate, so no later request resends it: the next observation
// decides (not found: abandoned; found: recorded).
func TestCheckoutIndeterminateCreateNeverResent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after bool
		later func(o *opsFixture, t *testing.T)
		want  string
		calls map[string]int
	}{
		{"before applying, then Confirm now", false, func(o *opsFixture, t *testing.T) { o.confirm(t) }, intentAbandoned,
			map[string]int{"CustomerCheckouts": 1}},
		{"before applying, then the pass", false, func(o *opsFixture, t *testing.T) { o.pass(billingNow) }, intentCreating,
			map[string]int{"ClockProbe": 1, "LiveSubscriptions": 1}},
		{"after applying, then Confirm now", true, func(o *opsFixture, t *testing.T) { o.confirm(t) }, intentOpen,
			map[string]int{"CustomerCheckouts": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newCheckoutFixture(t, true)
			if tc.after {
				o.fake.Cached500After = true
			} else {
				o.fake.Cached500Before = true
			}
			o.failNext("CustomerCheckouts", 1)
			o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
			ci := o.intent(t)
			if ci.State != intentCreating || !ci.CreateIndeterminate {
				t.Fatalf("intent after the cached 5xx = %+v", ci)
			}
			o.srv.billing.cfg.Provider = o.fake
			o.reset()
			tc.later(o, t)
			wantCounts(t, o.counts(), tc.calls)
			if got := o.intent(t); got.ID != ci.ID || got.State != tc.want {
				t.Fatalf("intent = %+v, want %s", got, tc.want)
			}
		})
	}
	// A later Checkout POST abandons the indeterminate create by observation
	// and starts a new intent: the old key is never sent again.
	t.Run("a later Checkout", func(t *testing.T) {
		o := newCheckoutFixture(t, true)
		o.fake.Cached500Before = true
		o.failNext("CustomerCheckouts", 1)
		o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
		old := o.intent(t)
		o.srv.billing.cfg.Provider = o.fake
		o.reset()
		wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
		if keys := o.sentKeys(); len(keys) != 1 || keys[0] == old.Prepared.Key {
			t.Fatalf("sent %v: the indeterminate create %s was resent", keys, old.Prepared.Key)
		}
	})
}

// TestCheckoutIndeterminateExpiryNeverResent: Start over's expiry gets a
// cached 5xx and the read after it gets no answer; a later Start over reads
// the session (still open) and does not resend the expiry.
func TestCheckoutIndeterminateExpiryNeverResent(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	old := o.intent(t)
	o.fake.Cached500Before = true
	reads := 0
	o.srv.billing.cfg.Provider = flakyReads{Provider: o.fake, fail: func(m string) bool {
		if m != "Checkout" {
			return false
		}
		reads++
		return reads == 2 // the read after the expiry's answer
	}}
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"), billingCopy["checkout.uncertain"])
	if ci := o.intent(t); ci.ID != old.ID || ci.State != intentOpen || !ci.ExpireIndeterminate {
		t.Fatalf("intent after the cached 5xx = %+v", ci)
	}
	o.srv.billing.cfg.Provider = o.fake
	o.reset()
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"), billingCopy["checkout.uncertain"])
	// S (none) + L + the observation + the expiry's read, which shows it open:
	// no resend.
	wantCounts(t, o.counts(), map[string]int{"LiveSubscriptions": 1, "Checkout": 2})
	// Once the session's own expiry shows in a read, the intent moves on.
	o.fake.AdvanceProvider(checkoutLifetime + time.Minute)
	o.reset()
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd", "start_over", "1"))
	for _, k := range o.sentKeys() {
		if k == "expire:"+old.ID {
			t.Fatalf("the indeterminate expiry was resent: %v", o.sentKeys())
		}
	}
}

// TestCustomerCreateCached500ThenFailureNeverResendsTheKey: the first
// attempt's cached 5xx retires it before anything else; the second attempt
// then gets no answer at all. A later Checkout resends attempt 2, never
// attempt 1's key (Risks R3).
func TestCustomerCreateCached500ThenFailureNeverResendsTheKey(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.fake.Cached500Before = true
	n := 0
	o.fake.BeforeSend = func(p billing.Prepared) error {
		if p.Kind == billing.PreparedCustomer {
			n++
			if n == 2 {
				o.fake.Lock()
				o.fake.FailBeforeDelivery = 1 + handlerRetries
				o.fake.Unlock()
			}
		}
		return nil
	}
	o.wantRefused(t, o.checkout(t, "plan", "personal", "currency", "usd"), billingCopy["checkout.uncertain"])
	o.disarm()
	k1, k2 := customerKey(o.acct.Sqid, 1), customerKey(o.acct.Sqid, 2)
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Customer != "" || b.CustomerAttempt != 2 || b.CustomerPrepared == nil || b.CustomerPrepared.Key != k2 {
		t.Fatalf("billing row = %+v", b)
	}
	o.fake.Elapse(time.Minute)
	o.reset()
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	keys := o.sentKeys()
	if len(keys) != 2 || keys[0] != k2 {
		t.Fatalf("sent %v, want attempt 2 then the Checkout", keys)
	}
	for _, k := range keys {
		if k == k1 {
			t.Fatalf("attempt 1's key was resent: %v", keys)
		}
	}
}

// TestCheckoutDoneResyncsAfterFailedSync: the session completed and was
// recorded, but the subscription sync after it failed. The return still
// reads the session and syncs its subscription, leaving the intent completed.
func TestCheckoutDoneResyncsAfterFailedSync(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	if _, err := o.fake.CompleteCheckout(ci.Session); err != nil {
		t.Fatal(err)
	}
	o.fake.BeforeSubscription = func(string) error { return errors.New("read failed") }
	o.request(t, http.MethodGet, o.billingBase()+"/continue", nil)
	o.fake.BeforeSubscription = nil
	if got := o.intent(t); got.State != intentCompleted {
		t.Fatalf("intent = %+v", got)
	}
	if b, _ := o.st.BillingAccount(o.acct.ID); b.Subscription != "" {
		t.Fatalf("the failed sync recorded %q", b.Subscription)
	}
	o.reset()
	r := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+ci.Session, nil)
	if r.Loc != o.billingBase()+"?done=checkout" || r.Flash != "ok" || r.FlashMsg != fmt.Sprintf(billingCopy["checkout.done"], "Personal") {
		t.Fatalf("done = %+v", r)
	}
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "Subscription": 1})
	if got := o.intent(t); got.State != intentCompleted || got.ReturnedAt.IsZero() || o.plan(t) != "personal" {
		t.Fatalf("intent %+v plan %q", got, o.plan(t))
	}
}

// TestCheckoutDonePendingThenPaid: the pass recorded the completed session
// while its subscription was still pending; it is paid before the owner
// returns, and the return shows it paid.
func TestCheckoutDonePendingThenPaid(t *testing.T) {
	o := newCheckoutFixture(t, true)
	wantSession(t, o.checkout(t, "plan", "personal", "currency", "usd"))
	ci := o.intent(t)
	subID, err := o.fake.CompleteCheckout(ci.Session)
	if err != nil {
		t.Fatal(err)
	}
	o.fake.Lock()
	o.fake.Subs[subID].State, o.fake.Subs[subID].ProviderStatus = billing.StatePending, "incomplete"
	o.fake.Unlock()
	o.pass(billingNow)
	if b, _ := o.st.BillingAccount(o.acct.ID); o.intent(t).State != intentCompleted || b.State != billing.StatePending {
		t.Fatalf("after the pass: intent %+v billing %+v", o.intent(t), b)
	}
	o.fake.Lock()
	o.fake.Subs[subID].State, o.fake.Subs[subID].ProviderStatus = billing.StatePaid, "active"
	o.fake.Unlock()
	o.reset()
	r := o.request(t, http.MethodGet, o.billingBase()+"/done?session="+ci.Session, nil)
	if r.Loc != o.billingBase()+"?done=checkout" || r.Flash != "ok" || r.FlashMsg != fmt.Sprintf(billingCopy["checkout.done"], "Personal") {
		t.Fatalf("done = %+v", r)
	}
	wantCounts(t, o.counts(), map[string]int{"Checkout": 1, "Subscription": 1})
	if b, _ := o.st.BillingAccount(o.acct.ID); b.State != billing.StatePaid || o.plan(t) != "personal" {
		t.Fatalf("billing %+v plan %q", b, o.plan(t))
	}
}
