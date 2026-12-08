package provision

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// countingStore is a change-indexed DirStore that counts what the §3a
// budget is stated in: listings that reach control/app-policy/ (List and
// ListETags) and reads of keys under it (Get, GetIfChanged, Open). Every
// other request passes uncounted. refuseList makes the policy listing
// refused, as an edge older than the ETag listing answers; failList makes
// it fail as a network error does. onList, when set, runs inside every policy
// ETag listing, before it reads, with no lock held.
type countingStore struct {
	*release.DirStore

	mu         sync.Mutex
	lists      int
	listETags  int
	gets       map[string]int
	refuseList bool
	failList   bool
	onList     func()
}

func newCountingStore(t *testing.T) *countingStore {
	d := dirStore(t)
	d.EnableChangeIndex()
	return &countingStore{DirStore: d, gets: map[string]int{}}
}

// policyPrefixOverlap reports whether a listing of prefix could return a
// policy key.
func policyPrefixOverlap(prefix string) bool {
	return strings.HasPrefix(prefix, apppolicy.Prefix) || strings.HasPrefix(apppolicy.Prefix, prefix)
}

func (c *countingStore) countGet(key string) {
	if strings.HasPrefix(key, apppolicy.Prefix) {
		c.mu.Lock()
		c.gets[key]++
		c.mu.Unlock()
	}
}

func (c *countingStore) List(ctx context.Context, prefix string) ([]string, error) {
	if policyPrefixOverlap(prefix) {
		c.mu.Lock()
		c.lists++
		c.mu.Unlock()
	}
	return c.DirStore.List(ctx, prefix)
}

func (c *countingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if policyPrefixOverlap(prefix) {
		c.mu.Lock()
		c.listETags++
		refuse, fail, hook := c.refuseList, c.failList, c.onList
		c.mu.Unlock()
		if hook != nil {
			hook()
		}
		if refuse {
			return nil, fmt.Errorf("x: %w", release.ErrRefused)
		}
		if fail {
			return nil, errors.New("connection reset")
		}
	}
	return c.DirStore.ListETags(ctx, prefix)
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.countGet(key)
	return c.DirStore.Get(ctx, key)
}

func (c *countingStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	c.countGet(key)
	return c.DirStore.GetIfChanged(ctx, key, etag)
}

func (c *countingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	c.countGet(key)
	return c.DirStore.Open(ctx, key)
}

// counts is the requests since the last reset: LISTs, ETag listings, and
// GETs by key.
type counts struct {
	lists, listETags int
	gets             map[string]int
}

func (c counts) totalGets() int {
	n := 0
	for _, v := range c.gets {
		n += v
	}
	return n
}

func (c *countingStore) take() counts {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := counts{lists: c.lists, listETags: c.listETags, gets: c.gets}
	c.lists, c.listETags, c.gets = 0, 0, map[string]int{}
	return out
}

// noETagLister hides every extension but the conditional read: the shape
// of a test fake with no ETag listing (no production store is one).
type noETagLister struct{ release.Store }

func (s noETagLister) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	return s.Store.(release.ConditionalGetter).GetIfChanged(ctx, key, etag)
}

// budgetFixture is one box's reconcile over a counting store: a fake clock,
// an optional change index watch polled before each pass as the agent's
// fast tick does, and one long-lived policy cache.
type budgetFixture struct {
	t     *testing.T
	cs    *countingStore
	store release.Store // what Reconcile reads: cs, or a wrapper over it
	sqid  string
	reg   *registry.Registry
	cfg   ReconcileConfig
	fx    *policyFixture // the signing key and clock
	watch *release.ChangeWatch
}

// newBudgetFixture: an account; apps with one in-scope record each.
func newBudgetFixture(t *testing.T, armed bool, apps ...string) *budgetFixture {
	t.Helper()
	cs := newCountingStore(t)
	priv, pub := releaseKeys(t)
	b := &budgetFixture{t: t, cs: cs, store: cs, sqid: writeAccountManifest(t, cs, acctID, "Shop"), reg: regWith(t)}
	b.fx = &policyFixture{t: t, priv: priv, pub: pub, now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	if armed {
		b.watch = release.NewChangeWatch(cs)
	}
	b.cfg = ReconcileConfig{Region: "ie", DataDir: "/data", ReleasePub: pub,
		Now: func() time.Time { return b.fx.now }, Policies: NewPolicyCache(b.watch)}
	for _, app := range apps {
		b.addApp(app, "")
	}
	return b
}

func (b *budgetFixture) host(app string) string { return "a." + app + ".example.com" }

// addApp writes an app's instances manifest and one record in pool.
func (b *budgetFixture) addApp(app, pool string) {
	b.t.Helper()
	if err := PutManifest(ctx, b.cs, b.sqid, app, Manifest{Schema: 1, App: app, Domain: app + ".example.com", Pool: pool}); err != nil {
		b.t.Fatal(err)
	}
	if err := CreateRecord(ctx, b.cs, Record{Schema: 1, Host: b.host(app), Slug: "a", App: app, Account: b.sqid,
		Pool: pool, Region: "ie", Channel: "stable", CreatedAt: b.fx.now}); err != nil {
		b.t.Fatal(err)
	}
}

// putPolicy signs and writes app's policy over whatever is there, through
// the store's own write path (so it bumps apps/<sqid>/<app>).
func (b *budgetFixture) putPolicy(app string, p apppolicy.Policy) {
	b.t.Helper()
	p.V, p.Account, p.App = 1, b.sqid, app
	if p.Revision == 0 {
		p.Revision = 1
	}
	if p.SignedAt.IsZero() {
		p.SignedAt = b.fx.now
	}
	_, etag, err := b.cs.DirStore.Get(ctx, apppolicy.Key(b.sqid, app))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		b.t.Fatal(err)
	}
	if err := apppolicy.PutIfMatch(ctx, b.cs.DirStore, b.fx.priv, p, etag); err != nil {
		b.t.Fatal(err)
	}
}

func (b *budgetFixture) pass() {
	b.t.Helper()
	if b.watch != nil {
		if _, err := b.watch.Poll(ctx); err != nil {
			b.t.Fatalf("watch poll: %v", err)
		}
	}
	if err := Reconcile(ctx, b.store, b.reg, b.cfg); err != nil {
		b.t.Fatal(err)
	}
}

// passesFor runs passes every step for d, starting one step from now.
func (b *budgetFixture) passesFor(d, step time.Duration) {
	b.t.Helper()
	for end := b.fx.now.Add(d); b.fx.now.Before(end); {
		b.fx.now = b.fx.now.Add(step)
		b.pass()
	}
}

func (b *budgetFixture) row(app string) registry.Route { return *mustGet(b.t, b.reg, b.host(app)) }

func (b *budgetFixture) key(app string) string { return apppolicy.Key(b.sqid, app) }

func (b *budgetFixture) wantNothing(c counts, what string) {
	b.t.Helper()
	if c.lists != 0 || c.listETags != 0 || c.totalGets() != 0 {
		b.t.Fatalf("%s: %d LISTs, %d ETag listings, GETs %v; want no policy request", what, c.lists, c.listETags, c.gets)
	}
}

var policyGrant = apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}

// The §3a budget, pinned (ruling 11). Fails on any increase.
func TestPolicyReadsKeepTheRequestBudget(t *testing.T) {
	b := newBudgetFixture(t, true, "shop", "cart", "blog")
	b.putPolicy("shop", policyGrant)
	b.putPolicy("cart", policyGrant)
	// Two more apps whose records exist before the first listing; "docs"
	// is in a pool this box does not serve yet.
	b.addApp("docs", "four")

	// Pass 1, the first backstop: one listing, a GET per policy, none for
	// the app with no policy.
	b.pass()
	c := b.cs.take()
	if c.listETags != 1 || c.lists != 0 || c.totalGets() != 2 || c.gets[b.key("shop")] != 1 || c.gets[b.key("cart")] != 1 {
		t.Fatalf("first pass: %d ETag listings, %d LISTs, GETs %v; want 1, 0, one each of shop and cart", c.listETags, c.lists, c.gets)
	}
	wantCols(t, b.row("shop"), "10.0.5.20", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())
	wantCols(t, b.row("blog"), "", "", 0)

	// A day of passes 5 minutes apart with nothing written.
	b.passesFor(24*time.Hour, 5*time.Minute)
	c = b.cs.take()
	if c.listETags > 48 || c.totalGets() != 0 || c.lists != 0 {
		t.Fatalf("a quiet day: %d ETag listings (at most 48), GETs %v (want none), %d LISTs (want none)", c.listETags, c.gets, c.lists)
	}
	if c.listETags < 36 {
		t.Fatalf("a quiet day: %d ETag listings; the 30 to 33 minute backstop should have run about 41 times", c.listETags)
	}

	// A write to one policy: one GET of that key on the next pass.
	b.putPolicy("shop", apppolicy.Policy{Revision: 2, EgressAllow: []string{"10.0.5.20"}, DefaultSize: "xlarge"})
	b.pass()
	c = b.cs.take()
	if c.totalGets() != 1 || c.gets[b.key("shop")] != 1 || c.listETags != 0 || c.lists != 0 {
		t.Fatalf("after a policy write: GETs %v, %d ETag listings, %d LISTs; want exactly one GET of shop's key", c.gets, c.listETags, c.lists)
	}
	wantCols(t, b.row("shop"), "10.0.5.20", "xlarge", b.fx.now.Add(apppolicy.Lifetime).Unix())

	// An app whose records predate the last listing enters scope between
	// backstops, its generation unchanged since the snapshot: no read.
	b.cfg.Pools = []string{"", "four"}
	b.pass()
	c = b.cs.take()
	b.wantNothing(c, "an unmoved app entering scope")
	wantCols(t, b.row("docs"), "", "", 0)

	// An app whose records are written after the listing: one GET on its
	// first pass, then none.
	b.addApp("mail", "")
	b.pass()
	c = b.cs.take()
	if c.totalGets() != 1 || c.gets[b.key("mail")] != 1 || c.listETags != 0 || c.lists != 0 {
		t.Fatalf("a new app: GETs %v, %d ETag listings, %d LISTs; want exactly one GET of its key", c.gets, c.listETags, c.lists)
	}
	b.pass()
	b.wantNothing(b.cs.take(), "the new app's second pass")
}

// Astra plan R3-2: the exact ordering. Fails if a new app reuses the
// listing's absence after its scope moved.
func TestAPolicyWrittenBeforeItsAppEntersScopeIsReadOnFirstEncounter(t *testing.T) {
	for _, armed := range []bool{true, false} {
		t.Run(fmt.Sprintf("armed=%v", armed), func(t *testing.T) {
			b := newBudgetFixture(t, armed, "shop")
			b.pass() // the backstop: lists control/app-policy/ empty
			c := b.cs.take()
			if c.listETags != 1 || c.totalGets() != 0 {
				t.Fatalf("first pass: %d ETag listings, GETs %v", c.listETags, c.gets)
			}
			b.fx.now = b.fx.now.Add(5 * time.Minute)
			b.putPolicy("mail", policyGrant)
			b.addApp("mail", "")
			b.pass()
			c = b.cs.take()
			if c.totalGets() != 1 || c.gets[b.key("mail")] != 1 || c.listETags != 0 || c.lists != 0 {
				t.Fatalf("first encounter: GETs %v, %d ETag listings, %d LISTs; want exactly one GET of mail's key", c.gets, c.listETags, c.lists)
			}
			wantCols(t, b.row("mail"), "10.0.5.20", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())
		})
	}
}

func TestPolicyReadsWithTheIndexDisarmedWaitForTheBackstop(t *testing.T) {
	b := newBudgetFixture(t, false, "shop")
	b.pass()
	b.cs.take()
	signed := b.fx.now
	b.putPolicy("shop", policyGrant)
	b.passesFor(25*time.Minute, 5*time.Minute)
	b.wantNothing(b.cs.take(), "passes inside the backstop")
	wantCols(t, b.row("shop"), "", "", 0)
	b.fx.now = b.fx.now.Add(10 * time.Minute) // 35 minutes on: the backstop is due
	b.pass()
	c := b.cs.take()
	if c.listETags != 1 || c.totalGets() != 1 || c.gets[b.key("shop")] != 1 || c.lists != 0 {
		t.Fatalf("the backstop pass: %d ETag listings, GETs %v, %d LISTs; want 1 listing and one GET of shop's key", c.listETags, c.gets, c.lists)
	}
	wantCols(t, b.row("shop"), "10.0.5.20", "large", signed.Add(apppolicy.Lifetime).Unix())
}

func TestPolicyReadsFallBackToOneGetPerAppWithoutAListing(t *testing.T) {
	b := newBudgetFixture(t, false, "shop", "cart", "blog")
	b.store = noETagLister{b.cs}
	b.putPolicy("shop", policyGrant)
	b.putPolicy("cart", policyGrant)
	b.pass()
	c := b.cs.take()
	if c.totalGets() != 3 || c.lists != 0 || c.listETags != 0 {
		t.Fatalf("the backstop pass: GETs %v, %d LISTs, %d ETag listings; want one GET per app and no listing", c.gets, c.lists, c.listETags)
	}
	for _, app := range []string{"shop", "cart", "blog"} {
		if c.gets[b.key(app)] != 1 {
			t.Fatalf("GETs %v: want one of %s", c.gets, app)
		}
	}
	wantCols(t, b.row("cart"), "10.0.5.20", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())
	b.passesFor(25*time.Minute, 5*time.Minute)
	b.wantNothing(b.cs.take(), "passes inside the backstop")
}

func TestARefusedListingIsUnreadableAndWaitsForTheNextBackstop(t *testing.T) {
	b := newBudgetFixture(t, false, "shop", "cart")
	b.putPolicy("shop", policyGrant)
	b.pass()
	wantCols(t, b.row("shop"), "10.0.5.20", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())
	b.cs.take()

	b.cs.mu.Lock()
	b.cs.refuseList = true
	b.cs.mu.Unlock()
	b.fx.now = b.fx.now.Add(35 * time.Minute)
	b.pass()
	c := b.cs.take()
	if c.listETags != 1 || c.totalGets() != 0 || c.lists != 0 {
		t.Fatalf("the refused backstop: %d ETag listings, GETs %v, %d LISTs; want 1, none, 0", c.listETags, c.gets, c.lists)
	}
	states := PolicyReadStates()
	for _, app := range []string{"shop", "cart"} {
		wantCols(t, b.row(app), "", "", 0)
		if got := states[b.sqid+"/"+app]; got != "policy unreadable" {
			t.Fatalf("PolicyReadStates[%s] = %q, want policy unreadable", app, got)
		}
	}
	b.passesFor(25*time.Minute, 5*time.Minute)
	b.wantNothing(b.cs.take(), "passes after a refused listing")
}

func TestPolicyCacheExpiresWithoutAReading(t *testing.T) {
	b := newBudgetFixture(t, true, "shop")
	signed := b.fx.now.Add(-apppolicy.Lifetime + 10*time.Minute)
	b.putPolicy("shop", apppolicy.Policy{SignedAt: signed, EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"})
	b.pass()
	wantCols(t, b.row("shop"), "10.0.5.20", "large", signed.Add(apppolicy.Lifetime).Unix())
	b.cs.take()

	b.fx.now = b.fx.now.Add(15 * time.Minute) // past the lifetime, inside the backstop
	b.pass()
	b.wantNothing(b.cs.take(), "a cached policy expiring")
	wantCols(t, b.row("shop"), "", "", 0)
	if got := PolicyReadStates()[b.sqid+"/shop"]; got != "policy expired" {
		t.Fatalf("PolicyReadStates = %q, want policy expired", got)
	}
}

// Final review finding 1: an app purged and recreated under its name
// between backstops, with an empty pass between, must not inherit its
// predecessor's cached policy. One cache and one registry throughout, as
// the agent keeps them across passes. Fails if the empty pass returns
// before forgetting the departed app.
func TestARecreatedAppDoesNotInheritItsPredecessorsCachedPolicy(t *testing.T) {
	for _, armed := range []bool{false, true} {
		t.Run(fmt.Sprintf("armed=%v", armed), func(t *testing.T) {
			b := newBudgetFixture(t, armed, "shop")
			cache := b.cfg.Policies
			b.putPolicy("shop", policyGrant)
			b.pass()
			wantCols(t, b.row("shop"), "10.0.5.20", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())

			// Purge: the record and the policy go; the next pass has no
			// eligible app at all.
			if err := DeleteRecord(ctx, b.cs, b.sqid, "shop", b.host("shop")); err != nil {
				t.Fatal(err)
			}
			if err := b.cs.DirStore.Delete(ctx, b.key("shop")); err != nil {
				t.Fatal(err)
			}
			b.fx.now = b.fx.now.Add(5 * time.Minute)
			b.pass()
			if rt, err := b.reg.Get(b.host("shop")); err != nil || rt != nil {
				t.Fatalf("after the empty pass: row %v, err %v; want the purged app's row gone", rt, err)
			}

			// Recreated under the same name, with no policy, before the
			// next backstop.
			b.fx.now = b.fx.now.Add(5 * time.Minute)
			b.addApp("shop", "")
			b.pass()
			if b.cfg.Policies != cache {
				t.Fatal("the fixture swapped the cache")
			}
			wantCols(t, b.row("shop"), "", "", 0)
		})
	}
}

// A scoped pass (ReconcileConfig.PolicyScope, the host's passLegs.scoped)
// never runs the backstop listing, even when it is due, and reads only its
// own apps' policies; the next full pass runs the listing. Fails if a scoped
// pass lists control/app-policy/ or reads another app's policy.
func TestAScopedPassReadsOnlyItsAppsAndLeavesTheBackstopToAFullPass(t *testing.T) {
	b := newBudgetFixture(t, true, "shop", "cart", "blog")
	b.putPolicy("shop", policyGrant)
	b.putPolicy("cart", policyGrant)
	b.pass() // a full pass: the backstop
	signed := b.fx.now
	b.cs.take()

	// Past the backstop, both policies rewritten. The scoped pass for
	// shop reads shop's alone; cart keeps its cached read.
	b.fx.now = b.fx.now.Add(2 * release.ChangeIndexBackstop)
	grown := apppolicy.Policy{Revision: 2, EgressAllow: []string{"10.0.5.20"}, DefaultSize: "xlarge"}
	b.putPolicy("shop", grown)
	b.putPolicy("cart", grown)
	shopOnly := func(acct, app string) bool { return acct == b.sqid && app == "shop" }
	b.cfg.PolicyScope = shopOnly
	b.pass()
	c := b.cs.take()
	if c.listETags != 0 || c.lists != 0 || c.totalGets() != 1 || c.gets[b.key("shop")] != 1 {
		t.Fatalf("the scoped pass with the backstop due: %d ETag listings, %d LISTs, GETs %v; want only one GET of shop's key", c.listETags, c.lists, c.gets)
	}
	wantCols(t, b.row("shop"), "10.0.5.20", "xlarge", b.fx.now.Add(apppolicy.Lifetime).Unix())
	wantCols(t, b.row("cart"), "10.0.5.20", "large", signed.Add(apppolicy.Lifetime).Unix())
	b.pass()
	b.wantNothing(b.cs.take(), "a second scoped pass with nothing moved")

	// The next full pass runs the due backstop: one listing, and one GET
	// for cart, whose listed ETag moved.
	b.cfg.PolicyScope = nil
	b.pass()
	c = b.cs.take()
	if c.listETags != 1 || c.lists != 0 || c.totalGets() != 1 || c.gets[b.key("cart")] != 1 {
		t.Fatalf("the full pass after: %d ETag listings, %d LISTs, GETs %v; want one listing and one GET of cart's key", c.listETags, c.lists, c.gets)
	}
	wantCols(t, b.row("cart"), "10.0.5.20", "xlarge", b.fx.now.Add(apppolicy.Lifetime).Unix())

	// A scoped pass over an empty cache (a process whose first pass is
	// scoped): shop, new to the cache, is read with one GET; cart and blog
	// are not read, and cart's row keeps its columns.
	b.cfg.Policies = NewPolicyCache(b.watch)
	b.cfg.PolicyScope = shopOnly
	b.fx.now = b.fx.now.Add(time.Minute)
	b.pass()
	c = b.cs.take()
	if c.listETags != 0 || c.lists != 0 || c.totalGets() != 1 || c.gets[b.key("shop")] != 1 {
		t.Fatalf("a scoped pass over an empty cache: %d ETag listings, %d LISTs, GETs %v; want only one GET of shop's key", c.listETags, c.lists, c.gets)
	}
	wantCols(t, b.row("cart"), "10.0.5.20", "xlarge", b.fx.now.Add(-time.Minute).Add(apppolicy.Lifetime).Unix())
}

// A pass with no cache (ReconcileConfig.Policies nil: tests, tools) never
// lists control/app-policy/; it reads each of its apps' policies with one GET.
func TestAPassWithNoCacheNeverListsThePolicies(t *testing.T) {
	b := newBudgetFixture(t, true, "shop", "blog")
	b.putPolicy("shop", policyGrant)
	b.cfg.Policies = nil
	for i := range 2 {
		b.pass()
		c := b.cs.take()
		if c.listETags != 0 || c.lists != 0 || c.totalGets() != 2 || c.gets[b.key("shop")] != 1 || c.gets[b.key("blog")] != 1 {
			t.Fatalf("pass %d with no cache: %d ETag listings, %d LISTs, GETs %v; want one GET each of shop and blog", i, c.listETags, c.lists, c.gets)
		}
	}
	wantCols(t, b.row("shop"), "10.0.5.20", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())
	wantCols(t, b.row("blog"), "", "", 0)
}

// #1717: a fleet box has no change index, so its backstop is its only read
// of a changed policy. Paul's ruling (2026-12-06): every 5 minutes, at most
// 288 listings a day. Pinned as literals, so changing the constant fails here.
func TestTheFleetBackstopIsFiveMinutes(t *testing.T) {
	if FleetPolicyBackstop != 5*time.Minute {
		t.Fatalf("FleetPolicyBackstop = %s, want 5m (Paul, #1717)", FleetPolicyBackstop)
	}
	if got := NewPolicyCache(nil).WithBackstop(FleetPolicyBackstop).Backstop(); got != 5*time.Minute {
		t.Fatalf("a fleet cache's backstop is %s, want 5m", got)
	}
}

// A fleet box's periodic full pass sleeps 5 to 6 minutes after each pass
// (agent.go instancesLoop). Every such pass must find the backstop due, so a
// change written just after a listing lands at the very next pass, never the
// one after. Fails if the period carries jitter that can land past a pass.
func TestAFleetCacheListsAtEveryFloorPass(t *testing.T) {
	b := newBudgetFixture(t, false, "shop")
	b.cfg.Policies = NewPolicyCache(nil).WithBackstop(FleetPolicyBackstop)
	b.pass()
	b.cs.take()
	for i, gap := range []time.Duration{5 * time.Minute, 5*time.Minute + 5*time.Second, 6 * time.Minute, 5 * time.Minute} {
		signed := b.fx.now
		b.putPolicy("shop", apppolicy.Policy{Revision: uint64(i + 1), EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"})
		b.fx.now = b.fx.now.Add(gap)
		b.pass()
		c := b.cs.take()
		if c.listETags != 1 || c.totalGets() != 1 {
			t.Fatalf("floor pass %d, %s after the last: %d ETag listings, GETs %v; want the backstop to list and read the change", i, gap, c.listETags, c.gets)
		}
		wantCols(t, b.row("shop"), "10.0.5.20", "large", signed.Add(apppolicy.Lifetime).Unix())
	}
}

// The budget: at most 288 listings a day however often full passes run, and
// no GET for an unchanged policy.
func TestAFleetCacheListsAtMost288TimesADay(t *testing.T) {
	b := newBudgetFixture(t, false, "shop")
	b.putPolicy("shop", policyGrant)
	b.cfg.Policies = NewPolicyCache(nil).WithBackstop(FleetPolicyBackstop)
	b.pass()
	b.cs.take()
	b.passesFor(24*time.Hour, time.Minute)
	c := b.cs.take()
	if c.listETags > 288 || c.listETags < 287 || c.totalGets() != 0 {
		t.Fatalf("a day of passes every minute: %d ETag listings, GETs %v; want 287 or 288 listings and no GET", c.listETags, c.gets)
	}
}

// The default stays the change index's backstop.
func TestAPolicyCacheDefaultsToTheChangeIndexBackstop(t *testing.T) {
	if got := NewPolicyCache(nil).Backstop(); got != release.ChangeIndexBackstop {
		t.Fatalf("default backstop %s, want %s", got, release.ChangeIndexBackstop)
	}
	if c := NewPolicyCache(nil).WithBackstop(0); c.Backstop() != release.ChangeIndexBackstop || c.Exact() {
		t.Fatalf("WithBackstop(0): %s (exact %v), want the jittered default %s", c.Backstop(), c.Exact(), release.ChangeIndexBackstop)
	}
	// The default keeps its jitter: 30 to 33 minutes, not always 30.
	c := NewPolicyCache(nil)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	seen := map[time.Duration]bool{}
	for i := 0; i < 50; i++ {
		c.completeBackstop(now, revTicket{})
		d := c.next.Sub(now)
		if d < release.ChangeIndexBackstop || d >= release.ChangeIndexBackstop*11/10 {
			t.Fatalf("default backstop scheduled %s after a listing, want 30 to 33 minutes", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatalf("default backstop scheduled the same delay 50 times; want jitter")
	}
}

// Serial app-policy tokens (#1357): 32 lower-case hex characters, as the
// console writes them.
const (
	policyRevA = "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	policyRevB = "1b2c3d4e5f60718293a4b5c6d7e8f90a"
	policyRevC = "2c3d4e5f60718293a4b5c6d7e8f90a1b"
)

// newFleetBudgetFixture is a fleet box: no change index, the cache built as
// the agent builds a fleet box's, and its token seeded before the first pass.
func newFleetBudgetFixture(t *testing.T, apps ...string) *budgetFixture {
	t.Helper()
	b := newBudgetFixture(t, false, apps...)
	b.cfg.Policies = NewPolicyCache(nil).WithBackstop(FleetPolicyBackstop)
	b.cfg.Policies.NoteRevision(policyRevA)
	return b
}

// revPass is one fast-tick serial read handing rev to the cache, then the
// full pass it runs.
func (b *budgetFixture) revPass(rev string) {
	b.t.Helper()
	b.cfg.Policies.NoteRevision(rev)
	b.pass()
}

// wantListings fails unless c holds exactly n ETag listings and no plain
// LIST of control/app-policy/.
func (b *budgetFixture) wantListings(c counts, n int, what string) {
	b.t.Helper()
	if c.listETags != n || c.lists != 0 {
		b.t.Fatalf("%s: %d ETag listings, %d LISTs; want %d and 0", what, c.listETags, c.lists, n)
	}
}

// The first token seeds; any later different one, to or from "" included,
// marks a listing pending; an equal one changes nothing.
func TestPolicyCacheNoteRevisionSeedsThenMarksAnyChange(t *testing.T) {
	c := NewPolicyCache(nil)
	c.NoteRevision(policyRevA)
	if c.rev != policyRevA || !c.revSeen || c.revPending {
		t.Fatalf("after the first call: rev %q seen %v pending %v; want seeded, not pending", c.rev, c.revSeen, c.revPending)
	}
	c.NoteRevision(policyRevA)
	if c.revPending {
		t.Fatal("an equal token marked a listing pending")
	}
	for _, rev := range []string{"", policyRevB, policyRevA} {
		c.revPending = false
		c.NoteRevision(rev)
		if c.rev != rev || !c.revPending {
			t.Fatalf("token moved to %q: rev %q pending %v; want it noted and pending", rev, c.rev, c.revPending)
		}
	}
	// A cache whose first token is "" seeds "" and forces nothing.
	c = NewPolicyCache(nil)
	c.NoteRevision("")
	if !c.revSeen || c.revPending {
		t.Fatalf("an empty first token: seen %v pending %v; want seeded, not pending", c.revSeen, c.revPending)
	}
}

// Global constraint: zero added requests when no policy changed. A fleet
// box's serial moves every few seconds for unrelated reasons; with the token
// unchanged its full passes list only at the 5-minute backstop.
func TestAPolicyTokenUnchangedAddsNoRequest(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop", "cart")
	b.putPolicy("shop", policyGrant)
	b.putPolicy("cart", policyGrant)
	b.revPass(policyRevA) // boot: the first backstop lists
	b.wantListings(b.cs.take(), 1, "the first pass")
	for range 20 { // 4 minutes, inside the backstop
		b.fx.now = b.fx.now.Add(12 * time.Second)
		b.revPass(policyRevA)
	}
	b.wantNothing(b.cs.take(), "20 full passes with the token unchanged")
}

// A moved token lists on the next full pass, inside the backstop, and that
// pass returns the revoke: an egress entry removed and re-signed, then a
// policy deleted. Fails if a revoke waits for the 5-minute backstop.
func TestAMovedPolicyTokenListsAndAppliesTheRevoke(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop", "cart", "blog")
	for _, app := range []string{"shop", "cart", "blog"} {
		b.putPolicy(app, policyGrant)
	}
	b.revPass(policyRevA)
	b.cs.take()
	cartSigned := b.fx.now

	// One minute on, shop's egress entry is removed and re-signed.
	b.fx.now = b.fx.now.Add(PolicyRevisionClamp)
	signed := b.fx.now
	b.putPolicy("shop", apppolicy.Policy{Revision: 2, DefaultSize: "large"})
	b.revPass(policyRevB)
	c := b.cs.take()
	b.wantListings(c, 1, "the pass after the token moved")
	if c.totalGets() != 1 || c.gets[b.key("shop")] != 1 {
		t.Fatalf("the pass after the token moved: GETs %v; want only shop's key", c.gets)
	}
	wantCols(t, b.row("shop"), "", "large", signed.Add(apppolicy.Lifetime).Unix())
	wantCols(t, b.row("cart"), "10.0.5.20", "large", cartSigned.Add(apppolicy.Lifetime).Unix())

	// A minute later cart's policy is deleted: the listing no longer names
	// it, so it is gone with no GET.
	b.fx.now = b.fx.now.Add(PolicyRevisionClamp)
	if err := b.cs.DirStore.Delete(ctx, b.key("cart")); err != nil {
		t.Fatal(err)
	}
	b.revPass(policyRevC)
	c = b.cs.take()
	b.wantListings(c, 1, "the pass after the delete moved the token")
	if c.totalGets() != 0 {
		t.Fatalf("the pass after a delete: GETs %v; want none", c.gets)
	}
	wantCols(t, b.row("cart"), "", "", 0)
	wantCols(t, b.row("blog"), "10.0.5.20", "large", cartSigned.Add(apppolicy.Lifetime).Unix())

	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevC)
	b.wantNothing(b.cs.take(), "the pass after, token unchanged")
}

// A box that read A, missed B and read C still lists.
func TestAPolicyTokenMissedInBetweenStillLists(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop")
	b.revPass(policyRevA)
	b.cs.take()
	b.fx.now = b.fx.now.Add(2 * time.Minute)
	b.revPass(policyRevA)
	b.wantNothing(b.cs.take(), "the token unchanged")
	b.fx.now = b.fx.now.Add(2 * time.Second)
	b.revPass(policyRevC)
	b.wantListings(b.cs.take(), 1, "A then C")
}

// The clamp: a moved token is honoured at most once per PolicyRevisionClamp
// after the last listing; one that moves inside the window stays pending and
// lists at the first full pass past it. Fails if two edits a minute cost
// more than one listing, or if the second is dropped.
func TestAPolicyTokenListsAtMostOncePerClamp(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop")
	b.revPass(policyRevA)
	b.cs.take()
	b.fx.now = b.fx.now.Add(2 * time.Minute)
	first := b.fx.now
	b.revPass(policyRevB)
	b.wantListings(b.cs.take(), 1, "the first token move")

	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.putPolicy("shop", policyGrant)
	signed := b.fx.now
	b.revPass(policyRevC)
	b.wantNothing(b.cs.take(), "a second move 10 s after the listing")
	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevC)
	b.wantNothing(b.cs.take(), "a full pass 20 s after the listing")
	wantCols(t, b.row("shop"), "", "", 0)

	b.fx.now = first.Add(PolicyRevisionClamp)
	b.revPass(policyRevC)
	c := b.cs.take()
	b.wantListings(c, 1, "the first full pass a minute after the listing")
	if c.totalGets() != 1 || c.gets[b.key("shop")] != 1 {
		t.Fatalf("the pass past the clamp: GETs %v; want only shop's key", c.gets)
	}
	wantCols(t, b.row("shop"), "10.0.5.20", "large", signed.Add(apppolicy.Lifetime).Unix())
	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevC)
	b.wantNothing(b.cs.take(), "the pass after the pending listing ran")
}

// A failed listing leaves the moved token pending: the next pass lists
// again, and once that listing succeeds nothing is pending.
func TestAFailedPolicyListingKeepsTheTokenPending(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop")
	b.revPass(policyRevA)
	b.cs.take()
	b.cs.mu.Lock()
	b.cs.failList = true
	b.cs.mu.Unlock()
	b.fx.now = b.fx.now.Add(2 * time.Minute)
	b.revPass(policyRevB)
	b.wantListings(b.cs.take(), 1, "the failed listing")
	if !b.cfg.Policies.revPending {
		t.Fatal("a failed listing cleared the pending token")
	}

	b.cs.mu.Lock()
	b.cs.failList = false
	b.cs.mu.Unlock()
	b.fx.now = b.fx.now.Add(2 * time.Second)
	b.revPass(policyRevB)
	b.wantListings(b.cs.take(), 1, "the retry")
	if b.cfg.Policies.revPending {
		t.Fatal("the token is still pending after a listing succeeded")
	}
	b.fx.now = b.fx.now.Add(PolicyRevisionClamp)
	b.revPass(policyRevB)
	b.wantNothing(b.cs.take(), "a pass after the retry")
}

// A scoped pass never lists, even with a token pending; the next full pass
// does.
func TestAScopedPassNeverListsForAPendingPolicyToken(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop")
	b.revPass(policyRevA)
	b.cs.take()
	b.fx.now = b.fx.now.Add(2 * time.Minute)
	b.cfg.PolicyScope = func(acct, app string) bool { return acct == b.sqid && app == "shop" }
	b.revPass(policyRevB)
	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevB)
	b.wantNothing(b.cs.take(), "scoped passes with a token pending")
	b.cfg.PolicyScope = nil
	b.revPass(policyRevB)
	b.wantListings(b.cs.take(), 1, "the full pass after")
}

// revPending is the cache's pending flag, read under its own lock.
func (c *PolicyCache) revPendingNow() bool {
	c.revMu.Lock()
	defer c.revMu.Unlock()
	return c.revPending
}

// Fable final P2-1: the clamp counts only token-triggered listings. A
// periodic listing at T, then a token move at T+30s: the next full pass
// lists exactly once. Fails if a periodic listing opens a window in which a
// revoke waits for the next floor pass.
func TestAPeriodicListingDoesNotClampAMovedPolicyToken(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop")
	b.putPolicy("shop", policyGrant)
	b.revPass(policyRevA) // boot
	b.cs.take()
	b.fx.now = b.fx.now.Add(FleetPolicyBackstop)
	b.revPass(policyRevA) // the floor pass: a periodic listing at T
	b.wantListings(b.cs.take(), 1, "the periodic listing")

	b.fx.now = b.fx.now.Add(30 * time.Second)
	b.putPolicy("shop", apppolicy.Policy{Revision: 2, DefaultSize: "large"})
	b.revPass(policyRevB)
	c := b.cs.take()
	b.wantListings(c, 1, "a token move 30 s after a periodic listing")
	if c.totalGets() != 1 || c.gets[b.key("shop")] != 1 {
		t.Fatalf("the pass after the token moved: GETs %v; want only shop's key", c.gets)
	}
	wantCols(t, b.row("shop"), "", "large", b.fx.now.Add(apppolicy.Lifetime).Unix())
	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevB)
	b.wantNothing(b.cs.take(), "the pass after")
}

// Fable final P3: a listing that completed before the first token (the
// serial was held at boot) may predate a token move, so the seed is pending:
// one extra listing per agent start, and no more.
func TestAPolicyTokenSeededAfterAListingListsOnce(t *testing.T) {
	b := newBudgetFixture(t, false, "shop")
	b.cfg.Policies = NewPolicyCache(nil).WithBackstop(FleetPolicyBackstop)
	b.pass() // boot's listing, the serial still held: no token yet
	b.cs.take()
	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevA) // the seed
	b.wantListings(b.cs.take(), 1, "the first token after a listing")
	for range 5 {
		b.fx.now = b.fx.now.Add(20 * time.Second)
		b.revPass(policyRevA)
	}
	b.wantNothing(b.cs.take(), "passes after the seeded listing, token unchanged")
}

// Astra census P2: NoteRevision never waits for a listing in flight (read
// holds c.mu across it), and a token noted during a listing stays pending:
// the listing that began before it does not answer it. The in-flight
// listing was token-triggered, so the newer token lists at the first full
// pass PolicyRevisionClamp after it.
func TestAPolicyTokenNotedDuringAListingStaysPending(t *testing.T) {
	b := newFleetBudgetFixture(t, "shop")
	b.revPass(policyRevA)
	b.cs.take()
	b.fx.now = b.fx.now.Add(2 * time.Minute)
	listedAt := b.fx.now
	b.cfg.Policies.NoteRevision(policyRevB)

	started, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	b.cs.mu.Lock()
	b.cs.onList = func() { once.Do(func() { close(started); <-gate }) }
	b.cs.mu.Unlock()
	released := false
	unblock := func() {
		if !released {
			released = true
			close(gate)
		}
	}
	defer unblock()
	passErr := make(chan error, 1)
	go func() { passErr <- Reconcile(ctx, b.store, b.reg, b.cfg) }()
	<-started

	noted := make(chan struct{})
	go func() { b.cfg.Policies.NoteRevision(policyRevC); close(noted) }()
	select {
	case <-noted:
	case <-time.After(5 * time.Second):
		unblock()
		<-noted
		t.Fatal("NoteRevision waited for a listing in flight")
	}
	unblock()
	if err := <-passErr; err != nil {
		t.Fatal(err)
	}
	b.wantListings(b.cs.take(), 1, "the listing token B triggered")
	if !b.cfg.Policies.revPendingNow() {
		t.Fatal("a listing that began before token C was noted cleared it")
	}

	b.fx.now = listedAt.Add(10 * time.Second)
	b.pass()
	b.wantNothing(b.cs.take(), "a full pass inside the clamp")
	b.fx.now = listedAt.Add(PolicyRevisionClamp)
	b.pass()
	b.wantListings(b.cs.take(), 1, "the first full pass past the clamp")
	if b.cfg.Policies.revPendingNow() {
		t.Fatal("token C still pending after a listing that began after it")
	}
	b.fx.now = b.fx.now.Add(10 * time.Second)
	b.revPass(policyRevC)
	b.wantNothing(b.cs.take(), "the pass after")
}
