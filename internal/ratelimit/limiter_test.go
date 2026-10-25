package ratelimit

import (
	"net/netip"
	"sync"
	"testing"
	"time"
)

const host = "shop.example.com"

// fakeClock is a settable clock, safe to read from many goroutines.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)} }

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func eff(busyAt, share, rate, burst int) Effective {
	return Effective{BusyAt: busyAt, Base: Rule{ClientShare: share, Rate: rate, Burst: burst}}
}

func v4(s string) netip.Prefix { return netip.PrefixFrom(netip.MustParseAddr(s), 32) }

// v6 returns the i-th /64 under 2001:db8::/32, for tests that need many clients.
func v6(i int) netip.Prefix {
	var b [16]byte
	b[0], b[1], b[2], b[3] = 0x20, 0x01, 0x0d, 0xb8
	b[4], b[5], b[6], b[7] = byte(i>>24), byte(i>>16), byte(i>>8), byte(i)
	return netip.PrefixFrom(netip.AddrFrom16(b), 64)
}

func (l *Limiter) tracked() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// heldBy is the slot count of client's base-rule entry, -1 when it is not tracked.
func (l *Limiter) heldBy(client netip.Prefix) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key{host: host, rule: "", client: client}]
	if e == nil {
		return -1
	}
	return e.holders
}

func admit(t *testing.T, l *Limiter, e Effective, c netip.Prefix, path string) (*Ticket, Decision, time.Duration) {
	t.Helper()
	return l.Admit(host, e, c, path, true, false)
}

func TestAdmitQuietInstanceNeverSheds(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := Resolve(Settings{BusyAt: 64}, Ceiling{})
	a := v4("203.0.113.7")
	for i := range 63 {
		if tk, d, _ := admit(t, l, e, a, "/"); d != Allow || tk == nil {
			t.Fatalf("admit %d: %v, ticket %v", i+1, d, tk)
		}
	}
	if tk, d, ra := admit(t, l, e, a, "/"); d != Allow || tk == nil || ra != 0 {
		t.Fatalf("64th admit on a quiet instance: %v retry %v, want Allow", d, ra)
	}
	if got := l.InFlight(host); got != 64 {
		t.Fatalf("InFlight = %d, want 64", got)
	}
}

func TestAdmitBusyShedsHeaviestOnly(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(4, 2, 300, 1000)
	a, b, c := v4("203.0.113.1"), v4("203.0.113.2"), v4("198.51.100.3")
	var aTickets []*Ticket
	for range 2 {
		tk, d, _ := admit(t, l, e, a, "/")
		if d != Allow {
			t.Fatalf("A: %v", d)
		}
		aTickets = append(aTickets, tk)
		if _, d, _ := admit(t, l, e, b, "/"); d != Allow {
			t.Fatalf("B: %v", d)
		}
	}
	if tk, d, ra := admit(t, l, e, a, "/"); d != Shed || tk != nil || ra != time.Second {
		t.Fatalf("A while busy: %v ticket %v retry %v, want Shed nil 1s", d, tk, ra)
	}
	if tk, d, _ := admit(t, l, e, c, "/"); d != Allow || tk == nil {
		t.Fatalf("fresh client C while busy: %v, want Allow", d)
	}
	aTickets[0].Release()
	if tk, d, _ := admit(t, l, e, a, "/"); d != Allow || tk == nil {
		t.Fatalf("A after releasing one: %v, want Allow", d)
	}
}

func TestBackstopBucket(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 10, 20)
	a := v4("203.0.113.9")
	for i := range 20 {
		tk, d, _ := admit(t, l, e, a, "/")
		if d != Allow {
			t.Fatalf("admit %d: %v", i+1, d)
		}
		tk.Release()
	}
	if tk, d, ra := admit(t, l, e, a, "/"); d != OverCeiling || tk != nil || ra != time.Second {
		t.Fatalf("21st: %v ticket %v retry %v, want OverCeiling nil 1s", d, tk, ra)
	}
	clk.add(100 * time.Millisecond)
	tk, d, _ := admit(t, l, e, a, "/")
	if d != Allow {
		t.Fatalf("after 100ms: %v, want Allow", d)
	}
	tk.Release()
	if _, d, _ := admit(t, l, e, a, "/"); d != OverCeiling {
		t.Fatalf("second after 100ms: %v, want OverCeiling", d)
	}
}

func TestBackstopRetryAfterRoundsUp(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 1, 1)
	a := v4("203.0.113.9")
	tk, d, _ := admit(t, l, e, a, "/")
	if d != Allow {
		t.Fatalf("first: %v", d)
	}
	tk.Release()
	if _, d, ra := admit(t, l, e, a, "/"); d != OverCeiling || ra != time.Second {
		t.Fatalf("second at t0: %v retry %v, want OverCeiling 1s", d, ra)
	}
	clk.add(200 * time.Millisecond)
	if _, d, ra := admit(t, l, e, a, "/"); d != OverCeiling || ra != time.Second {
		t.Fatalf("at t0+200ms: %v retry %v, want OverCeiling 1s", d, ra)
	}
	clk.add(799 * time.Millisecond)
	if _, d, ra := admit(t, l, e, a, "/"); d != OverCeiling || ra != time.Second {
		t.Fatalf("at t0+999ms: %v retry %v, want OverCeiling 1s (never below 1s)", d, ra)
	}
}

func TestPathRuleSeparateAllowance(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 1, 1)
	e.Paths = []PathRule{{Prefix: "/api/", Rule: Rule{ClientShare: 16, Rate: 100, Burst: 100}}}
	a := v4("203.0.113.4")
	tk, d, _ := admit(t, l, e, a, "/")
	if d != Allow {
		t.Fatalf("base first: %v", d)
	}
	tk.Release()
	if _, d, _ := admit(t, l, e, a, "/index.html"); d != OverCeiling {
		t.Fatalf("base exhausted: %v, want OverCeiling", d)
	}
	for i := range 100 {
		tk, d, _ := admit(t, l, e, a, "/api/x")
		if d != Allow {
			t.Fatalf("/api/x %d after base exhausted: %v, want Allow", i+1, d)
		}
		tk.Release()
	}
	// A second client spends only /api/ allowance; its base bucket is untouched.
	b := v4("203.0.113.5")
	for range 50 {
		tk, _, _ := admit(t, l, e, b, "/api/y")
		tk.Release()
	}
	if tk, d, _ := admit(t, l, e, b, "/"); d != Allow || tk == nil {
		t.Fatalf("base after /api/ use: %v, want Allow", d)
	}
}

// A path rule's state belongs to its prefix, not to where the rule sorts:
// inserting /checkout/ ahead of /api/ while /api/ requests are outstanding
// leaves /api/'s held slots and spent tokens with /api/, gives /checkout/ a
// fresh allowance, and every release still balances.
func TestPathRuleStateFollowsPrefix(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	a := v4("203.0.113.4")
	apiOnly := Resolve(Settings{BusyAt: 1, Paths: []PathRule{
		{Prefix: "/api/", Rule: Rule{ClientShare: 1, Rate: 1, Burst: 1}},
	}}, Ceiling{})
	withCheckout := Resolve(Settings{BusyAt: 1, Paths: []PathRule{
		{Prefix: "/api/", Rule: Rule{ClientShare: 1, Rate: 1, Burst: 1}},
		{Prefix: "/checkout/", Rule: Rule{ClientShare: 1, Rate: 1, Burst: 1}},
	}}, Ceiling{})
	if withCheckout.Paths[0].Prefix != "/checkout/" {
		t.Fatalf("paths = %+v, want /checkout/ sorted ahead of /api/", withCheckout.Paths)
	}

	// /api/ holds a slot and has spent its one token.
	api, d, _ := admit(t, l, apiOnly, a, "/api/x")
	if d != Allow || api == nil {
		t.Fatalf("/api/ first: %v ticket %v, want Allow", d, api)
	}

	// /checkout/ starts fresh: no slot held, a full bucket.
	checkout, d, _ := admit(t, l, withCheckout, a, "/checkout/pay")
	if d != Allow || checkout == nil {
		t.Fatalf("/checkout/ after the rule was inserted: %v, want Allow: it must not inherit /api/'s slot or tokens", d)
	}
	// /api/ keeps its held slot (shed while busy) and its empty bucket.
	if _, d, _ := admit(t, l, withCheckout, a, "/api/y"); d != OverCeiling {
		t.Fatalf("/api/ after /checkout/ was inserted: %v, want OverCeiling: its spent token must stay spent", d)
	}
	clk.add(time.Second)
	if _, d, _ := admit(t, l, withCheckout, a, "/api/y"); d != Shed {
		t.Fatalf("/api/ with a refilled token while it holds its share: %v, want Shed: its held slot must stay with it", d)
	}

	api.Release()
	checkout.Release()
	if got := l.InFlight(host); got != 0 {
		t.Fatalf("InFlight = %d after both released, want 0", got)
	}
	l.mu.Lock()
	for k, e := range l.entries {
		if e.holders != 0 {
			t.Errorf("entry %+v holds %d after every release, want 0", k, e.holders)
		}
	}
	l.mu.Unlock()
}

func TestHoldSlotFalseTakesNoSlot(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 300, 1000)
	a := v4("203.0.113.4")
	held, _, _ := admit(t, l, e, a, "/")
	before := l.InFlight(host)
	tk, d, _ := l.Admit(host, e, a, "/ws", false, false)
	if d != Allow {
		t.Fatalf("upgrade: %v, want Allow", d)
	}
	if got := l.InFlight(host); got != before {
		t.Fatalf("InFlight after holdSlot=false: %d, want %d", got, before)
	}
	tk.Release()
	if got := l.InFlight(host); got != before {
		t.Fatalf("InFlight after releasing the no-slot ticket: %d, want %d", got, before)
	}
	held.Release()
	if got := l.InFlight(host); got != 0 {
		t.Fatalf("InFlight = %d, want 0", got)
	}
}

func TestObserveLetsThroughAndHolds(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 1, 1)
	a := v4("203.0.113.4")
	first, _, _ := admit(t, l, e, a, "/")
	before := l.InFlight(host)
	tk, d, _ := l.Admit(host, e, a, "/", true, true)
	if d != OverCeiling || tk == nil {
		t.Fatalf("observe over ceiling: %v ticket %v, want OverCeiling with a ticket", d, tk)
	}
	if got := l.InFlight(host); got != before+1 {
		t.Fatalf("InFlight = %d, want %d", got, before+1)
	}
	tk.Release()
	first.Release()
	if got := l.InFlight(host); got != 0 {
		t.Fatalf("InFlight = %d, want 0", got)
	}

	// Observe also lets a Shed through, holding a slot.
	e = eff(2, 1, 300, 1000)
	b := v4("203.0.113.5")
	t1, _, _ := admit(t, l, e, b, "/")
	t2, d, _ := l.Admit(host, e, b, "/", true, true)
	if d != Allow {
		t.Fatalf("second while quiet: %v", d)
	}
	t3, d, _ := l.Admit(host, e, b, "/", true, true)
	if d != Shed || t3 == nil || l.InFlight(host) != 3 {
		t.Fatalf("observe while busy: %v ticket %v InFlight %d, want Shed, a ticket, 3", d, t3, l.InFlight(host))
	}
	t1.Release()
	t2.Release()
	t3.Release()
	if got := l.InFlight(host); got != 0 {
		t.Fatalf("InFlight = %d, want 0", got)
	}
}

func TestReleaseIdempotent(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 300, 1000)
	a := v4("203.0.113.4")
	keep, _, _ := admit(t, l, e, a, "/")
	prior := l.InFlight(host)
	tk, _, _ := admit(t, l, e, a, "/")
	tk.Release()
	tk.Release()
	if got := l.InFlight(host); got != prior {
		t.Fatalf("InFlight after double Release = %d, want %d", got, prior)
	}
	var nilTicket *Ticket
	nilTicket.Release()
	keep.Release()
	if got := l.InFlight(host); got != 0 {
		t.Fatalf("InFlight = %d, want 0", got)
	}
}

func TestMemoryBoundNeverEvictsHolders(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 100)
	e := eff(64, 16, 300, 1000)
	var holders []*Ticket
	for i := range 50 {
		tk, d, _ := admit(t, l, e, v6(i), "/")
		if d != Allow {
			t.Fatalf("holder %d: %v", i, d)
		}
		holders = append(holders, tk)
	}
	for i := range 10_000 {
		tk, d, _ := admit(t, l, e, v6(1000+i), "/")
		if d != Allow {
			t.Fatalf("sprayed client %d: %v", i, d)
		}
		tk.Release()
		if n := l.tracked(); n > 100 {
			t.Fatalf("after sprayed client %d: %d keys tracked, bound is 100", i, n)
		}
		if i%7 == 0 {
			clk.add(time.Millisecond)
		}
	}
	if got := l.InFlight(host); got != 50 {
		t.Fatalf("InFlight after spray = %d, want the 50 holders", got)
	}
	for i := range 50 {
		if got := l.heldBy(v6(i)); got != 1 {
			t.Fatalf("holder %d: tracked entry holds %d, want 1 (a holder was evicted)", i, got)
		}
	}
	for _, tk := range holders {
		tk.Release()
	}
	if got := l.InFlight(host); got != 0 {
		t.Fatalf("InFlight after holders release = %d, want 0", got)
	}

	// A map full of holders admits new clients untracked rather than refusing.
	full := NewLimiter(clk.now, 100)
	holders = holders[:0]
	for i := range 100 {
		tk, _, _ := full.Admit(host, e, v6(i), "/", true, false)
		holders = append(holders, tk)
	}
	tk, d, _ := full.Admit(host, e, v6(5000), "/", true, false)
	if d != Allow || tk == nil {
		t.Fatalf("new client on a map full of holders: %v ticket %v, want Allow with a ticket", d, tk)
	}
	if n := full.tracked(); n != 100 {
		t.Fatalf("tracked = %d, want 100", n)
	}
	if got := full.InFlight(host); got != 100 {
		t.Fatalf("InFlight with an untracked admission = %d, want 100", got)
	}
	tk.Release()
	tk.Release()
	for _, h := range holders {
		h.Release()
	}
	if got := full.InFlight(host); got != 0 {
		t.Fatalf("InFlight = %d, want 0", got)
	}
}

func TestEvictionPrefersFullBuckets(t *testing.T) {
	clk := newClock()
	l := NewLimiter(clk.now, 3)
	e := eff(64, 16, 1, 1)
	e.Paths = []PathRule{{Prefix: "/fast/", Rule: Rule{ClientShare: 16, Rate: 1000, Burst: 1000}}}
	a, b, c, d := v4("203.0.113.1"), v4("203.0.113.2"), v4("203.0.113.3"), v4("203.0.113.4")
	use := func(cl netip.Prefix, path string) Decision {
		tk, dec, _ := l.Admit(host, e, cl, path, true, false)
		tk.Release()
		return dec
	}
	use(a, "/") // oldest, drained, refills in 1s
	clk.add(time.Millisecond)
	use(b, "/fast/") // full again 1ms later
	clk.add(time.Millisecond)
	use(c, "/")
	clk.add(10 * time.Millisecond)
	use(d, "/") // map full: B's bucket is full, so B goes, not the older A
	if got := use(a, "/"); got != OverCeiling {
		t.Fatalf("A after eviction: %v, want OverCeiling (A's drained bucket kept)", got)
	}

	// With no full bucket, the oldest idle entry goes. Here C is oldest.
	clk.add(time.Millisecond)
	use(b, "/") // new key, map full, nothing full: evicts C (A and D were used later)
	if got := use(c, "/"); got != Allow {
		t.Fatalf("C after eviction: %v, want Allow (evicted, so a fresh bucket)", got)
	}
}

func TestAdmitRace(t *testing.T) {
	clk := newClock()
	for _, maxKeys := range []int{100_000, 8} {
		l := NewLimiter(clk.now, maxKeys)
		e := eff(64, 16, MaxValue, MaxValue)
		e.Paths = []PathRule{{Prefix: "/api/", Rule: Rule{ClientShare: 4, Rate: MaxValue, Burst: MaxValue}}}
		var wg sync.WaitGroup
		for g := range 64 {
			wg.Go(func() {
				for i := range 1000 {
					c := v6(g % 16)
					if maxKeys < 100 {
						c = v6(g*1000 + i)
					}
					path := "/"
					if i%3 == 0 {
						path = "/api/x"
					}
					tk, _, _ := l.Admit(host, e, c, path, i%5 != 0, i%2 == 0)
					_ = l.InFlight(host)
					if i%11 == 0 {
						clk.add(time.Microsecond)
					}
					tk.Release()
					if i%13 == 0 {
						tk.Release()
					}
				}
			})
		}
		wg.Wait()
		if got := l.InFlight(host); got != 0 {
			t.Fatalf("maxKeys %d: InFlight = %d after all releases, want 0", maxKeys, got)
		}
		if n := l.tracked(); n > maxKeys {
			t.Fatalf("maxKeys %d: tracked %d", maxKeys, n)
		}
	}
}
