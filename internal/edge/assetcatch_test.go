package edge

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

func TestCanonicalAssetPathTable(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"/assets/app.js", true},
		{"/assets/dir/", true},
		{"/assets/", true},
		{"/assets/app.js?v=2", true},
		{"/assets//app.js", false},
		{"/assets/./app.js", false},
		{"/assets/.", false},
		{"/assets/../x", false},
		{"/assets/dir/..", false},
		{"/assets/%61pp.js", false},
		{"/assets/a%2Fb.js", false},
		{"/assets/dir//", false},
	}
	for _, c := range cases {
		u, err := url.ParseRequestURI(c.raw)
		if err != nil {
			t.Fatalf("%q: %v", c.raw, err)
		}
		if got := canonicalAssetPath(u); got != c.want {
			t.Errorf("canonicalAssetPath(%q) = %v, want %v (Path %q RawPath %q)", c.raw, got, c.want, u.Path, u.RawPath)
		}
	}
	// Paths no request line produces: built by hand.
	for _, p := range []string{"", "assets/app.js"} {
		if canonicalAssetPath(&url.URL{Path: p}) {
			t.Errorf("canonicalAssetPath(Path %q) = true, want false", p)
		}
	}
	if canonicalAssetPath(nil) {
		t.Error("nil URL must not be canonical")
	}
}

func TestAssetPrefixMatch(t *testing.T) {
	paths := []string{"/assets/", "/_app/immutable/"}
	for p, want := range map[string]bool{
		"/assets/app.js":         true,
		"/assets/":               true,
		"/_app/immutable/x/y.js": true,
		"/assets":                false,
		"/assetsx/app.js":        false,
		"/Assets/app.js":         false,
		"/other/assets/app.js":   false,
		"/":                      false,
		"":                       false,
	} {
		if got := assetPrefixMatch(paths, p); got != want {
			t.Errorf("assetPrefixMatch(%q) = %v, want %v", p, got, want)
		}
	}
	if assetPrefixMatch(nil, "/assets/app.js") {
		t.Error("no declared paths must match nothing")
	}
	if assetPrefixMatch([]string{""}, "/assets/app.js") {
		t.Error("an empty prefix must match nothing")
	}
}

func TestAssetKeyCarriesOwnerAndGen(t *testing.T) {
	u, _ := url.ParseRequestURI("/assets/app.js?v=2")
	base := HostAssets{Account: "acct", App: "shop", Gen: "g1", Paths: []string{"/assets/"}}
	k := assetKey(base, "shop.example.com", u)
	want := assetcache.Key{Account: "acct", App: "shop", Gen: "g1", Host: "shop.example.com", Path: "/assets/app.js", RawQuery: "v=2"}
	if k != want {
		t.Fatalf("key = %+v, want %+v", k, want)
	}
	id := k.ID()

	other := base
	other.Gen = "g2"
	if assetKey(other, "shop.example.com", u).ID() == id {
		t.Error("a different gen must change the ID")
	}
	other = base
	other.App = "blog"
	if assetKey(other, "shop.example.com", u).ID() == id {
		t.Error("a different app must change the ID")
	}
	other = base
	other.Account = "acct2"
	if assetKey(other, "shop.example.com", u).ID() == id {
		t.Error("a different account must change the ID")
	}
	if assetKey(base, "other.example.com", u).ID() == id {
		t.Error("a different host must change the ID")
	}
	u3, _ := url.ParseRequestURI("/assets/app.js?v=3")
	if assetKey(base, "shop.example.com", u3).ID() == id {
		t.Error("a different raw query must change the ID")
	}
	if assetKey(base, "shop.example.com", u).ID() != id {
		t.Error("the same inputs must give the same ID")
	}
}

func TestFlightSharesOnlyAnEntry(t *testing.T) {
	var f assetFlight
	leader, _, done := f.join("k")
	if !leader {
		t.Fatal("first join must lead")
	}
	const n = 5
	var wg sync.WaitGroup
	got := make([]bool, n)
	ents := make([]*assetcache.Entry, n)
	for i := 0; i < n; i++ {
		l, wait, _ := f.join("k")
		if l {
			t.Fatalf("join %d led while a flight was open", i)
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ents[i], got[i] = wait(context.Background())
		}(i)
	}
	done(nil)
	wg.Wait()
	for i := range got {
		if got[i] || ents[i] != nil {
			t.Errorf("waiter %d got (%v, %v) after a leader with no entry", i, ents[i], got[i])
		}
	}

	// With an entry, every waiter gets that entry.
	leader, _, done = f.join("k")
	if !leader {
		t.Fatal("a finished flight must be forgotten: the next join leads")
	}
	e := &assetcache.Entry{}
	var waits []func(context.Context) (*assetcache.Entry, bool)
	for i := 0; i < n; i++ {
		_, w, _ := f.join("k")
		waits = append(waits, w)
	}
	done(e)
	for i, w := range waits {
		if g, ok := w(context.Background()); !ok || g != e {
			t.Errorf("waiter %d: (%p, %v), want the shared entry", i, g, ok)
		}
	}
	// done is idempotent.
	done(nil)
}

func TestFlightIdsAreIndependent(t *testing.T) {
	var f assetFlight
	a, _, da := f.join("a")
	b, _, db := f.join("b")
	defer da(nil)
	defer db(nil)
	if !a || !b {
		t.Fatal("different ids must each lead")
	}
}

func TestFlightCapsWaiters(t *testing.T) {
	if assetMaxWaiters != 32 {
		t.Fatalf("assetMaxWaiters = %d, want 32", assetMaxWaiters)
	}
	var f assetFlight
	_, _, done := f.join("k")
	var waits []func(context.Context) (*assetcache.Entry, bool)
	for i := 0; i < assetMaxWaiters; i++ {
		l, w, _ := f.join("k")
		if l {
			t.Fatalf("waiter %d led", i)
		}
		waits = append(waits, w)
	}
	l, over, overDone := f.join("k")
	if l {
		t.Fatal("the 33rd join must not lead")
	}
	start := time.Now()
	if e, ok := over(context.Background()); ok || e != nil {
		t.Fatalf("the 33rd waiter got (%v, %v), want false", e, ok)
	}
	if time.Since(start) > time.Second {
		t.Fatal("the 33rd waiter must return at once")
	}
	overDone(&assetcache.Entry{}) // a refused joiner's done must not finish the flight
	e := &assetcache.Entry{}
	done(e)
	for i, w := range waits {
		if g, ok := w(context.Background()); !ok || g != e {
			t.Errorf("admitted waiter %d lost the entry", i)
		}
	}
}

func TestFlightWaiterSlotFreesWhenItLeaves(t *testing.T) {
	var f assetFlight
	_, _, done := f.join("k")
	defer done(nil)
	old := assetWaitTimeout
	assetWaitTimeout = 5 * time.Millisecond
	t.Cleanup(func() { assetWaitTimeout = old })
	for i := 0; i < 3*assetMaxWaiters; i++ {
		l, w, _ := f.join("k")
		if l {
			t.Fatal("led")
		}
		if _, ok := w(context.Background()); ok {
			t.Fatal("no entry yet")
		}
	}
	// Every one of those joined as a waiter (none was refused for the cap):
	// a refused joiner returns at once, an admitted one waits out the timeout.
	// Count by timing is flaky, so check the slot count directly.
	f.mu.Lock()
	c := f.m["k"]
	n := c.waiters
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d waiter slots still held after every waiter left", n)
	}
}

func TestFlightWaitTimesOut(t *testing.T) {
	if assetWaitTimeout != 10*time.Second {
		t.Fatalf("assetWaitTimeout = %v, want 10s", assetWaitTimeout)
	}
	old := assetWaitTimeout
	assetWaitTimeout = 30 * time.Millisecond
	t.Cleanup(func() { assetWaitTimeout = old })

	var f assetFlight
	_, _, done := f.join("k")
	defer done(nil)
	_, wait, _ := f.join("k")
	start := time.Now()
	e, ok := wait(context.Background())
	if ok || e != nil {
		t.Fatalf("timed-out wait got (%v, %v)", e, ok)
	}
	if d := time.Since(start); d < 20*time.Millisecond || d > 2*time.Second {
		t.Fatalf("wait returned after %v, want about 30ms", d)
	}
}

func TestFlightWaitEndsWithContext(t *testing.T) {
	var f assetFlight
	_, _, done := f.join("k")
	defer done(nil)
	_, wait, _ := f.join("k")
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan bool, 1)
	go func() { _, ok := wait(ctx); res <- ok }()
	cancel()
	select {
	case ok := <-res:
		if ok {
			t.Fatal("a cancelled wait must report false")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wait ignored its context")
	}
}

func TestFlightLeaderWaitIsFalse(t *testing.T) {
	var f assetFlight
	l, wait, done := f.join("k")
	defer done(nil)
	if !l {
		t.Fatal("must lead")
	}
	if e, ok := wait(context.Background()); ok || e != nil {
		t.Fatal("the leader's own wait must report false")
	}
}
