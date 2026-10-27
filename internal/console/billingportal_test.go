package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// portalSpy records the arguments of each PortalURL call and passes it on.
type portalSpy struct {
	billing.Provider
	mu    sync.Mutex
	calls []portalCall
}

type portalCall struct{ Customer, Return, Key string }

func (p *portalSpy) PortalURL(ctx context.Context, customer, returnURL, key string) (string, error) {
	p.mu.Lock()
	p.calls = append(p.calls, portalCall{customer, returnURL, key})
	p.mu.Unlock()
	return p.Provider.PortalURL(ctx, customer, returnURL, key)
}

func (p *portalSpy) all() []portalCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]portalCall(nil), p.calls...)
}

func (o *opsFixture) portal(t *testing.T) billingReply {
	t.Helper()
	return o.request(t, http.MethodPost, o.billingBase()+"/portal", nil)
}

// spyPortal puts a spy in front of the Fake.
func (o *opsFixture) spyPortal() *portalSpy {
	spy := &portalSpy{Provider: o.srv.billing.cfg.Provider}
	o.srv.billing.cfg.Provider = spy
	return spy
}

func TestPortalOpens(t *testing.T) {
	o := newChangeFixture(t, map[string]int64{"apps": 1})
	spy := o.spyPortal()
	o.stepUp(t)
	o.reset()
	r := o.portal(t)
	if r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Loc, "https://billing.example.test/portal/cus_1/") {
		t.Fatalf("portal = %d %q, want a 303 to the provider's portal", r.Status, r.Loc)
	}
	calls := spy.all()
	if len(calls) != 1 {
		t.Fatalf("PortalURL calls = %v, want 1", calls)
	}
	c := calls[0]
	if want := o.srv.cfg.Origin + o.billingBase(); c.Customer != "cus_1" || c.Return != want {
		t.Fatalf("call = %+v, want customer cus_1 and return %s", c, want)
	}
	if !strings.HasPrefix(c.Key, "portal:cus_1:") || len(c.Key) <= len("portal:cus_1:") {
		t.Fatalf("idempotency key = %q, want portal:cus_1:<nonce>", c.Key)
	}
	// The nonce is fresh per request: a second open sends a different key.
	if r := o.portal(t); r.Status != http.StatusSeeOther {
		t.Fatalf("second portal = %d", r.Status)
	}
	calls = spy.all()
	if len(calls) != 2 || calls[0].Key == calls[1].Key {
		t.Fatalf("keys = %v, want two different keys", calls)
	}
	// Opening the portal writes nothing locally.
	if n := len(o.ops(t)); n != 0 {
		t.Fatalf("the portal wrote %d operations", n)
	}
}

func TestPortalGates(t *testing.T) {
	// A member is not an owner: the unrouted 404.
	o := newChangeFixture(t, nil)
	spy := o.spyPortal()
	if err := o.st.AddMember(o.acct.ID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	kim := newBrowser(t)
	o.setUser("kim@keymail.dev")
	signUp(t, o.consoleFixture, kim, "code-kim-portal")
	if status, _, _ := postForm(t, kim, o.ts.URL+o.billingBase()+"/portal", url.Values{"csrf": {sessionToken(t, o.consoleFixture, kim)}}); status != http.StatusNotFound {
		t.Fatalf("member = %d, want 404", status)
	}
	// No CSRF: 403.
	if status := httpPostNoCSRF(t, o, o.billingBase()+"/portal", url.Values{}); status != http.StatusForbidden {
		t.Fatalf("no csrf = %d, want 403", status)
	}
	// Stale sign-in proof: the step-up gate, no provider call.
	r := o.portal(t)
	if r.Status != http.StatusSeeOther {
		t.Fatalf("stale auth = %d %q, want a 303 to the step-up", r.Status, r.Loc)
	}
	loc, err := url.Parse(r.Loc)
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	if loc.Path != "/oauth/authorize" || q.Get("prompt") != "login" || q.Get("max_age") != "300" ||
		q.Get("redirect_uri") != o.srv.cfg.Origin+"/auth/stepup/callback" || q.Get("client_id") != o.srv.cfg.Origin {
		t.Fatalf("stale auth redirect = %q, want the identity provider's step-up authorize URL returning to /auth/stepup/callback", r.Loc)
	}
	// Not ready: portal.failed, no call.
	o.stepUp(t)
	o.srv.billing.ready.Store(false)
	o.wantFlash(t, o.portal(t), "err", billingCopy["portal.failed"])
	o.srv.billing.ready.Store(true)
	// No bound customer: portal.none, no call.
	if _, err := o.st.db.Exec(`UPDATE billing_accounts SET customer = '' WHERE account_id = ?`, o.acct.ID); err != nil {
		t.Fatal(err)
	}
	o.wantFlash(t, o.portal(t), "err", billingCopy["portal.none"])
	if got := spy.all(); len(got) != 0 {
		t.Fatalf("PortalURL called %v through the gates", got)
	}
	// A provider error flashes portal.failed.
	if _, err := o.st.db.Exec(`UPDATE billing_accounts SET customer = 'cus_1' WHERE account_id = ?`, o.acct.ID); err != nil {
		t.Fatal(err)
	}
	o.fake.Lock()
	o.fake.Err = billing.ErrNoResponse
	o.fake.Unlock()
	o.wantFlash(t, o.portal(t), "err", billingCopy["portal.failed"])
	// Billing off: 404.
	o.srv.billing = nil
	if r := o.portal(t); r.Status != http.StatusNotFound {
		t.Fatalf("billing off = %d, want 404", r.Status)
	}
}
