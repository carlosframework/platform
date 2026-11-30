package edge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// putRawClaim writes one claim body straight into the store, past every
// attach rule, so a test can lay out exactly the claims it means to.
func putRawClaim(t *testing.T, s release.Store, host, body string) {
	t.Helper()
	if _, err := s.Put(context.Background(), domains.ClaimKey(host), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

func putClaimAs(t *testing.T, s release.Store, c domains.Claim) {
	t.Helper()
	c.Schema = 1
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	putRawClaim(t, s, c.Host, string(b))
}

func listedClaims(t *testing.T, d *storeDoor) []string {
	t.Helper()
	w := doorDo(d, "GET", "/store/list?prefix=domains/", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("claim listing = %d %s", w.Code, w.Body.String())
	}
	var keys []string
	if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

const claimTestApps = "oncarlos.com"

func putInstanceRecord(t *testing.T, s release.Store, account, app, host string) {
	t.Helper()
	if _, err := s.Put(context.Background(), release.AppPrefix(account, app)+"instances/"+host+".json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
}

// TestStoreDoorClaimListingIsOwnOnly (H5-M8): a fleet token lists its own
// account's claims, pending ones included, and never another account's,
// pending or not, wherever it sits: one label under the account's own
// instance catch-all parent (at an instance's label or not), under its
// account namespace at any depth (at a host of its own or not), deeper, or
// anywhere else. A body that does not decode is nobody's; one of a newer
// schema still carries its account.
func TestStoreDoorClaimListingIsOwnOnly(t *testing.T) {
	d, store := newTestDoor(t)
	d.fleetAccount = func(string) (string, bool) { return "bdq", true }
	mine := func(host string, pending bool) domains.Claim {
		return domains.Claim{Host: host, Account: "bdq", App: "web", Pending: pending}
	}
	theirs := func(host string, pending bool) domains.Claim {
		return domains.Claim{Host: host, Account: "bcd", App: "shop", Pending: pending}
	}
	// An active instance catch-all, with instances at beta and acme.
	putClaimAs(t, store, mine("teams.example.com", false))
	putClaimAs(t, store, domains.Claim{Host: "*.teams.example.com", Account: "bdq", App: "web", Instances: true})
	putInstanceRecord(t, store, "bdq", "web", "beta.bdq."+claimTestApps)
	putInstanceRecord(t, store, "bdq", "web", "acme.bdq."+claimTestApps)
	// An active account namespace, with an instance and a canary host.
	if _, created, err := domains.AttachAccountNamespace(context.Background(), store, "harbour", claimTestApps, "bdq", "2026-11-11T00:00:00Z", "ops@example.com"); err != nil || !created {
		t.Fatalf("hold: %v %v", created, err)
	}
	putInstanceRecord(t, store, "bdq", "shop", "team.bdq."+claimTestApps)
	if _, err := store.Put(context.Background(), release.AppPrefix("bdq", "shop")+"channels/canary/c1.json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	putClaimAs(t, store, mine("pend.example.net", true))
	putRawClaim(t, store, "future.example.io", `{"schema":99,"host":"future.example.io","account":"bdq"}`)

	putClaimAs(t, store, theirs("beta.teams.example.com", false))
	putClaimAs(t, store, theirs("acme.teams.example.com", true))
	putClaimAs(t, store, theirs("launch.teams.example.com", true))
	putClaimAs(t, store, theirs("a.beta.teams.example.com", false))
	putClaimAs(t, store, theirs("team.harbour."+claimTestApps, false))
	putClaimAs(t, store, theirs("shop.harbour."+claimTestApps, true))
	putClaimAs(t, store, theirs("c1.shop.harbour."+claimTestApps, false))
	putClaimAs(t, store, theirs("x.team.harbour."+claimTestApps, false))
	putClaimAs(t, store, theirs("x.pend.example.net", false))
	putClaimAs(t, store, theirs("theirs.example.org", false))
	putClaimAs(t, store, theirs("secret.example.org", true))
	putClaimAs(t, store, domains.Claim{Host: "*.theirs.example.org", Account: "bcd", App: "shop", Instances: true})
	putRawClaim(t, store, "junk.teams.example.com", "not json")

	got := strings.Join(listedClaims(t, d), "\n")
	want := strings.Join([]string{
		domains.ClaimKey(domains.NamespaceHost("harbour", claimTestApps)),
		domains.ClaimKey("*.teams.example.com"),
		domains.ClaimKey("future.example.io"),
		domains.ClaimKey("pend.example.net"),
		domains.ClaimKey("teams.example.com"),
	}, "\n")
	if got != want {
		t.Fatalf("listing:\n%s\nwant:\n%s", got, want)
	}

	// The other account's fleet sees its own claims, and none of these.
	other, _ := newTestDoor(t)
	other.store = store
	other.fleetAccount = func(string) (string, bool) { return "bcd", true }
	for _, k := range listedClaims(t, other) {
		if strings.Contains(k, "bdq") || k == domains.ClaimKey("teams.example.com") || k == domains.ClaimKey("pend.example.net") {
			t.Fatalf("bcd's listing names bdq's claim %s", k)
		}
	}
	if keys := listedClaims(t, other); len(keys) != 12 {
		t.Fatalf("bcd's listing = %v, want its own 12 claims", keys)
	}
}

// claimReadCounter is a ModLister over a DirStore whose stamps are fixed in
// the past (so the settle bound never applies) and moved by hand, counting
// the claim GETs that reach it and failing the ones a test asks it to.
// onGet, when set, runs after each claim GET is counted; gate, when set,
// holds every listing until it is closed.
type claimReadCounter struct {
	*release.DirStore
	mu       sync.Mutex
	mods     map[string]time.Time
	gets     int
	listings int
	fails    map[string]bool
	onGet    func(n int)
	gate     chan struct{}
}

func newClaimReadCounter(dir *release.DirStore) *claimReadCounter {
	return &claimReadCounter{DirStore: dir, mods: map[string]time.Time{}, fails: map[string]bool{}}
}

func (c *claimReadCounter) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	c.mu.Lock()
	c.listings++
	gate := c.gate
	c.mu.Unlock()
	if gate != nil {
		<-gate
	}
	keys, err := c.DirStore.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]release.KeyMod, 0, len(keys))
	for _, k := range keys {
		m, ok := c.mods[k]
		if !ok {
			m = time.Unix(1_700_000_000, 0)
			c.mods[k] = m
		}
		out = append(out, release.KeyMod{Key: k, Mod: m})
	}
	return out, nil
}

func (c *claimReadCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.mu.Lock()
	n := 0
	if strings.HasPrefix(key, domains.ClaimsPrefix) {
		c.gets++
		n = c.gets
	}
	fail, onGet := c.fails[key], c.onGet
	c.mu.Unlock()
	if n > 0 && onGet != nil {
		onGet(n)
	}
	if fail {
		return nil, "", errors.New("store blip")
	}
	return c.DirStore.Get(ctx, key)
}

// touch moves key's stamp, so the next fold reads its body again.
func (c *claimReadCounter) touch(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mods[key] = c.mods[key].Add(time.Second)
}

func (c *claimReadCounter) setFail(key string, fail bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fails[key] = fail
}

func (c *claimReadCounter) claimGets() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets
}

func (c *claimReadCounter) counts() (listings, gets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listings, c.gets
}

func (c *claimReadCounter) setGate(g chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gate = g
}

// TestStoreDoorClaimListingCostAndFailure: the listing costs the edge what
// the box's own claim cache costs (one listing, and a GET only for a claim
// whose stamp moved). A claim whose stamp is unchanged keeps the account its
// last settled read found, so another account's is left out with no GET,
// whatever the store would say now. A claim the door had to read and could
// not (never read, or its stamp moved) has unknown ownership and fails the
// listing: the box's pass then changes nothing.
func TestStoreDoorClaimListingCostAndFailure(t *testing.T) {
	d, dir := newTestDoor(t)
	store := newClaimReadCounter(dir)
	d.store = store
	putClaimAs(t, dir, domains.Claim{Host: "own.example.com", Account: testSqid, App: "web"})
	putClaimAs(t, dir, domains.Claim{Host: "theirs.example.org", Account: "zz99", App: "shop"})

	want := domains.ClaimKey("own.example.com")
	list := func(what string) {
		t.Helper()
		if got := strings.Join(listedClaims(t, d), " "); got != want {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
	fails := func(what string) {
		t.Helper()
		if w := doorDo(d, "GET", "/store/list?prefix=domains/", "", nil); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "domains/") {
			t.Fatalf("%s = %d %q, want the door's 502 store error", what, w.Code, w.Body.String())
		}
	}
	list("first listing")
	list("steady listing")
	if n := store.claimGets(); n != 2 {
		t.Fatalf("two listings cost %d claim GETs, want 2 (the first fold's)", n)
	}

	// Another account's claim, stamp unchanged: no GET, still left out.
	theirs := domains.ClaimKey("theirs.example.org")
	store.setFail(theirs, true)
	list("listing over an unchanged claim the store cannot read")
	if n := store.claimGets(); n != 2 {
		t.Fatalf("an unchanged claim was read again (%d GETs)", n)
	}
	// Its stamp moves and the read fails: whose it is now is unknown.
	store.touch(theirs)
	fails("listing with a changed claim that cannot be read")
	store.setFail(theirs, false)
	list("listing once it reads")

	// This account's own goes unreadable: the listing fails.
	own := domains.ClaimKey("own.example.com")
	store.setFail(own, true)
	store.touch(own)
	fails("listing with this account's unreadable claim")
	store.setFail(own, false)
	list("listing once that reads")

	// A claim never read: unknown too.
	fresh := domains.ClaimKey("fresh.example.org")
	putClaimAs(t, dir, domains.Claim{Host: "fresh.example.org", Account: "zz99", App: "shop"})
	store.setFail(fresh, true)
	fails("listing with a never-read unreadable claim")
	store.setFail(fresh, false)
	list("listing once the new claim reads")
}

// TestClaimFoldKeepsProgressWhenCancelled: a fold cut off part way (its
// request gone) still publishes every body it read, so the next fold reads
// only the rest. Without it a cold edge with more claims than one request
// can read in time never converges.
func TestClaimFoldKeepsProgressWhenCancelled(t *testing.T) {
	_, dir := newTestDoor(t)
	store := newClaimReadCounter(dir)
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com"} {
		putClaimAs(t, dir, domains.Claim{Host: h, Account: "zz99", App: "shop"})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.onGet = func(n int) {
		if n == 2 {
			cancel()
		}
	}
	entries, err := foldClaims(ctx, store, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled fold: err = %v, want context.Canceled", err)
	}
	read := 0
	for _, e := range entries {
		if e.known {
			read++
		}
	}
	if read != 2 {
		t.Fatalf("cancelled fold published %d read entries (%v), want the 2 it read", read, entries)
	}
	store.onGet = nil
	entries, err = foldClaims(context.Background(), store, entries)
	if gets := store.claimGets(); err != nil || len(entries) != 4 || gets != 4 {
		t.Fatalf("resumed fold: %d entries after %d GETs, err %v; want 4 after 4 (the 2 left)", len(entries), gets, err)
	}
}

// TestStoreDoorClaimListingTransferWithFailedRead: a claim whose stamp moved
// and whose body then fails to read has unknown ownership, whatever it said
// before. Here it passed from another account to this one; a listing that
// left it out on the strength of the old owner would tell the box it holds
// no such claim, and its pass would remove the claim's rows. The listing
// fails instead (502), so the pass changes nothing.
func TestStoreDoorClaimListingTransferWithFailedRead(t *testing.T) {
	d, dir := newTestDoor(t)
	store := newClaimReadCounter(dir)
	d.store = store
	putClaimAs(t, dir, domains.Claim{Host: "own.example.com", Account: testSqid, App: "web"})
	putClaimAs(t, dir, domains.Claim{Host: "moving.example.com", Account: "zz99", App: "shop"})
	if got := strings.Join(listedClaims(t, d), " "); got != domains.ClaimKey("own.example.com") {
		t.Fatalf("before the transfer: %v", got)
	}
	key := domains.ClaimKey("moving.example.com")
	if err := dir.Delete(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	putClaimAs(t, dir, domains.Claim{Host: "moving.example.com", Account: testSqid, App: "web"})
	store.touch(key)
	store.setFail(key, true)
	if w := doorDo(d, "GET", "/store/list?prefix=domains/", "", nil); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "domains/") {
		t.Fatalf("listing after a transfer whose body failed to read = %d %q, want the door's 502", w.Code, w.Body.String())
	}
	store.setFail(key, false)
	want := domains.ClaimKey("moving.example.com") + " " + domains.ClaimKey("own.example.com")
	if got := strings.Join(listedClaims(t, d), " "); got != want {
		t.Fatalf("once it reads: %v, want %v", got, want)
	}
}

// waitUntil polls done until it holds, failing the test after 10 s.
func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// TestClaimListingSingleFlight: at most one claim refresh runs per edge.
// Concurrent cold callers wait on it and share its result (one listing, one
// GET per claim between them); a caller that goes away does not stop it; a
// caller arriving mid-fold joins it rather than starting a second one; and
// what it read is published whole, so the next refresh reads nothing again.
// With one refresh at a time, an older fold can never publish over a newer
// one's entries.
func TestClaimListingSingleFlight(t *testing.T) {
	_, dir := newTestDoor(t)
	store := newClaimReadCounter(dir)
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		putClaimAs(t, dir, domains.Claim{Host: h, Account: "zz99", App: "shop"})
	}
	var cache claimOwnerCache
	waiting := func(n int) func() bool {
		return func() bool {
			cache.mu.Lock()
			defer cache.mu.Unlock()
			return cache.inflight != nil && cache.inflight.waiters == n
		}
	}

	store.setGate(make(chan struct{}))
	const callers = 8
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() {
			entries, err := cache.snapshot(context.Background(), store)
			if err == nil && len(entries) != 3 {
				err = errors.New("short result")
			}
			errs <- err
		}()
	}
	waitUntil(t, "8 waiting callers", waiting(callers))
	close(store.gate)
	for i := 0; i < callers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("caller: %v", err)
		}
	}
	if listings, gets := store.counts(); listings != 1 || gets != 3 {
		t.Fatalf("8 concurrent cold callers cost %d listings and %d GETs, want 1 and 3", listings, gets)
	}

	// One caller goes away mid-fold, another joins it.
	for _, h := range []string{"a.example.com", "b.example.com"} {
		store.touch(domains.ClaimKey(h))
	}
	store.setGate(make(chan struct{}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, err := cache.snapshot(ctx, store)
		errs <- err
	}()
	waitUntil(t, "the first caller", waiting(1))
	go func() {
		_, err := cache.snapshot(context.Background(), store)
		errs <- err
	}()
	waitUntil(t, "the second caller to join", waiting(2))
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("departed caller: err = %v, want context.Canceled", err)
	}
	close(store.gate)
	if err := <-errs; err != nil {
		t.Fatalf("joined caller: %v", err)
	}
	if listings, gets := store.counts(); listings != 2 || gets != 5 {
		t.Fatalf("after the shared refresh: %d listings, %d GETs; want 2 and 5 (one fold, the 2 changed claims)", listings, gets)
	}
	store.setGate(nil)
	if _, err := cache.snapshot(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if _, gets := store.counts(); gets != 5 {
		t.Fatalf("the refresh's entries were not all published: the next one read %d bodies again", gets-5)
	}
}

// TestClaimListingAdmission: claim listings are admitted before any work,
// globally and per account. An account at its cap gets 503 with a
// Retry-After, and another account is still admitted.
func TestClaimListingAdmission(t *testing.T) {
	defer func(g, a int) { claimListingsMax, claimListingsPerAccount = g, a }(claimListingsMax, claimListingsPerAccount)
	claimListingsMax, claimListingsPerAccount = 3, 2
	d, store := newTestDoor(t)
	putClaimAs(t, store, domains.Claim{Host: "own.example.com", Account: testSqid, App: "web"})

	var held []func()
	for i := 0; i < 2; i++ {
		release, ok := d.claims.admit(testSqid)
		if !ok {
			t.Fatalf("admission %d of %s's 2 refused", i+1, testSqid)
		}
		held = append(held, release)
	}
	w := doorDo(d, "GET", "/store/list?prefix=domains/", "", nil)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || strings.Contains(w.Body.String(), "domains/") {
		t.Fatalf("listing past the account's cap = %d %q (Retry-After %q), want 503 with Retry-After", w.Code, w.Body.String(), w.Header().Get("Retry-After"))
	}
	other, ok := d.claims.admit("zz99")
	if !ok {
		t.Fatal("another account was refused while only " + testSqid + " was at its cap")
	}
	if _, ok := d.claims.admit("qq77"); ok {
		t.Fatal("a fourth listing was admitted past the global cap of 3")
	}
	other()
	for _, release := range held {
		release()
	}
	if keys := listedClaims(t, d); len(keys) != 1 {
		t.Fatalf("listing once admitted = %v", keys)
	}
}
