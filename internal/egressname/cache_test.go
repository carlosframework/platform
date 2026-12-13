package egressname

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/egressaddr"
)

// fakeDNS is a Lookup whose answers a test sets per name, counting calls.
type fakeDNS struct {
	mu        sync.Mutex
	answers   map[string]func() (Answer, error)
	calls     map[string]int
	deadlines map[string]time.Time
}

func newFakeDNS() *fakeDNS {
	return &fakeDNS{
		answers:   map[string]func() (Answer, error){},
		calls:     map[string]int{},
		deadlines: map[string]time.Time{},
	}
}

func (f *fakeDNS) lookup(ctx context.Context, name string) (Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[name]++
	if dl, ok := ctx.Deadline(); ok {
		f.deadlines[name] = dl
	}
	fn, ok := f.answers[name]
	if !ok {
		return Answer{}, ErrNotFound
	}
	return fn()
}

// answer makes name resolve to addrs with ttl from now on.
func (f *fakeDNS) answer(name string, ttl time.Duration, addrs ...string) {
	var as []netip.Addr
	for _, a := range addrs {
		as = append(as, netip.MustParseAddr(a))
	}
	f.fail(name, nil)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[name] = func() (Answer, error) { return Answer{Addrs: as, TTL: ttl}, nil }
}

// fail makes name's lookup return err (nil clears nothing but is used by answer).
func (f *fakeDNS) fail(name string, err error) {
	if err == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[name] = func() (Answer, error) { return Answer{}, err }
}

// empty makes name's lookup return no addresses and no error.
func (f *fakeDNS) empty(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[name] = func() (Answer, error) { return Answer{TTL: time.Minute}, nil }
}

func (f *fakeDNS) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

// testClock is a clock a test advances.
type testClock struct{ t time.Time }

func (c *testClock) now() time.Time          { return c.t }
func (c *testClock) advance(d time.Duration) { c.t = c.t.Add(d) }

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func newTestCache(dns *fakeDNS) (*Cache, *testClock) {
	clk := &testClock{t: t0}
	return &Cache{Lookup: dns.lookup, Now: clk.now}, clk
}

func mustState(t *testing.T, c *Cache, name string) State {
	t.Helper()
	st, ok := c.State(name)
	if !ok {
		t.Fatalf("State(%q): unknown name", name)
	}
	return st
}

func wantAddrs(t *testing.T, st State, want ...string) {
	t.Helper()
	if !slices.Equal(st.Addrs, want) {
		t.Fatalf("Addrs = %q, want %q", st.Addrs, want)
	}
}

const name = "cache.example.com"

// A new name is resolved on the first Refresh, and next due is now + TTL.
func TestCacheFirstRefreshResolves(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.4.9", "10.0.3.17")
	c, clk := newTestCache(dns)
	if !c.NextDue().IsZero() {
		t.Errorf("NextDue of an empty cache = %v, want zero", c.NextDue())
	}
	if !c.Refresh(context.Background(), []string{name}) {
		t.Fatal("Refresh = false, want true for a first resolution")
	}
	st := mustState(t, c, name)
	if !st.Resolved || st.Error != "" || !st.FailingSince.IsZero() || st.Name != name {
		t.Fatalf("State = %+v, want resolved with no error", st)
	}
	wantAddrs(t, st, "10.0.3.17", "10.0.4.9")
	if !st.ResolvedAt.Equal(clk.t) {
		t.Errorf("ResolvedAt = %v, want %v", st.ResolvedAt, clk.t)
	}
	if want := t0.Add(time.Minute); !c.NextDue().Equal(want) {
		t.Errorf("NextDue = %v, want %v", c.NextDue(), want)
	}
}

// An unchanged answer is not a change.
func TestCacheSameAnswerIsNotAChange(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.17")
	c, clk := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	clk.advance(time.Minute)
	if c.Refresh(context.Background(), []string{name}) {
		t.Fatal("Refresh = true for the same addresses, want false")
	}
	if dns.count(name) != 2 {
		t.Fatalf("lookups = %d, want 2", dns.count(name))
	}
}

// The answer's TTL is clamped into [MinTTL, MaxTTL].
func TestCacheClampsTTL(t *testing.T) {
	for _, c := range []struct {
		ttl, want time.Duration
	}{
		{time.Second, DefaultMinTTL},
		{0, DefaultMinTTL},
		{time.Minute, time.Minute},
		{time.Hour, DefaultMaxTTL},
	} {
		dns := newFakeDNS()
		dns.answer(name, c.ttl, "10.0.3.17")
		cache, _ := newTestCache(dns)
		cache.Refresh(context.Background(), []string{name})
		if want := t0.Add(c.want); !cache.NextDue().Equal(want) {
			t.Errorf("TTL %v: NextDue = %v, want now+%v", c.ttl, cache.NextDue(), c.want)
		}
	}
}

// The clamp uses the configured knobs when they are set.
func TestCacheClampsToConfiguredKnobs(t *testing.T) {
	dns := newFakeDNS()
	dns.answer("a.example.com", time.Second, "10.0.3.1")
	dns.answer("b.example.com", time.Hour, "10.0.3.2")
	c, clk := newTestCache(dns)
	c.MinTTL, c.MaxTTL = 2*time.Second, 20*time.Second
	c.Refresh(context.Background(), []string{"a.example.com", "b.example.com"})
	clk.advance(2 * time.Second)
	c.Refresh(context.Background(), []string{"a.example.com", "b.example.com"})
	if dns.count("a.example.com") != 2 || dns.count("b.example.com") != 1 {
		t.Fatalf("lookups a=%d b=%d, want 2 and 1", dns.count("a.example.com"), dns.count("b.example.com"))
	}
	if want := t0.Add(20 * time.Second); !c.NextDue().After(t0.Add(2*time.Second)) || c.NextDue().After(want) {
		t.Errorf("NextDue = %v, want within (t0+2s, t0+20s]", c.NextDue())
	}
}

// A name that is not due is not looked up; once past due it is.
func TestCacheLooksUpOnlyWhenDue(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.17")
	c, clk := newTestCache(dns)
	ctx := context.Background()
	c.Refresh(ctx, []string{name})
	clk.advance(59 * time.Second)
	c.Refresh(ctx, []string{name})
	if dns.count(name) != 1 {
		t.Fatalf("lookups before due = %d, want 1", dns.count(name))
	}
	clk.advance(time.Second) // exactly due
	c.Refresh(ctx, []string{name})
	if dns.count(name) != 2 {
		t.Fatalf("lookups at due = %d, want 2", dns.count(name))
	}
}

// A changed answer adds the new address at once and keeps the old one for
// Linger after the last answer it was in; a good answer after that drops it.
func TestCacheLingersAnAddressThatLeft(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, 30*time.Second, "10.0.3.17")
	c, clk := newTestCache(dns)
	ctx := context.Background()
	c.Refresh(ctx, []string{name})

	clk.advance(30 * time.Second)
	dns.answer(name, 30*time.Second, "10.0.4.9")
	if !c.Refresh(ctx, []string{name}) {
		t.Fatal("Refresh = false after the answer changed, want true")
	}
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")

	// Just inside Linger of the last answer 10.0.3.17 was in (t0).
	clk.t = t0.Add(DefaultLinger - time.Second)
	if c.Refresh(ctx, []string{name}) {
		t.Fatal("Refresh = true inside the linger, want false")
	}
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")

	// Past Linger, and past due: the old address goes.
	clk.t = t0.Add(DefaultLinger + time.Minute)
	if !c.Refresh(ctx, []string{name}) {
		t.Fatal("Refresh = false when the linger ended, want true")
	}
	wantAddrs(t, mustState(t, c, name), "10.0.4.9")
}

// An address that stays in answers never lingers out, however long it runs.
func TestCacheLingerRestartsWhileAnAddressIsStillAnswered(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, 30*time.Second, "10.0.3.17", "10.0.4.9")
	c, clk := newTestCache(dns)
	ctx := context.Background()
	c.Refresh(ctx, []string{name})
	clk.advance(10 * time.Minute)
	c.Refresh(ctx, []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")
	// 10.0.4.9 leaves; 10.0.3.17 stays. The leaver lingers from now.
	dns.answer(name, 30*time.Second, "10.0.3.17")
	clk.advance(time.Minute)
	c.Refresh(ctx, []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")
}

// A new address in an answer takes effect on that Refresh.
func TestCacheAdditionsTakeEffectAtOnce(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, 30*time.Second, "10.0.3.17")
	c, clk := newTestCache(dns)
	ctx := context.Background()
	c.Refresh(ctx, []string{name})
	clk.advance(30 * time.Second)
	dns.answer(name, 30*time.Second, "10.0.3.17", "10.0.3.18")
	if !c.Refresh(ctx, []string{name}) {
		t.Fatal("Refresh = false, want true for an added address")
	}
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.3.18")
}

// A failed lookup keeps the last good set, records why, and backs off
// MinTTL, 2*MinTTL, 4*MinTTL... capped at MaxTTL, from the first failure's
// time; a good answer clears the failure.
func TestCacheFailureKeepsLastGoodAndBacksOff(t *testing.T) {
	for _, c := range []struct {
		name    string
		fail    func(*fakeDNS)
		wantErr string
	}{
		{"plain error", func(d *fakeDNS) { d.fail(name, errors.New("boom")) }, "the lookup failed: boom"},
		{"not found", func(d *fakeDNS) { d.fail(name, ErrNotFound) }, "no such name"},
		{"wrapped not found", func(d *fakeDNS) { d.fail(name, fmt.Errorf("looking up: %w", ErrNotFound)) }, "no such name"},
		{"no addresses error", func(d *fakeDNS) { d.fail(name, ErrNoAddresses) }, "the name has no addresses"},
		{"empty answer", func(d *fakeDNS) { d.empty(name) }, "the name has no addresses"},
		{"no servers", func(d *fakeDNS) { d.fail(name, ErrNoServers) }, "this box has no nameservers"},
		{"timeout", func(d *fakeDNS) { d.fail(name, context.DeadlineExceeded) }, "the lookup timed out"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dns := newFakeDNS()
			dns.answer(name, time.Minute, "10.0.3.17")
			cache, clk := newTestCache(dns)
			ctx := context.Background()
			cache.Refresh(ctx, []string{name})
			clk.advance(time.Minute)
			c.fail(dns)

			first := clk.t
			delay := DefaultMinTTL
			for i := 0; i < 7; i++ {
				if cache.Refresh(ctx, []string{name}) {
					t.Fatalf("failure %d: Refresh = true, want false", i+1)
				}
				st := mustState(t, cache, name)
				wantAddrs(t, st, "10.0.3.17")
				if !st.Resolved {
					t.Fatalf("failure %d: Resolved = false, want the last good set kept", i+1)
				}
				if st.Error != c.wantErr {
					t.Fatalf("failure %d: Error = %q, want %q", i+1, st.Error, c.wantErr)
				}
				if !st.FailingSince.Equal(first) {
					t.Fatalf("failure %d: FailingSince = %v, want %v", i+1, st.FailingSince, first)
				}
				if want := clk.t.Add(delay); !cache.NextDue().Equal(want) {
					t.Fatalf("failure %d: NextDue = %v, want now+%v", i+1, cache.NextDue(), delay)
				}
				clk.t = cache.NextDue()
				delay = min(delay*2, DefaultMaxTTL)
			}
			if delay != DefaultMaxTTL {
				t.Fatalf("test did not reach the cap")
			}

			dns.answer(name, time.Minute, "10.0.3.17")
			cache.Refresh(ctx, []string{name})
			st := mustState(t, cache, name)
			if st.Error != "" || !st.FailingSince.IsZero() {
				t.Fatalf("after a good answer: Error=%q FailingSince=%v, want both clear", st.Error, st.FailingSince)
			}
			if want := clk.t.Add(time.Minute); !cache.NextDue().Equal(want) {
				t.Fatalf("after a good answer NextDue = %v, want %v", cache.NextDue(), want)
			}
		})
	}
}

// After a good answer the backoff starts over at MinTTL on the next failure.
func TestCacheBackoffRestartsAfterASuccess(t *testing.T) {
	dns := newFakeDNS()
	dns.fail(name, errors.New("boom"))
	c, clk := newTestCache(dns)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		c.Refresh(ctx, []string{name})
		clk.t = c.NextDue()
	}
	dns.answer(name, 30*time.Second, "10.0.3.17")
	c.Refresh(ctx, []string{name})
	clk.t = c.NextDue()
	dns.fail(name, errors.New("boom"))
	c.Refresh(ctx, []string{name})
	if want := clk.t.Add(DefaultMinTTL); !c.NextDue().Equal(want) {
		t.Fatalf("NextDue = %v, want now+MinTTL", c.NextDue())
	}
	if st := mustState(t, c, name); !st.FailingSince.Equal(clk.t) {
		t.Fatalf("FailingSince = %v, want the new run's start %v", st.FailingSince, clk.t)
	}
}

// A name that never resolved and fails is unresolved with no addresses.
func TestCacheNeverResolvedStaysUnresolved(t *testing.T) {
	dns := newFakeDNS()
	dns.fail(name, ErrNotFound)
	c, clk := newTestCache(dns)
	if c.Refresh(context.Background(), []string{name}) {
		t.Fatal("Refresh = true for a failure, want false")
	}
	st := mustState(t, c, name)
	if st.Resolved || len(st.Addrs) != 0 || st.Error != "no such name" || !st.FailingSince.Equal(clk.t) {
		t.Fatalf("State = %+v, want unresolved, no addresses, no such name", st)
	}
	if !st.ResolvedAt.IsZero() {
		t.Errorf("ResolvedAt = %v, want zero", st.ResolvedAt)
	}
}

// Only private addresses the fence rules allow are held; each refusal is noted.
func TestCacheFiltersAddressesAndNotesWhy(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "8.8.8.8", "127.0.0.1", "169.254.169.254", "10.0.3.1")
	c, _ := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	st := mustState(t, c, name)
	wantAddrs(t, st, "10.0.3.1")
	if !st.Resolved || st.Error != "" {
		t.Fatalf("State = %+v, want resolved without error", st)
	}
	if len(st.Notes) != 3 {
		t.Fatalf("Notes = %q, want three", st.Notes)
	}
	for i, sub := range []string{"8.8.8.8 is a public address", "127.0.0.1 is loopback", "169.254.169.254 would reach the cloud metadata service"} {
		if !strings.Contains(st.Notes[i], sub) {
			t.Errorf("Notes[%d] = %q, want it to contain %q", i, st.Notes[i], sub)
		}
	}
}

// An answer of only refused addresses is a good answer holding nothing.
func TestCacheAnswerOfOnlyRefusedAddressesIsAFailure(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1")
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	// The name moves to a public address only: that is no usable answer,
	// so the last good address stays and the name reports failing.
	dns.answer(name, time.Minute, "8.8.8.8")
	clock.advance(2 * time.Minute)
	if c.Refresh(context.Background(), []string{name}) {
		t.Fatal("an answer with no usable address changed the held set")
	}
	st := mustState(t, c, name)
	if !st.Resolved || st.Error == "" || len(st.Notes) != 1 {
		t.Fatalf("State = %+v, want still resolved, failing, one note", st)
	}
	wantAddrs(t, st, "10.0.3.1")

	// A fresh cache whose first answer is unusable resolves nothing.
	fresh, _ := newTestCache(dns)
	fresh.Refresh(context.Background(), []string{name})
	if st := mustState(t, fresh, name); st.Resolved || len(st.Addrs) != 0 || st.Error == "" {
		t.Fatalf("fresh State = %+v, want unresolved and failing", st)
	}
}

// An incomplete answer (one query failed) adds what it has and removes
// nothing, linger or not.
func TestCacheIncompleteAnswerRemovesNothing(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1", "fd00::1")
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	c.Lookup = func(context.Context, string) (Answer, error) {
		return Answer{Addrs: []netip.Addr{netip.MustParseAddr("10.0.3.1")}, TTL: time.Minute, Incomplete: true}, nil
	}
	for range 10 {
		clock.advance(10 * time.Minute)
		c.Refresh(context.Background(), []string{name})
	}
	wantAddrs(t, mustState(t, c, name), "10.0.3.1", "fd00::1")
}

// Astra R2 P1-3 guard: an incomplete answer never removes a held address,
// even when its new addresses would fill the per-name cap. One IPv4 and
// seven IPv6 addresses held, then eight new IPv4 addresses while AAAA
// fails: every held address stays, no new one fits, and the name reports
// the failure and backs off.
func TestCacheIncompleteAnswerAtTheCapRemovesNothing(t *testing.T) {
	dns := newFakeDNS()
	first := []string{"10.0.3.1"}
	for i := 1; i <= 7; i++ {
		first = append(first, fmt.Sprintf("fd00::%d", i))
	}
	dns.answer(name, time.Minute, first...)
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), first...)

	var v4 []netip.Addr
	for i := 1; i <= 8; i++ {
		v4 = append(v4, netip.MustParseAddr(fmt.Sprintf("10.0.4.%d", i)))
	}
	aaaaErr := errors.New("10.0.0.2:53 AAAA: server failure")
	c.Lookup = func(context.Context, string) (Answer, error) {
		return Answer{Addrs: v4, TTL: time.Minute, Incomplete: true, Missing: aaaaErr}, nil
	}
	clock.advance(time.Minute)
	if c.Refresh(context.Background(), []string{name}) {
		t.Fatal("an incomplete answer with no room changed the name")
	}
	st := mustState(t, c, name)
	wantAddrs(t, st, first...)
	if want := "the lookup failed: " + aaaaErr.Error(); st.Error != want || st.FailingSince.IsZero() {
		t.Fatalf("State = %+v, want Error %q and FailingSince set", st, want)
	}
	// Retried after MinTTL, like any failure, not after the answer's TTL.
	if due := c.NextDue(); !due.Equal(clock.now().Add(DefaultMinTTL)) {
		t.Fatalf("NextDue = %v, want now+MinTTL", due)
	}

	// A complete answer afterwards is a success: its address comes in
	// first, and the old ones linger under the cap as usual.
	dns.answer(name, time.Minute, "10.0.4.1")
	c.Lookup = dns.lookup
	clock.advance(time.Minute)
	c.Refresh(context.Background(), []string{name})
	st = mustState(t, c, name)
	if st.Error != "" || !slices.Contains(st.Addrs, "10.0.4.1") || !slices.Contains(st.Addrs, "10.0.3.1") || len(st.Addrs) != egressaddr.MaxPerName {
		t.Fatalf("after a complete answer State = %+v, want 10.0.4.1 added beside lingering addresses", st)
	}
}

// Astra R3 guard: an answer whose every address is refused keeps the held
// addresses as they are, never rebuilt from what lingers, so the name
// never holds more than the cap. Astra's sequence: 10.0.3.1, then eight
// IPv6 addresses (10.0.3.1 cut by the cap but still remembered), then an
// all-public answer, then an incomplete 10.0.3.1. Every step holds the
// eight IPv6 addresses and nothing more; none is closed.
func TestCacheAllRefusedAnswerNeverExceedsTheCap(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1")
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})

	var v6 []string
	for i := 1; i <= 8; i++ {
		v6 = append(v6, fmt.Sprintf("fd00::%d", i))
	}
	dns.answer(name, time.Minute, v6...)
	clock.advance(time.Minute)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), v6...)

	for _, step := range []struct {
		label string
		ans   Answer
	}{
		{"all refused, complete", Answer{Addrs: []netip.Addr{netip.MustParseAddr("8.8.8.8")}, TTL: time.Minute}},
		{"all refused, incomplete", Answer{Addrs: []netip.Addr{netip.MustParseAddr("8.8.8.8")}, TTL: time.Minute, Incomplete: true}},
		{"incomplete with the cut address", Answer{Addrs: []netip.Addr{netip.MustParseAddr("10.0.3.1")}, TTL: time.Minute, Incomplete: true}},
	} {
		ans := step.ans
		c.Lookup = func(context.Context, string) (Answer, error) { return ans, nil }
		clock.advance(10 * time.Minute)
		if c.Refresh(context.Background(), []string{name}) {
			t.Errorf("%s: changed the name", step.label)
		}
		st := mustState(t, c, name)
		if len(st.Addrs) > egressaddr.MaxPerName {
			t.Fatalf("%s: %d addresses %v, more than the cap", step.label, len(st.Addrs), st.Addrs)
		}
		wantAddrs(t, st, v6...)
		if st.Error == "" {
			t.Errorf("%s: State = %+v, want a failure", step.label, st)
		}
	}
}

// An incomplete answer adds its new addresses while there is room under
// the cap, keeping every held one first.
func TestCacheIncompleteAnswerAddsOnlyWithinTheCap(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1", "10.0.3.2", "fd00::1")
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	var v4 []netip.Addr
	for i := 1; i <= 8; i++ {
		v4 = append(v4, netip.MustParseAddr(fmt.Sprintf("10.0.4.%d", i)))
	}
	c.Lookup = func(context.Context, string) (Answer, error) {
		return Answer{Addrs: v4, TTL: time.Minute, Incomplete: true}, nil
	}
	clock.advance(time.Minute)
	if !c.Refresh(context.Background(), []string{name}) {
		t.Fatal("new addresses with room were not added")
	}
	st := mustState(t, c, name)
	if len(st.Addrs) != egressaddr.MaxPerName {
		t.Fatalf("Addrs = %v, want %d", st.Addrs, egressaddr.MaxPerName)
	}
	for _, a := range []string{"10.0.3.1", "10.0.3.2", "fd00::1"} {
		if !slices.Contains(st.Addrs, a) {
			t.Fatalf("Addrs = %v, lost held %s", st.Addrs, a)
		}
	}
	if st.Error == "" {
		t.Fatalf("State = %+v, want the incomplete answer reported as a failure", st)
	}
	// A cut address was never opened: a later complete answer that leaves
	// it out does not linger it in.
	dns.answer(name, time.Minute, "10.0.3.1")
	c.Lookup = dns.lookup
	clock.advance(time.Minute)
	c.Refresh(context.Background(), []string{name})
	if st := mustState(t, c, name); slices.Contains(st.Addrs, "10.0.4.8") {
		t.Fatalf("Addrs = %v, an address the cap cut came back", st.Addrs)
	}
}

// An incomplete first answer after a restart keeps the seeded addresses.
func TestCacheIncompleteFirstAnswerKeepsTheSeed(t *testing.T) {
	c, clock := newTestCache(newFakeDNS())
	c.Seed(name, []string{"10.0.3.1", "fd00::1"})
	c.Lookup = func(context.Context, string) (Answer, error) {
		return Answer{Addrs: []netip.Addr{netip.MustParseAddr("10.0.4.9")}, TTL: time.Minute, Incomplete: true}, nil
	}
	clock.advance(time.Second)
	c.Refresh(context.Background(), []string{name})
	st := mustState(t, c, name)
	if !st.Resolved {
		t.Fatalf("State = %+v, want resolved (held addresses are known)", st)
	}
	wantAddrs(t, st, "10.0.3.1", "10.0.4.9", "fd00::1")
}

// Seed keeps a row's addresses across a restart: a changed first answer
// adds the new address and lets the seeded one linger for Linger from
// that answer, not drop it at once. A seeded address the rules refuse is
// not taken.
func TestCacheSeedKeepsRowAddressesThroughAChange(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.4.9")
	c, clock := newTestCache(dns)
	c.Seed(name, []string{"10.0.3.17", "169.254.169.254", "junk"})
	if st := mustState(t, c, name); st.Resolved || !slices.Equal(st.Addrs, []string{"10.0.3.17"}) {
		t.Fatalf("seeded State = %+v", st)
	}
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")
	clock.advance(DefaultLinger - time.Second)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")
	clock.advance(time.Minute) // due again, and past the linger
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.4.9")
}

// Linger runs from the first answer that left an address out: with a TTL
// as long as the linger, the old address still survives that answer.
func TestCacheLingerRunsFromDisappearance(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, 5*time.Minute, "10.0.3.17")
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	dns.answer(name, 5*time.Minute, "10.0.4.9")
	clock.advance(5 * time.Minute)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.17", "10.0.4.9")
	clock.advance(5 * time.Minute)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.4.9")
}

// An address held before that Check refuses now is dropped at the next
// good answer, linger or not.
func TestCacheDropsAHeldAddressNowRefused(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1", "10.0.3.2")
	c, clock := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	c.Check = func(a netip.Addr) string {
		if a == netip.MustParseAddr("10.0.3.2") {
			return "10.0.3.2 is an address of box b1"
		}
		return ""
	}
	dns.answer(name, time.Minute, "10.0.3.1")
	clock.advance(2 * time.Minute)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.1")
}

// An IPv4-mapped IPv6 answer is held as the IPv4 address.
func TestCacheUnmapsMappedAddresses(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "::ffff:10.0.3.1")
	c, _ := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), "10.0.3.1")
}

// Check refuses an address beyond egressaddr's rules, and its reason is the note.
func TestCacheCheckRefusesAnAddress(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1", "10.0.3.2")
	c, _ := newTestCache(dns)
	var asked []netip.Addr
	var mu sync.Mutex
	c.Check = func(a netip.Addr) string {
		mu.Lock()
		asked = append(asked, a)
		mu.Unlock()
		if a == netip.MustParseAddr("10.0.3.2") {
			return "10.0.3.2 is an address of box b1"
		}
		return ""
	}
	c.Refresh(context.Background(), []string{name})
	st := mustState(t, c, name)
	wantAddrs(t, st, "10.0.3.1")
	if !slices.Equal(st.Notes, []string{"10.0.3.2 is an address of box b1"}) {
		t.Fatalf("Notes = %q, want the Check reason", st.Notes)
	}
	if len(asked) != 2 {
		t.Errorf("Check was asked about %v, want both addresses", asked)
	}
}

// Check is not asked about an address egressaddr already refuses.
func TestCacheCheckIsAskedAfterEgressaddr(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "8.8.8.8", "127.0.0.1")
	c, _ := newTestCache(dns)
	c.Check = func(a netip.Addr) string {
		t.Errorf("Check asked about %v, which egressaddr refuses", a)
		return ""
	}
	c.Refresh(context.Background(), []string{name})
}

// At most MaxPerName addresses are held, with a note saying so.
func TestCacheCapsAddressesPerName(t *testing.T) {
	var addrs []string
	for i := 1; i <= 12; i++ {
		addrs = append(addrs, fmt.Sprintf("10.0.3.%d", i))
	}
	dns := newFakeDNS()
	dns.answer(name, time.Minute, addrs...)
	c, _ := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	st := mustState(t, c, name)
	if len(st.Addrs) != egressaddr.MaxPerName {
		t.Fatalf("held %d addresses, want %d", len(st.Addrs), egressaddr.MaxPerName)
	}
	wantAddrs(t, st, addrs[:8]...)
	if len(st.Notes) != 1 || !strings.Contains(st.Notes[0], "more than 8") {
		t.Fatalf("Notes = %q, want one saying more than 8", st.Notes)
	}
}

// A lingering address counts toward the cap, and the answer's own come first.
func TestCacheCapKeepsTheLatestAnswerFirst(t *testing.T) {
	var old, now []string
	for i := 1; i <= 8; i++ {
		old = append(old, fmt.Sprintf("10.0.3.%d", i))
		now = append(now, fmt.Sprintf("10.0.4.%d", i))
	}
	dns := newFakeDNS()
	dns.answer(name, 30*time.Second, old...)
	c, clk := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	clk.advance(30 * time.Second)
	dns.answer(name, 30*time.Second, now...)
	c.Refresh(context.Background(), []string{name})
	wantAddrs(t, mustState(t, c, name), now...)
}

// One Refresh resolves every new name; names left out of the list are forgotten.
func TestCacheRefreshesManyNamesAndForgetsTheRest(t *testing.T) {
	dns := newFakeDNS()
	var names []string
	for i := 0; i < 50; i++ {
		n := fmt.Sprintf("n%d.example.com", i)
		names = append(names, n)
		dns.answer(n, time.Minute, fmt.Sprintf("10.1.%d.1", i))
	}
	c, _ := newTestCache(dns)
	ctx := context.Background()
	if !c.Refresh(ctx, names) {
		t.Fatal("Refresh = false, want true")
	}
	for i, n := range names {
		if got := dns.count(n); got != 1 {
			t.Errorf("%s looked up %d times, want 1", n, got)
		}
		st := mustState(t, c, n)
		wantAddrs(t, st, fmt.Sprintf("10.1.%d.1", i))
	}
	// A duplicate in the list is one name.
	if c.Refresh(ctx, append(slices.Clone(names[:10]), names[0])) {
		t.Error("Refresh of known, not-due names = true, want false")
	}
	for i, n := range names {
		_, ok := c.State(n)
		if ok != (i < 10) {
			t.Errorf("State(%s) known = %v, want %v", n, ok, i < 10)
		}
	}
	for _, n := range names[:10] {
		if dns.count(n) != 1 {
			t.Errorf("%s looked up %d times, want still 1", n, dns.count(n))
		}
	}
	// A forgotten name that comes back is looked up afresh.
	c.Refresh(ctx, names[:11])
	if dns.count(names[10]) != 2 {
		t.Errorf("returning name looked up %d times, want 2", dns.count(names[10]))
	}
	if c.Refresh(ctx, nil) {
		t.Error("Refresh(nil) = true, want false")
	}
	if !c.NextDue().IsZero() {
		t.Errorf("NextDue after forgetting everything = %v, want zero", c.NextDue())
	}
}

// NextDue is the earliest due time among the known names.
func TestCacheNextDueIsTheEarliest(t *testing.T) {
	dns := newFakeDNS()
	dns.answer("a.example.com", time.Minute, "10.0.3.1")
	dns.answer("b.example.com", 30*time.Second, "10.0.3.2")
	c, _ := newTestCache(dns)
	c.Refresh(context.Background(), []string{"a.example.com", "b.example.com"})
	if want := t0.Add(30 * time.Second); !c.NextDue().Equal(want) {
		t.Fatalf("NextDue = %v, want %v", c.NextDue(), want)
	}
}

// State of a name the cache was never given is not ok.
func TestCacheStateOfUnknownName(t *testing.T) {
	c, _ := newTestCache(newFakeDNS())
	if _, ok := c.State("nope.example.com"); ok {
		t.Fatal("State of an unknown name is ok")
	}
}

// State's Addrs and Notes are copies: changing them does not change the cache.
func TestCacheStateIsACopy(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1", "8.8.8.8")
	c, _ := newTestCache(dns)
	c.Refresh(context.Background(), []string{name})
	st := mustState(t, c, name)
	st.Notes[0] = "changed"
	st.Addrs[0] = "changed"
	again := mustState(t, c, name)
	if again.Notes[0] == "changed" || again.Addrs[0] == "changed" {
		t.Fatalf("State aliases the cache: %+v", again)
	}
}

// Lookup is given a context with a deadline, so a hung server cannot hold Refresh.
func TestCacheLookupContextHasADeadline(t *testing.T) {
	dns := newFakeDNS()
	dns.answer(name, time.Minute, "10.0.3.1")
	c := &Cache{Lookup: dns.lookup}
	before := time.Now()
	c.Refresh(context.Background(), []string{name})
	dl, ok := dns.deadlines[name]
	if !ok {
		t.Fatal("Lookup's context has no deadline")
	}
	if d := dl.Sub(before); d <= 0 || d > time.Minute {
		t.Fatalf("deadline is %v from the call, want a short positive time", d)
	}
}
