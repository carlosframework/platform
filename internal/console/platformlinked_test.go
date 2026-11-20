package console

// Platform accounts keep their customers (platform accounts plan, Task 9):
// a platform account is never deleted while it has a live customer or a
// pending mint, a person cannot delete a linked account in the browser
// (decision D11), and deletion and customer creation are serialized by the
// platform lifecycle lock in the order lifecycle -> account/plan -> billing
// hold (Astra r1-3, r2-1, r3-2).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

// ---- fixtures -----------------------------------------------------------------

// lockEv is one lifetimeLockHook event.
type lockEv struct{ kind, key, event string }

// recordLocks installs lifetimeLockHook for the test, sending every event
// whose key is one of keys (all of them when keys is empty) to the returned
// channel. A full channel fails the test rather than blocking a lock.
func recordLocks(t *testing.T, keys ...string) <-chan lockEv {
	t.Helper()
	ch := make(chan lockEv, 4096)
	var dropped sync.Once
	h := func(kind, key, event string) {
		if len(keys) > 0 && !slices.Contains(keys, key) {
			return
		}
		select {
		case ch <- lockEv{kind, key, event}:
		default:
			dropped.Do(func() { t.Errorf("lock event channel full: %s %s %s dropped", kind, key, event) })
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	return ch
}

// drainLocks discards every event already recorded.
func drainLocks(ch <-chan lockEv) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// waitLock reads events until want arrives, failing at the guard.
func waitLock(t *testing.T, ch <-chan lockEv, guard <-chan time.Time, want lockEv, what string) {
	t.Helper()
	for {
		select {
		case ev := <-ch:
			if ev == want {
				return
			}
		case <-guard:
			t.Fatalf("guard timer: %s never came (%v)", what, want)
		}
	}
}

// waitOrGuard waits for ch to close or yield, failing at the guard.
func waitOrGuard[T any](t *testing.T, ch <-chan T, guard <-chan time.Time, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-guard:
		t.Fatalf("guard timer: %s", what)
	}
	var zero T
	return zero
}

// seamGate is a test seam that blocks its first caller until released.
// It opens itself when the test ends, so a failing test never leaves a
// request blocked in it (the fixture's server close would wait on it).
type seamGate struct {
	once, opened sync.Once
	entered      chan struct{}
	release      chan struct{}
}

func newGate(t *testing.T) *seamGate {
	g := &seamGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

// open releases the blocked caller, once.
func (g *seamGate) open() { g.opened.Do(func() { close(g.release) }) }

func (g *seamGate) block() {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
}

// freshOwner signs addr in through a browser and records a fresh sign-in
// proof for the session, so a gated POST runs in one request. It returns
// the browser and its CSRF token (the raw session).
func freshOwner(t *testing.T, fx *consoleFixture, addr, code string) (*http.Client, string) {
	t.Helper()
	c := newBrowser(t)
	fx.setUser(addr)
	signUp(t, fx, c, code)
	csrf := sessionToken(t, fx, c)
	if err := fx.st.RecordStepUp(csrf, addr, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	return c, csrf
}

// browserDelete is the browser's Delete account straight through
// ServeHTTP with c's cookies. It takes no *testing.T, so a goroutine may
// make it, and it never waits on the test server's connections.
func browserDelete(srv *Server, base string, c *http.Client, csrf, sqid, confirm string) billingReply {
	form := url.Values{"csrf": {csrf}, "confirm": {confirm}}
	req := httptest.NewRequest(http.MethodPost, base+"/a/"+sqid+"/delete", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(base)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name != flashCookie {
			req.AddCookie(ck)
		}
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	out := billingReply{Status: rr.Code, Loc: rr.Header().Get("Location"), Body: rr.Body.String()}
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == flashCookie && ck.Value != "" {
			v, _ := url.QueryUnescape(ck.Value)
			out.Flash, out.FlashMsg, _ = strings.Cut(v, "|")
		}
	}
	return out
}

// wantRefusedDelete is the settings page with the refusal's flash.
func wantRefusedDelete(t *testing.T, r billingReply, sqid, msg string) {
	t.Helper()
	if r.Status != http.StatusSeeOther || r.Loc != "/a/"+sqid+"/settings" || r.Flash != "err" || r.FlashMsg != msg {
		t.Fatalf("delete = %d %q flash %s:%q, want the refusal %q", r.Status, r.Loc, r.Flash, r.FlashMsg, msg)
	}
}

// wantLive fails unless the account's row is live and its manifest is not
// a tombstone.
func wantLive(t *testing.T, fx *consoleFixture, sqid string) {
	t.Helper()
	if a, err := fx.st.AccountBySqid(sqid); err != nil || a == nil {
		t.Fatalf("account %s: %+v %v, want it live", sqid, a, err)
	}
	if m := readManifest(t, fx.rel, sqid); m.Deleted() {
		t.Fatalf("account %s's manifest was tombstoned", sqid)
	}
}

// deletablePlatform is a platform account (planAccount id) with its
// manifest in the bucket, granted up to 5 customers on plans, and its
// platform credential.
func deletablePlatform(t *testing.T, fx *consoleFixture, id int64, plans ...string) (*Account, string) {
	t.Helper()
	p := planAccount(t, fx, id)
	if err := WriteAccountManifest(context.Background(), fx.rel, p.ID, p.Sqid, p.Name, p.CreatedAt); err != nil {
		t.Fatal(err)
	}
	grantPlatformAccount(t, fx, p.Sqid, 5, plans...)
	return p, platformToken(t, fx, p.ID, "cms")
}

// ---- linkedPlatform ------------------------------------------------------------

func TestLinkedPlatformNamesThePlatform(t *testing.T) {
	fx := newConsoleFixture(t)
	p, tok := deletablePlatform(t, fx, 501)
	ctx := context.Background()
	if got, err := fx.srv.linkedPlatform(ctx, p); err != nil || got != nil {
		t.Fatalf("linkedPlatform of an unlinked account = %+v %v, want nil", got, err)
	}
	status, out, raw := createCustomer(t, fx.ts.URL, p.Sqid, tok, map[string]any{"name": "shop"})
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	cust, err := fx.st.AccountBySqid(customerIn(t, out)["account"].(string))
	if err != nil || cust == nil {
		t.Fatal(cust, err)
	}
	got, err := fx.srv.linkedPlatform(ctx, cust)
	if err != nil || got == nil || got.ID != p.ID || got.Sqid != p.Sqid || got.Name != p.Name {
		t.Fatalf("linkedPlatform of the customer = %+v %v, want %+v", got, err, p)
	}

	// A link to a platform this console has no live row for is still a
	// link: the platform's sqid, nothing else.
	orphan := testAccountID()
	if _, err := fx.st.EnsureLinkedAccount(orphan, domains.Sqid(orphan), "orphan", "zzzz", "", strings.Repeat("ef", 16), time.Now()); err != nil {
		t.Fatal(err)
	}
	o, err := fx.st.AccountBySqid(domains.Sqid(orphan))
	if err != nil || o == nil {
		t.Fatal(o, err)
	}
	if got, err := fx.srv.linkedPlatform(ctx, o); err != nil || got == nil || got.Sqid != "zzzz" || got.ID != 0 || got.Name != "" {
		t.Fatalf("linkedPlatform of an orphan = %+v %v, want only the sqid zzzz", got, err)
	}
}

// ---- deletion refusals ---------------------------------------------------------

func TestPlatformAccountDeletionRefusedWithCustomers(t *testing.T) {
	fx := newConsoleFixture(t)
	p, tok := deletablePlatform(t, fx, 501)
	if status, _, raw := createCustomer(t, fx.ts.URL, p.Sqid, tok, map[string]any{"name": "shop"}); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	c, csrf := freshOwner(t, fx, "owner"+p.Sqid+"@example.com", "code-delete-platform")
	r := browserDelete(fx.srv, fx.ts.URL, c, csrf, p.Sqid, p.Name)
	wantRefusedDelete(t, r, p.Sqid, platformCopy["delete.platform_has_customers"])
	wantLive(t, fx, p.Sqid)

	// A pending mint alone holds a platform too.
	q, _ := deletablePlatform(t, fx, 520) // clear of the ids the bucket mints next
	if err := fx.st.ReservePlatformMint(context.Background(), PendingMint{MintID: strings.Repeat("ab", 16), Platform: q.Sqid,
		Ref: "4812", Name: "cafe", By: "service:" + q.Sqid + "/cms", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	c, csrf = freshOwner(t, fx, "owner"+q.Sqid+"@example.com", "code-delete-pending")
	r = browserDelete(fx.srv, fx.ts.URL, c, csrf, q.Sqid, q.Name)
	wantRefusedDelete(t, r, q.Sqid, platformCopy["delete.platform_has_customers"])
	wantLive(t, fx, q.Sqid)
}

func TestLinkedAccountBrowserDeletionRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	p, tok := deletablePlatform(t, fx, 501)
	status, out, raw := createCustomer(t, fx.ts.URL, p.Sqid, tok, map[string]any{"name": "shop"})
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	sqid := customerIn(t, out)["account"].(string)
	cust, err := fx.st.AccountBySqid(sqid)
	if err != nil || cust == nil {
		t.Fatal(cust, err)
	}
	// A console member who owns the customer (as a claim would make one).
	if err := fx.st.AddMember(cust.ID, "claimer@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, csrf := freshOwner(t, fx, "claimer@example.com", "code-delete-linked")
	r := browserDelete(fx.srv, fx.ts.URL, c, csrf, sqid, "shop")
	wantRefusedDelete(t, r, sqid, fmt.Sprintf(platformCopy["delete.linked"], p.Name))
	wantLive(t, fx, sqid)
}

// ---- deletion and creation, serialized (Astra r1-3) ----------------------------

// TestPlatformDeletionWaitsForAnInFlightCreate: creation first. The create
// holds the platform lifecycle lock with its pending mint written; the
// owner's delete waits for it, then sees the customer and refuses.
func TestPlatformDeletionWaitsForAnInFlightCreate(t *testing.T) {
	fx := newConsoleFixture(t)
	p, tok := deletablePlatform(t, fx, 501)
	c, csrf := freshOwner(t, fx, "owner"+p.Sqid+"@example.com", "code-wait-create")
	events := recordLocks(t, p.Sqid)
	g := newGate(t)
	fx.srv.platformMintStep = func(step string) error {
		if step == "mint" {
			g.block()
		}
		return nil
	}
	guard := time.NewTimer(10 * time.Second)
	defer guard.Stop()

	type reply struct {
		status int
		raw    string
		err    error
	}
	created := make(chan reply, 1)
	go func() {
		status, _, raw, err := callJSON(http.MethodPost, platformCustomersURL(fx.ts.URL, p.Sqid), tok, map[string]any{"name": "shop", "ref": "4812"})
		created <- reply{status, raw, err}
	}()
	waitOrGuard(t, g.entered, guard.C, "the create never reached its mint")
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 1 {
		t.Fatalf("pending mints %+v, want the in-flight create's", pm)
	}
	drainLocks(events) // the create's own

	deleted := make(chan billingReply, 1)
	go func() { deleted <- browserDelete(fx.srv, fx.ts.URL, c, csrf, p.Sqid, p.Name) }()
	waitLock(t, events, guard.C, lockEv{"platform", p.Sqid, lockWaiting}, "the delete waiting on the platform lock")
	select {
	case r := <-deleted:
		t.Fatalf("the delete answered %+v while the create held the platform lock", r)
	default:
	}
	g.open()

	if r := waitOrGuard(t, created, guard.C, "the create never answered"); r.err != nil || r.status != http.StatusCreated {
		t.Fatalf("create = %d %s %v, want 201", r.status, r.raw, r.err)
	}
	r := waitOrGuard(t, deleted, guard.C, "the delete never answered")
	wantRefusedDelete(t, r, p.Sqid, platformCopy["delete.platform_has_customers"])
	wantLive(t, fx, p.Sqid)

	// A fresh start reaps nothing: the platform and its customer stay.
	if _, err := MaterializeAccounts(context.Background(), fx.rel, fx.st); err != nil {
		t.Fatal(err)
	}
	wantLive(t, fx, p.Sqid)
	customers, err := fx.st.LinkedCustomers(context.Background(), p.Sqid)
	if err != nil || len(customers) != 1 || customers[0].Ref != "4812" {
		t.Fatalf("customers after materialize %+v %v, want shop", customers, err)
	}
	wantLive(t, fx, customers[0].Sqid)
}

// TestCreateWaitsForAnInFlightPlatformDeletion: deletion first. The
// deletion holds the lock with its checks passed; a create waits for it and
// then finds the platform gone, writing nothing.
func TestCreateWaitsForAnInFlightPlatformDeletion(t *testing.T) {
	fx := newConsoleFixture(t)
	p, tok := deletablePlatform(t, fx, 501)
	c, csrf := freshOwner(t, fx, "owner"+p.Sqid+"@example.com", "code-wait-delete")
	events := recordLocks(t, p.Sqid)
	g := newGate(t)
	fx.srv.deleteBeforeTombstone = g.block
	guard := time.NewTimer(10 * time.Second)
	defer guard.Stop()

	deleted := make(chan billingReply, 1)
	go func() { deleted <- browserDelete(fx.srv, fx.ts.URL, c, csrf, p.Sqid, p.Name) }()
	waitOrGuard(t, g.entered, guard.C, "the delete never reached its tombstone")
	drainLocks(events) // the delete's own

	type reply struct {
		status int
		raw    string
		err    error
	}
	created := make(chan reply, 1)
	go func() {
		status, _, raw, err := callJSON(http.MethodPost, platformCustomersURL(fx.ts.URL, p.Sqid), tok, map[string]any{"name": "shop", "ref": "4812"})
		created <- reply{status, raw, err}
	}()
	waitLock(t, events, guard.C, lockEv{"platform", p.Sqid, lockWaiting}, "the create waiting on the platform lock")
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 0 {
		t.Fatalf("pending mints %+v while the delete held the lock, want none", pm)
	}
	g.open()

	r := waitOrGuard(t, deleted, guard.C, "the delete never answered")
	if r.Status != http.StatusSeeOther || r.Flash != "ok" || !strings.HasPrefix(r.FlashMsg, "Deleted") {
		t.Fatalf("delete = %+v, want deleted", r)
	}
	if a, _ := fx.st.AccountBySqid(p.Sqid); a != nil {
		t.Fatal("the platform survived its deletion")
	}
	if m := readManifest(t, fx.rel, p.Sqid); !m.Deleted() {
		t.Fatal("the platform's manifest was not tombstoned")
	}
	cr := waitOrGuard(t, created, guard.C, "the create never answered")
	if cr.err != nil || cr.status != http.StatusNotFound || cr.raw != "404 page not found\n" {
		t.Fatalf("create after the deletion = %d %q %v, want the stdlib 404", cr.status, cr.raw, cr.err)
	}
	if ms := platformManifests(t, fx.rel, p.Sqid); len(ms) != 0 {
		t.Fatalf("customer manifests %+v, want none", ms)
	}
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 0 {
		t.Fatalf("pending mints %+v, want none", pm)
	}
}

// ---- lock order (Astra r2-1, r3-2) ---------------------------------------------

// buyWorld is a billing-on console with plans on, the domain-buy tests'
// fake billing and registrar, and an EMPTY account 501 that deletion can
// retire: its manifest is in the bucket, renewal is stopped (synced), and
// its owner is signed in with a fresh sign-in proof.
func buyWorld(t *testing.T) *opsFixture {
	t.Helper()
	previousPage := pageDomainPurchase
	pageDomainPurchase = func(context.Context, string, string, string) error { return nil }
	t.Cleanup(func() { pageDomainPurchase = previousPage })
	reg := registrartest.New()
	reg.BalanceMoney = registrar.Money{Currency: "usd", Minor: 100000}
	reg.Available["shop.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	zone := zonehosttest.New("ns1.carloku.test", "ns2.carloku.test", "ns3.carloku.test", "ns4.carloku.test")
	bf := newBillingFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.Registrar, c.ZoneHost = reg, zone
		c.EdgeIPs = []string{"192.0.2.10"}
		c.DomainCatalog = &domainreg.Catalog{Version: "test", DailyCap: 3, TLDs: map[string]domainreg.TLD{"com": {
			Register: map[string]int64{"usd": 1500}, MaxCost: registrar.Money{Currency: "usd", Minor: 1000}}}}
	}})
	if bf.srv.cfg.PlanCatalog == nil {
		t.Fatal("the billing fixture has no plan catalog: planLock would take nothing")
	}
	bf.srv.billing.ready.Store(true)
	bf.srv.consoleMail = &fakeConsoleMail{ready: true}
	bf.srv.sendFederated = nil
	o := &opsFixture{billingFixture: bf}
	o.wire()
	sub := bf.personalSub("sub_1", "active", nil)
	sub.CancelAtPeriodEnd = true // renewal stopped, so retirement does not refuse
	bf.put(sub)
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.deletable(t)
	o.signInOwner(t)
	o.stepUp(t)
	o.reset()
	return o
}

// createAppThroughCLI is `carlos apps create` on the account, through the
// CLI door (handleAPICreateApp takes planLock).
func createAppThroughCLI(t *testing.T, fx *consoleFixture, acct *Account, app string) {
	t.Helper()
	tok := serviceToken(t, fx.st, acct.ID, "ci-"+app, "", svcrole.Publish)
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+acct.Sqid+"/new", map[string]any{"name": app}, tok)
	if status/100 != 2 {
		t.Fatalf("CLI create %s/%s = %d %v", acct.Sqid, app, status, out)
	}
	if has, err := fx.st.HasAppIn(acct.ID, app); err != nil || !has {
		t.Fatalf("app %s after the CLI create: %v %v", app, has, err)
	}
}

// attachBuyRegistry gives the buy world's app its route, as the purchase
// tests do.
func attachBuyRegistry(t *testing.T, o *opsFixture, app string) {
	t.Helper()
	o.srv.cfg.Registry = attachRegistry(t, registry.Route{Host: "app.example.test", Account: o.acct.Sqid, App: app,
		Kind: "static", Status: "ready", Channel: "canary/live"})
}

type purchaseResult struct {
	p   *DomainPurchase
	ref *doorRefusal
}

// TestDeletionAndDomainPurchaseDoNotDeadlock is the reviewer's interleaving
// (Astra r2-1, r3-2): a deletion holding the lifecycle lock and the billing
// hold, a purchase holding the account lock and waiting on the billing
// hold. The deletion takes no account lock, so it refuses (the account now
// holds an app) and releases the billing hold, and the purchase finishes.
func TestDeletionAndDomainPurchaseDoNotDeadlock(t *testing.T) {
	for i := range 20 {
		t.Run(fmt.Sprint(i), func(t *testing.T) { deletionMeetsPurchase(t) })
		if t.Failed() {
			return
		}
	}
}

func deletionMeetsPurchase(t *testing.T) {
	o := buyWorld(t)
	sqid := o.acct.Sqid
	events := recordLocks(t, sqid)
	g := newGate(t)
	o.srv.deleteNowEnter = g.block
	guard := time.NewTimer(10 * time.Second)
	defer guard.Stop()

	// 1. The deletion passes its first checks (the account is empty) and
	// blocks holding the lifecycle lock and the billing hold.
	deleted := make(chan billingReply, 1)
	go func() { deleted <- browserDelete(o.srv, o.ts.URL, o.owner, o.csrf, sqid, o.acct.Name) }()
	waitOrGuard(t, g.entered, guard.C, "step 1: the deletion never reached deleteAccountNow")
	drainLocks(events)

	// 2. An app is created through the CLI door: planLock is the account
	// lock, which the deletion does not hold.
	createAppThroughCLI(t, o.consoleFixture, o.acct, "kass")
	attachBuyRegistry(t, o, "kass")
	drainLocks(events)

	// 3. A domain purchase for that app takes the account lock and waits on
	// the billing hold.
	bought := make(chan purchaseResult, 1)
	go func() {
		p, _, ref := startQuotedPurchase(o.srv, context.Background(), o.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
		bought <- purchaseResult{p, ref}
	}()
	waitLock(t, events, guard.C, lockEv{"account", sqid, lockHeld}, "step 3: the purchase holding the account lock")
	waitLock(t, events, guard.C, lockEv{"billing", sqid, lockWaiting}, "step 3: the purchase waiting on the billing hold")

	// 4. Released, the deletion's re-check sees the app and refuses without
	// ever waiting on the account lock; its deferred release frees the
	// billing hold.
	g.open()
	var r billingReply
	for done := false; !done; {
		select {
		case ev := <-events:
			if ev.kind == "account" && ev.event == lockWaiting {
				t.Fatalf("step 4: the deletion waited on the account lock (%v)", ev)
			}
		case r = <-deleted:
			done = true
		case <-guard.C:
			t.Fatal("guard timer: step 4: the deletion never answered (deadlock)")
		}
	}
	wantRefusedDelete(t, r, sqid, deletionAdvice(fmt.Errorf("console: still holds %d app(s)", 1)))
	wantLive(t, o.consoleFixture, sqid)
	if o.retiring(t) {
		t.Fatal("step 4: a refused deletion left the account retiring")
	}

	// 5. The purchase takes the billing hold and finishes with the fake
	// billing's answer.
	res := waitOrGuard(t, bought, guard.C, "step 5: the purchase never finished (deadlock)")
	if res.ref != nil || res.p == nil || res.p.State != PurchaseAwaitingPayment {
		t.Fatalf("step 5: purchase = %+v %+v, want a checkout awaiting payment", res.p, res.ref)
	}
}

// lockOrderChecker follows platform, account and billing holds per key and
// fails on a wait for a lock earlier in the order while a later one is
// held on the same key. It records each nesting it sees, so a test can
// show it watched the pairs it meant to.
type lockOrderChecker struct {
	t       *testing.T
	mu      sync.Mutex
	held    map[string]map[string]int // key -> kind -> holds
	nesting map[string]bool           // "outer>inner key"
}

var lockRank = map[string]int{"platform": 0, "account": 1, "billing": 2}

func (c *lockOrderChecker) see(kind, key, event string) {
	rank, ok := lockRank[kind]
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.held[key]
	if h == nil {
		h = map[string]int{}
		c.held[key] = h
	}
	switch event {
	case lockWaiting:
		for other, n := range h {
			if n > 0 && lockRank[other] > rank {
				c.t.Errorf("lock order: waiting on %s %s while holding %s (order is platform, account, billing)", kind, key, other)
			}
		}
	case lockHeld:
		for other, n := range h {
			if n > 0 {
				c.nesting[other+">"+kind+" "+key] = true
			}
		}
		h[kind]++
	case lockReleased:
		h[kind]--
	}
}

func TestLockOrderLifecycleAccountBilling(t *testing.T) {
	o := buyWorld(t)
	checker := &lockOrderChecker{t: t, held: map[string]map[string]int{}, nesting: map[string]bool{}}
	h := checker.see
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	ctx := context.Background()

	// A customer create: the lifecycle lock alone.
	p, ptok := deletablePlatform(t, o.consoleFixture, 502, "free")
	if status, _, raw := createCustomer(t, o.ts.URL, p.Sqid, ptok, map[string]any{"name": "shop", "ref": "4812"}); status != http.StatusCreated {
		t.Fatalf("customer create = %d %s", status, raw)
	}

	// A platform delete with billing on: lifecycle, then the billing hold.
	q, _ := deletablePlatform(t, o.consoleFixture, 520, "free") // clear of the ids the bucket mints next
	qc, qcsrf := freshOwner(t, o.consoleFixture, "owner"+q.Sqid+"@example.com", "code-order-q")
	if r := browserDelete(o.srv, o.ts.URL, qc, qcsrf, q.Sqid, q.Name); r.Flash != "ok" {
		t.Fatalf("billing-on platform delete = %+v, want deleted", r)
	}

	// An app create on a plan-capped account, then a domain purchase: the
	// account lock, then the billing hold.
	createAppThroughCLI(t, o.consoleFixture, o.acct, "kass")
	attachBuyRegistry(t, o, "kass")
	if p, _, ref := startQuotedPurchase(o.srv, ctx, o.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test"); ref != nil || p == nil {
		t.Fatalf("purchase = %+v %+v", p, ref)
	}

	// A platform delete with billing off: the lifecycle lock alone.
	fx := newConsoleFixture(t)
	r, _ := deletablePlatform(t, fx, 504)
	rc, rcsrf := freshOwner(t, fx, "owner"+r.Sqid+"@example.com", "code-order-r")
	if d := browserDelete(fx.srv, fx.ts.URL, rc, rcsrf, r.Sqid, r.Name); d.Flash != "ok" {
		t.Fatalf("billing-off platform delete = %+v, want deleted", d)
	}

	checker.mu.Lock()
	defer checker.mu.Unlock()
	for _, want := range []string{"platform>billing " + q.Sqid, "account>billing " + o.acct.Sqid} {
		if !checker.nesting[want] {
			t.Errorf("never saw %s; saw %v", want, checker.nesting)
		}
	}
	for key, kinds := range checker.held {
		for kind, n := range kinds {
			if n != 0 {
				t.Errorf("%s %s left with %d holds", kind, key, n)
			}
		}
	}
	for _, key := range []string{p.Sqid, q.Sqid, r.Sqid} {
		if _, ok := checker.held[key]["platform"]; !ok {
			t.Errorf("never saw the platform lock on %s", key)
		}
	}
}

// ---- plans, billing and notices (spec §8, Task 13) ---------------------------

// linkedShop is a platform account named studio (id 520, so the customer
// the bucket mints next is clear of testAccountID's ids), its manifest in
// the bucket and granted up to 5 customers on plans, and its customer shop,
// made through the platform's create door.
func linkedShop(t *testing.T, fx *consoleFixture, plans ...string) (studio, shop *Account) {
	t.Helper()
	ctx := context.Background()
	p := planAccount(t, fx, 520)
	if err := fx.st.RenameAccount(ctx, p.ID, "studio"); err != nil {
		t.Fatal(err)
	}
	studio, err := fx.st.AccountByID(p.ID)
	if err != nil || studio == nil {
		t.Fatal(studio, err)
	}
	if err := WriteAccountManifest(ctx, fx.rel, studio.ID, studio.Sqid, studio.Name, studio.CreatedAt); err != nil {
		t.Fatal(err)
	}
	grantPlatformAccount(t, fx, studio.Sqid, 5, plans...)
	tok := platformToken(t, fx, studio.ID, "cms")
	status, out, raw := createCustomer(t, fx.ts.URL, studio.Sqid, tok, map[string]any{"name": "shop"})
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	shop, err = fx.st.AccountBySqid(customerIn(t, out)["account"].(string))
	if err != nil || shop == nil {
		t.Fatal(shop, err)
	}
	return studio, shop
}

func TestLinkedAccountsDoNotCountTowardsTheFreeCap(t *testing.T) {
	fx := newConsoleFixture(t)
	cat := examplePlanCatalog(t)
	cat.FreeAccountsPerPerson = 2
	fx.srv.cfg.PlanCatalog = cat
	_, shop := linkedShop(t, fx, "free")
	if row, err := fx.st.AccountPlan(shop.ID); err != nil || row == nil || row.Plan != "free" || row.Source != PlanSourcePlatform {
		t.Fatalf("customer plan row = %+v %v, want free from its platform", row, err)
	}
	kim := "kim@example.com"
	mine := testAccountID()
	if err := fx.st.CreateAccount(mine, domains.Sqid(mine), "mine", kim, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(shop.ID, kim, RoleOwner, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.checkNewFreeAccount(kim); err != nil {
		t.Fatalf("one free account and an owned linked one: %v, want a new one allowed", err)
	}
	// The cap still counts kim's own accounts.
	more := testAccountID()
	if err := fx.st.CreateAccount(more, domains.Sqid(more), "more", kim, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.checkNewFreeAccount(kim); !isCap(err) {
		t.Fatalf("two free accounts and an owned linked one: %v, want the cap", err)
	}
}

func TestBillingHoldRefusesLinkedAccounts(t *testing.T) {
	bf := newBillingFixture(t)
	studio, shop := linkedShop(t, bf.consoleFixture, "free")
	events := recordLocks(t, shop.Sqid)
	_, release, err := bf.srv.holdBilling(shop)
	release()
	if !errors.Is(err, errBillingPlatform) {
		t.Fatalf("holdBilling(customer) = %v, want errBillingPlatform", err)
	}
	select {
	case ev := <-events:
		t.Fatalf("the refused hold took a lock: %v", ev)
	default:
	}
	if b, err := bf.st.BillingAccount(shop.ID); err != nil || b != nil {
		t.Fatalf("customer billing row = %+v %v, want none", b, err)
	}
	// The platform account itself is billed as any account is.
	h, release, err := bf.srv.holdBilling(studio)
	defer release()
	if err != nil || h.sqid != studio.Sqid {
		t.Fatalf("holdBilling(platform) = %+v, %v", h, err)
	}
}

func TestBillingDoorsShowThePlatformNotice(t *testing.T) {
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	_, shop := linkedShop(t, bf.consoleFixture, "free")
	if err := bf.st.AddMember(shop.ID, "claimer@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, csrf := freshOwner(t, bf.consoleFixture, "claimer@example.com", "code-billing-linked")
	want := fmt.Sprintf(billingCopy["notice.platform"], "studio")
	routes := billingDoorRoutes(t)
	if len(routes) < 8 {
		t.Fatalf("found %d billing doors, want at least 8: %v", len(routes), routes)
	}
	for pattern := range routes {
		method, path, _ := strings.Cut(pattern, " ")
		u := bf.ts.URL + strings.Replace(path, "{sqid}", shop.Sqid, 1)
		var status int
		var loc string
		if method == http.MethodPost {
			status, loc, _ = postForm(t, c, u, url.Values{"csrf": {csrf}, "plan": {"personal"}})
		} else {
			status, loc, _ = get(t, c, u)
		}
		if status != http.StatusSeeOther || loc != billingPagePath(shop.Sqid) {
			t.Errorf("%s = %d -> %q, want the billing page", pattern, status, loc)
			continue
		}
		if kind, msg := inviteFlashAfter(t, c, bf.ts.URL); kind != "err" || msg != want {
			t.Errorf("%s flash %s:%q, want %q", pattern, kind, msg, want)
		}
	}
	if n := providerCalls(bf); n != 0 {
		t.Fatalf("the billing doors made %d provider requests for a customer account", n)
	}
	if b, err := bf.st.BillingAccount(shop.ID); err != nil || b != nil {
		t.Fatalf("customer billing row = %+v %v, want none", b, err)
	}
}

func TestDomainBuyRefusedOnLinkedAccounts(t *testing.T) {
	o := buyWorld(t)
	// On a paid plan with custom domains, so only the link refuses.
	_, shop := linkedShop(t, o.consoleFixture, "personal")
	ctx := context.Background()
	want := fmt.Sprintf(domainBuyCopy["platform"], "studio")
	before := providerCalls(o.billingFixture)
	if _, ref := o.srv.admitDomainBuy(ctx, shop, "shop.com"); ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("admitDomainBuy(customer) = %+v, want 409 %q", ref, want)
	}
	if _, _, ref := startQuotedPurchase(o.srv, ctx, shop, "web", "shop.com", purchaseContact(), "buyer@example.test"); ref == nil ||
		ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("purchase for the customer = %+v, want 409 %q", ref, want)
	}
	if n := providerCalls(o.billingFixture); n != before {
		t.Fatalf("the refused purchase made %d provider requests", n-before)
	}
	if b, err := o.st.BillingAccount(shop.ID); err != nil || b != nil {
		t.Fatalf("customer billing row = %+v %v, want no payment customer", b, err)
	}
}

// noticeMail records each keymail delivery as to|subject|body.
type noticeMail struct {
	mu   sync.Mutex
	sent []string
}

func (m *noticeMail) send(_ context.Context, to, subject, body string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, to+"|"+subject+"|"+body)
	return "", nil
}

func (m *noticeMail) sentCopy() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.sent...)
}

// noticeWorld is plans on, the platform studio with its customer shop on
// the free plan, and keymail delivery recorded.
func noticeWorld(t *testing.T) (*consoleFixture, *Account, *Account, *noticeMail) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	studio, shop := linkedShop(t, fx, "free")
	mail := &noticeMail{}
	fx.srv.consoleMail, fx.srv.sendFederated = nil, mail.send
	return fx, studio, shop, mail
}

// storageOver stores and returns acct's storage cap row, over the limit
// from now, as the grace pass leaves it.
func storageOver(t *testing.T, fx *consoleFixture, acct *Account, now time.Time) capState {
	t.Helper()
	st := evaluateCap(nil, capStorage, 2<<30, 1<<30, now)
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestPlanNoticesForLinkedAccountsGoToPlatformOwners(t *testing.T) {
	fx, studio, shop, mail := noticeWorld(t)
	ctx := context.Background()
	// The customer is claimed, and the platform has a member who is not an
	// owner: neither hears.
	if err := fx.st.AddMember(shop.ID, "claimer@example.com", RoleOwner, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(studio.ID, "kim@example.com", RoleMember, planNow); err != nil {
		t.Fatal(err)
	}
	st := storageOver(t, fx, shop, planNow)
	if err := fx.srv.notifyPlanOwners(ctx, shop, []capState{st}, planNow); err != nil {
		t.Fatal(err)
	}
	sent := mail.sentCopy()
	if len(sent) != 1 {
		t.Fatalf("sent %d notices %v, want one, to the platform's owner", len(sent), sent)
	}
	parts := strings.SplitN(sent[0], "|", 3)
	to, subject, body := parts[0], parts[1], parts[2]
	if want := "owner" + studio.Sqid + "@example.com"; to != want {
		t.Fatalf("notice to %s, want the platform's owner %s", to, want)
	}
	if want := fmt.Sprintf(planNoticeCopy["email.platform.subject"], "shop", shop.Sqid); subject != want {
		t.Fatalf("subject %q, want %q", subject, want)
	}
	line := planNoticeText(planNoticesOf([]capState{st}, planNow, nil)[0], "email")
	for _, want := range []string{
		fmt.Sprintf(planNoticeCopy["email.platform.intro"], "shop", shop.Sqid, "studio"),
		line,
		fmt.Sprintf(planNoticeCopy["email.platform.ways_out"], studio.Sqid, shop.Sqid, studio.Sqid, shop.Sqid),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	// No link into the customer account: the platform's staff can't open it.
	for _, never := range []string{"/a/" + shop.Sqid, "/settings", "/plan/keep"} {
		if strings.Contains(body, never) {
			t.Errorf("body links %q:\n%s", never, body)
		}
	}

	// The platform's own notices are as they were.
	own := storageOver(t, fx, studio, planNow)
	if err := fx.srv.notifyPlanOwners(ctx, studio, []capState{own}, planNow); err != nil {
		t.Fatal(err)
	}
	sent = mail.sentCopy()
	if len(sent) != 2 {
		t.Fatalf("sent %v, want the platform's own notice too", sent)
	}
	parts = strings.SplitN(sent[1], "|", 3)
	if want := fmt.Sprintf(planNoticeCopy["email.subject"], studio.Sqid); parts[0] != "owner"+studio.Sqid+"@example.com" || parts[1] != want {
		t.Fatalf("platform's own notice %s %q, want its owner and %q", parts[0], parts[1], want)
	}
}

// TestPlatformLapseGraceNoticeMakesNoKeepPromise (Paul, 2026-11-19): a
// customer's lapse in grace tells the platform's owners what goes when,
// without "unless you choose what stays", as they cannot open the keep
// page. An ordinary owner's email keeps the approved line.
func TestPlatformLapseGraceNoticeMakesNoKeepPromise(t *testing.T) {
	fx, studio, shop, _ := noticeWorld(t)
	now := time.Now()
	st := evaluateCap(nil, capRunningThings, 3, 2, now)
	st.AccountID = shop.ID
	st.GraceEnds = time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	lapse := func(capState) string { return "lapse_grace" }
	_, body := fx.srv.platformPlanNoticeEmail(shop, studio, []capState{st}, lapse)
	n := planNoticesOf([]capState{st}, now, lapse)[0]
	want := fmt.Sprintf(planNoticeCopy["email.platform.lapse_grace"], usagePhrase(n), "30 November 2026")
	if !strings.Contains(body, want) || strings.Contains(body, "choose what stays") {
		t.Fatalf("platform owners' body:\n%s\nwant the line %q and no keep promise", body, want)
	}
	if own := planNoticeText(n, "email"); own != fmt.Sprintf(planNoticeCopy["email.lapse_grace"], usagePhrase(n), "30 November 2026") ||
		!strings.Contains(own, "unless you choose what stays") {
		t.Fatalf("an ordinary owner's line %q, want email.lapse_grace as approved", own)
	}
}

func TestPlatformOwnerNoticeCountsForAfterGraceDue(t *testing.T) {
	fx, _, shop, mail := noticeWorld(t)
	ctx := context.Background()
	st := storageOver(t, fx, shop, planNow)
	if err := fx.srv.notifyPlanOwners(ctx, shop, []capState{st}, planNow); err != nil {
		t.Fatal(err)
	}
	if n := len(mail.sentCopy()); n != 1 {
		t.Fatalf("sent %d notices, want one", n)
	}
	row, ok := capRow(t, fx, shop, capStorage)
	if !ok || !row.NoticeAt.Equal(planNow.UTC().Truncate(time.Second)) {
		t.Fatalf("row %+v %v, want NoticeAt at the delivery", row, ok)
	}
	if !afterGraceDue(row, row.GraceEnds.Add(72*time.Hour)) {
		t.Fatalf("after grace with the platform's owners told: not due (%+v)", row)
	}

	// A customer whose platform has no owners (no live row here): nobody
	// hears, not even the customer's own owner, so nothing counts.
	orphan := testAccountID()
	if _, err := fx.st.EnsureLinkedAccount(orphan, domains.Sqid(orphan), "orphan", "zzzz", "", strings.Repeat("ef", 16), time.Now()); err != nil {
		t.Fatal(err)
	}
	o, err := fx.st.AccountBySqid(domains.Sqid(orphan))
	if err != nil || o == nil {
		t.Fatal(o, err)
	}
	if err := fx.st.AddMember(o.ID, "claimer@example.com", RoleOwner, planNow); err != nil {
		t.Fatal(err)
	}
	ost := storageOver(t, fx, o, planNow)
	if err := fx.srv.notifyPlanOwners(ctx, o, []capState{ost}, planNow); err != nil {
		t.Fatal(err)
	}
	if n := len(mail.sentCopy()); n != 1 {
		t.Fatalf("sent %v, want nothing more", mail.sentCopy())
	}
	row, ok = capRow(t, fx, o, capStorage)
	if !ok || !row.NoticeAt.IsZero() || afterGraceDue(row, row.GraceEnds.Add(72*time.Hour)) {
		t.Fatalf("row %+v %v, want no notice and nothing due", row, ok)
	}
}

// customerOwnerSeesWarnings has owner, an owner of the linked account acct
// (over a cap), browse its account page and use a declaring CLI on it: both
// still show the warning, and neither may record notice (spec §8: only a
// delivery to the platform's owners counts).
func customerOwnerSeesWarnings(t *testing.T, fx *consoleFixture, acct *Account, owner, code string) {
	t.Helper()
	if err := fx.st.AddMember(acct.ID, owner, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	fx.setUser(owner)
	signUp(t, fx, c, code+"-browser")
	// storageOver's usage, as the banner words it.
	if _, _, body := get(t, c, fx.ts.URL+"/a/"+acct.Sqid+"/"); !strings.Contains(body, "2.1 GB of 1.1 GB object storage") {
		t.Fatalf("the customer's owner sees no banner on %s", acct.Sqid)
	}
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatalf("the customer owner's page view recorded notice: %v", st.NoticeAt)
	}
	tok := cliToken(t, fx, owner, code+"-cli")
	req, err := http.NewRequest(http.MethodGet, fx.ts.URL+"/api/cli/apps/"+acct.Sqid+"/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set(planWarningsAccept, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(resp.Header.Values(planWarningHeader)) != 1 {
		t.Fatalf("CLI list on %s = %d, warnings %q, want 200 and the warning", acct.Sqid, resp.StatusCode, resp.Header.Values(planWarningHeader))
	}
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatalf("the customer owner's CLI recorded notice: %v", st.NoticeAt)
	}
}

func TestLinkedCustomerOwnerWarningsEarnNoNotice(t *testing.T) {
	fx, _, shop, mail := noticeWorld(t)
	ctx := context.Background()
	// The real clock: page views and CLI requests record at time.Now().
	st := storageOver(t, fx, shop, time.Now().Add(-time.Hour))
	customerOwnerSeesWarnings(t, fx, shop, "claimer@example.com", "code-linked-warn")
	if err := fx.srv.notifyPlanOwners(ctx, shop, []capState{st}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(mail.sentCopy()); n != 1 {
		t.Fatalf("sent %d notices, want one to the platform's owner", n)
	}
	if row, _ := capRow(t, fx, shop, capStorage); row.NoticeAt.IsZero() {
		t.Fatal("the platform owner's delivered email recorded no notice")
	}

	// A platform with no owners here: the customer's owner still earns none.
	orphan := testAccountID()
	if _, err := fx.st.EnsureLinkedAccount(orphan, domains.Sqid(orphan), "orphan", "zzzz", "", strings.Repeat("ef", 16), time.Now()); err != nil {
		t.Fatal(err)
	}
	o, err := fx.st.AccountBySqid(domains.Sqid(orphan))
	if err != nil || o == nil {
		t.Fatal(o, err)
	}
	ost := storageOver(t, fx, o, time.Now().Add(-time.Hour))
	customerOwnerSeesWarnings(t, fx, o, "orphanowner@example.com", "code-orphan-warn")
	if err := fx.srv.notifyPlanOwners(ctx, o, []capState{ost}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if row, _ := capRow(t, fx, o, capStorage); !row.NoticeAt.IsZero() {
		t.Fatalf("no platform owners, yet notice %v", row.NoticeAt)
	}
}
