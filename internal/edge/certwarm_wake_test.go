package edge

import (
	"context"
	"crypto/tls"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// #386: a newly attached custom domain waited for the issuer's next hourly
// pass (20+ minutes on the flagship), because nothing woke the warm. These
// pin the wake and the fast DNS-miss retry that replace that wait.

// fakeClock is a settable clock for the DNS-miss schedule.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
}

// dnsWarm is a warm over one new host whose DNS answer the test controls,
// on a fake clock, counting DNS checks and orders.
func dnsWarm(t *testing.T, host string, pointing *atomic.Bool) (*certWarm, *fakeClock, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var checks, orders atomic.Int32
	w := newCertWarm(
		func() []string { return []string{host} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { orders.Add(1); return &tls.Certificate{}, nil },
		func(string) bool { checks.Add(1); return pointing.Load() },
		nil,
		nil,
	)
	w.now = clock.now
	return w, clock, &checks, &orders
}

// A new host whose DNS does not point here yet is checked again within
// minutes, not at the next hourly pass. The customer usually finishes their
// DNS a few minutes after attaching, and every minute after that is a minute
// their domain is down for no reason. The schedule slows as the miss ages,
// and a host that has missed for an hour goes back to the hourly pass, so an
// abandoned attach does not keep the issuer busy.
func TestWarmSchedulesANewHostsDNSMissWithinMinutes(t *testing.T) {
	var pointing atomic.Bool
	w, clock, _, _ := dnsWarm(t, "www.customer.test", &pointing)
	if d := w.pass(); d != warmInterval {
		t.Fatalf("pass delay = %s, want %s: the re-check is the probe's, not a pass", d, warmInterval)
	}
	if d, ok := w.dnsWait(); !ok || d != warmDNSRetryFast {
		t.Fatalf("first miss: re-check in %s (%v), want %s", d, ok, warmDNSRetryFast)
	}
	clock.advance(warmDNSFastFor + time.Second)
	w.probeDNS()
	if d, ok := w.dnsWait(); !ok || d != warmDNSRetrySlow {
		t.Fatalf("after %s of misses: re-check in %s (%v), want %s", warmDNSFastFor, d, ok, warmDNSRetrySlow)
	}
	clock.advance(warmDNSSlowFor)
	w.probeDNS()
	if d, ok := w.dnsWait(); ok {
		t.Fatalf("after an hour of misses a re-check is still scheduled in %s; want the hourly pass only", d)
	}
}

// The miss clock starts at the FIRST miss, not at every check: a host that
// keeps missing must age into the slower schedule.
func TestWarmDNSMissClockStartsAtTheFirstMiss(t *testing.T) {
	var pointing atomic.Bool
	w, clock, _, _ := dnsWarm(t, "www.customer.test", &pointing)
	w.pass()
	for i := 0; i < int(warmDNSFastFor/warmDNSRetryFast); i++ {
		clock.advance(warmDNSRetryFast)
		w.probeDNS()
	}
	// The last check came warmDNSFastFor after the first miss, so the host
	// is now on the slow schedule. Measured from each check instead, it
	// would still be on the fast one.
	if d, ok := w.dnsWait(); !ok || d != warmDNSRetrySlow {
		t.Fatalf("after %s of one-minute checks: re-check in %s (%v), want %s", warmDNSFastFor, d, ok, warmDNSRetrySlow)
	}
}

// The probe is DNS-only. A host not yet due is not looked up, a due host
// still missing runs no pass, and only a due host that now points asks for
// one. None of it orders anything: ordering is the pass's job.
func TestWarmProbeChecksOnlyDueHostsAndOrdersNothing(t *testing.T) {
	var pointing atomic.Bool
	w, clock, checks, orders := dnsWarm(t, "www.customer.test", &pointing)
	w.pass()
	if checks.Load() != 1 {
		t.Fatalf("checks after the pass = %d, want 1", checks.Load())
	}
	if w.probeDNS() || checks.Load() != 1 {
		t.Fatalf("a probe before the host was due looked it up (checks %d)", checks.Load())
	}
	clock.advance(warmDNSRetryFast)
	if w.probeDNS() {
		t.Fatal("a probe of a host still missing asked for a pass")
	}
	if checks.Load() != 2 {
		t.Fatalf("checks = %d, want 2", checks.Load())
	}
	pointing.Store(true)
	clock.advance(warmDNSRetryFast)
	if !w.probeDNS() {
		t.Fatal("a probe of a host that now points did not ask for a pass")
	}
	if orders.Load() != 0 {
		t.Fatalf("the probe ordered %d time(s)", orders.Load())
	}
	// It moved the host along even though it points: a host the pass then
	// cannot order (the cap) is looked at on its schedule, not in a loop.
	if d, ok := w.dnsWait(); !ok || d <= 0 {
		t.Fatalf("after a pointing probe: re-check in %s (%v), want a future one", d, ok)
	}
}

// A non-issuer's probe looks nothing up.
func TestWarmProbeOnANonIssuerChecksNothing(t *testing.T) {
	var pointing atomic.Bool
	w, clock, checks, _ := dnsWarm(t, "www.customer.test", &pointing)
	w.pass()
	w.issuer = func() (context.Context, bool) { return nil, false }
	clock.advance(warmDNSRetryFast)
	if w.probeDNS() || checks.Load() != 1 {
		t.Fatalf("a non-issuer's probe looked up DNS (checks %d)", checks.Load())
	}
}

// Once the name points here and the order goes out, its miss history is
// gone: a later miss (the host leaves and comes back) starts a fresh fast
// schedule rather than inheriting an old one.
func TestWarmDNSMissClockClearsWhenTheOrderGoesOut(t *testing.T) {
	var pointing atomic.Bool
	w, clock, _, orders := dnsWarm(t, "www.customer.test", &pointing)
	w.pass()
	pointing.Store(true)
	clock.advance(time.Minute)
	w.pass()
	if orders.Load() != 1 {
		t.Fatalf("orders = %d, want 1", orders.Load())
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dnsMisses) != 0 {
		t.Fatalf("miss history survived the order: %v", w.dnsMisses)
	}
}

// A host that leaves the set takes its miss history with it.
func TestWarmDNSMissHistoryIsPrunedWithTheSet(t *testing.T) {
	hosts := []string{"gone.customer.test"}
	w := newCertWarm(
		func() []string { return hosts },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { return false },
		nil,
		nil,
	)
	w.pass()
	hosts = []string{"other.customer.test"}
	w.pass()
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.dnsMisses["gone.customer.test"]; ok {
		t.Fatal("a host that left the set kept its miss history")
	}
}

// The schedule is for NEW orders only. A warmed host's re-arm ignores DNS
// (TestWarmRenewalReArmIgnoresTheDNSGate), so its resolver being sick must
// not put it on the schedule either.
func TestWarmDNSScheduleDoesNotApplyToWarmedHosts(t *testing.T) {
	pointing := true
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { return pointing },
		nil,
		nil,
	)
	w.pass()
	pointing = false
	w.pass()
	if d, ok := w.dnsWait(); ok {
		t.Fatalf("a warmed host was put on the DNS schedule (re-check in %s)", d)
	}
}

// An order is dated when it is placed, after its DNS lookup, not when the
// pass reached the host: a resolver that takes seconds must not let the
// order leave the window early.
func TestWarmOrderIsStampedAfterItsDNSLookup(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	w := newCertWarm(
		func() []string { return []string{"slow.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { clock.advance(10 * time.Second); return true },
		nil,
		nil,
	)
	w.now = clock.now
	w.pass()
	// 61 s after the pass began, 51 s after the order went out.
	clock.advance(51 * time.Second)
	if got := w.orderBudget(clock.now()); got != warmOrdersPerPass-1 {
		t.Fatalf("budget = %d, want %d: the order left the window early", got, warmOrdersPerPass-1)
	}
}

// The order cap is a rate over warmCappedDelay, not a count per pass: a
// second pass straight after a full one places nothing, and comes back soon.
func TestWarmOrderBudgetSpansPasses(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var hosts []string
	for i := 0; i < warmOrdersPerPass; i++ {
		hosts = append(hosts, string(rune('a'+i))+".customer.test")
	}
	// orders counts FIRST asks per host; later asks are renewal re-arms,
	// which are never capped.
	var mu sync.Mutex
	asked := map[string]bool{}
	var orders atomic.Int32
	w := newCertWarm(
		func() []string { return hosts },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			mu.Lock()
			defer mu.Unlock()
			if !asked[h.ServerName] {
				asked[h.ServerName] = true
				orders.Add(1)
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.now = clock.now
	// Exactly the budget, nothing skipped: still back soon, because a host
	// attached a moment later would otherwise wait for the hourly pass.
	if d := w.pass(); d != warmCappedDelay || orders.Load() != warmOrdersPerPass {
		t.Fatalf("first pass: delay %s, orders %d; want %s and %d", d, orders.Load(), warmCappedDelay, warmOrdersPerPass)
	}
	hosts = append(hosts, "late.customer.test")
	clock.advance(time.Second)
	if d := w.pass(); d != warmCappedDelay || orders.Load() != warmOrdersPerPass {
		t.Fatalf("second pass inside the window: delay %s, orders %d; want %s and still %d", d, orders.Load(), warmCappedDelay, warmOrdersPerPass)
	}
	clock.advance(warmCappedDelay)
	if d := w.pass(); d != warmInterval || orders.Load() != warmOrdersPerPass+1 {
		t.Fatalf("pass after the window: delay %s, orders %d; want %s and %d", d, orders.Load(), warmInterval, warmOrdersPerPass+1)
	}
}

// startWarm runs the warm's loop until the test ends.
func startWarm(t *testing.T, w *certWarm) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.loop(stop)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

// waitCount polls an atomic counter until it reaches want.
func waitCount(t *testing.T, n *atomic.Int32, want int32, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for n.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("%s = %d; want %d", what, n.Load(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

// THE fix. A host that appears in the set between hourly passes is ordered
// when the warm is woken, not an hour later.
func TestWarmWakeOrdersANewHostAtOnce(t *testing.T) {
	var mu sync.Mutex
	hosts := []string{}
	var orders atomic.Int32
	w := newCertWarm(
		func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), hosts...)
		},
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName == "new.customer.test" {
				orders.Add(1)
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	// The boot pass, over an empty set, has FINISHED: passDone runs after
	// pass() returns, so the host added below cannot be in its snapshot and
	// only a working wake can order it.
	waitCount(t, &passes, 1, "passes")
	mu.Lock()
	hosts = []string{"new.customer.test"}
	mu.Unlock()
	w.nudge()
	waitCount(t, &orders, 1, "orders for the new host")
}

// A wake with nothing new in the set runs no pass. Reloads happen on every
// deploy anywhere in the fleet; each one must not cost a records LIST and a
// re-arm of every host.
func TestWarmWakeWithNothingNewRunsNoPass(t *testing.T) {
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { return true },
		nil,
		nil,
	)
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	for i := 0; i < 5; i++ {
		w.nudge()
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes = %d, want 1 — a wake over an already-warmed set ran a pass", got)
	}
}

// A non-issuer orders nothing, so a wake there must not run a pass at all.
func TestWarmWakeOnANonIssuerRunsNoPass(t *testing.T) {
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { return true },
		func() (context.Context, bool) { return nil, false },
		nil,
	)
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	w.nudge()
	time.Sleep(30 * time.Millisecond)
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes = %d, want 1 — a non-issuer ran a pass on a wake", got)
	}
}

// A host already waiting on its DNS has its own retry schedule. A wake must
// not run an extra pass for it, or every reload in the fleet would re-check
// a domain whose owner has not finished their DNS.
func TestWarmWakeIgnoresAHostAlreadyWaitingOnDNS(t *testing.T) {
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { return false },
		nil,
		nil,
	)
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	w.nudge()
	time.Sleep(30 * time.Millisecond)
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes = %d, want 1 — a wake re-checked a host already on its DNS schedule", got)
	}
}

// A host in failure backoff is not new either.
func TestWarmWakeIgnoresAHostInBackoff(t *testing.T) {
	w := newCertWarm(
		func() []string { return []string{"bad.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, context.DeadlineExceeded },
		func(string) bool { return true },
		nil,
		nil,
	)
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	w.nudge()
	time.Sleep(30 * time.Millisecond)
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes = %d, want 1 — a wake retried a host inside its backoff", got)
	}
}

// The per-pass order cap is a rate. Hosts the cap skipped look new, so a
// wake during a backlog must not start another batch before the capped
// pass's own short delay is up: reloads happen all over the fleet, and each
// one would otherwise spend another warmOrdersPerPass of the shared ACME
// account.
func TestWarmWakeDuringACappedBacklogRunsNoPass(t *testing.T) {
	var hosts []string
	for i := 0; i < warmOrdersPerPass+5; i++ {
		hosts = append(hosts, string(rune('a'+i))+".customer.test")
	}
	var orders atomic.Int32
	w := newCertWarm(
		func() []string { return hosts },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { orders.Add(1); return &tls.Certificate{}, nil },
		func(string) bool { return true },
		nil,
		nil,
	)
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	if !w.hasNewHost() {
		t.Fatal("precondition: the capped hosts should read as new")
	}
	for i := 0; i < 5; i++ {
		w.nudge()
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes = %d, want 1 — a wake drained the capped backlog early", got)
	}
	if got := orders.Load(); got != warmOrdersPerPass {
		t.Fatalf("orders = %d, want the cap of %d", got, warmOrdersPerPass)
	}
}

// The DNS gate reuses the edge set rather than re-reading it from the bucket
// for every host on every pass. Reading it lists and fetches every box's
// snapshot and edges file; with the fast DNS-miss schedule, a per-host read
// would multiply that by every pending domain, every minute.
func TestDNSGateReusesTheEdgeSet(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	reads := 0
	gate := dnsGateAt(
		func(string) ([]string, error) { return []string{"203.0.113.9"}, nil },
		func() []string { reads++; return []string{"203.0.113.7"} },
		clock.now,
	)
	for i := 0; i < 20; i++ {
		gate("h" + string(rune('a'+i)) + ".customer.test")
	}
	clock.advance(warmEdgeSetTTL - time.Second)
	gate("again.customer.test")
	if reads != 1 {
		t.Fatalf("edge set read %d times inside its TTL, want 1", reads)
	}
	clock.advance(2 * time.Second)
	gate("later.customer.test")
	if reads != 2 {
		t.Fatalf("edge set read %d times after its TTL, want 2", reads)
	}
}

// An empty edge set read is the fail-closed case. It is reused only briefly,
// so one pass over many new hosts reads the bucket once while it is down,
// and the gate opens again soon after the bucket comes back.
func TestDNSGateReusesAnEmptyEdgeSetOnlyBriefly(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var set []string
	reads := 0
	gate := dnsGateAt(
		func(string) ([]string, error) { return []string{"203.0.113.7"}, nil },
		func() []string { reads++; return set },
		clock.now,
	)
	for i := 0; i < 10; i++ {
		if gate("h" + string(rune('a'+i)) + ".customer.test") {
			t.Fatal("an empty edge set opened the gate")
		}
	}
	if reads != 1 {
		t.Fatalf("an empty edge set was read %d times in one burst, want 1", reads)
	}
	set = []string{"203.0.113.7"}
	clock.advance(warmEdgeSetEmptyTTL)
	if !gate("www.customer.test") {
		t.Fatal("the empty read was reused past its short window: the gate stayed shut after the edge set came back")
	}
}

// loopWarm runs the loop with a fast gate tick, so a test can watch what the
// tick does without waiting a minute.
func loopWarm(t *testing.T, w *certWarm) *atomic.Int32 {
	t.Helper()
	w.gateTick = 5 * time.Millisecond
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	return &passes
}

// leaseWarm is a warm over one already-warmed host plus whatever the test
// adds, with an issuer gate the test flips. lostSeen is signalled each time
// the gate is read while the lease is away.
func leaseWarm(t *testing.T) (w *certWarm, add func(string), issuer *atomic.Bool, lostSeen chan struct{}, orders *atomic.Int32) {
	t.Helper()
	var mu sync.Mutex
	hosts := []string{"old.customer.test"}
	issuer = &atomic.Bool{}
	issuer.Store(true)
	lostSeen = make(chan struct{}, 1)
	orders = &atomic.Int32{}
	w = newCertWarm(
		func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), hosts...)
		},
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName != "old.customer.test" {
				orders.Add(1)
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		func() (context.Context, bool) {
			if !issuer.Load() {
				select {
				case lostSeen <- struct{}{}:
				default:
				}
				return nil, false
			}
			return context.Background(), true
		},
		nil,
	)
	add = func(h string) {
		mu.Lock()
		hosts = append(hosts, h)
		mu.Unlock()
	}
	return w, add, issuer, lostSeen, orders
}

// A box that takes the issuer lease orders within a gate tick, not at its
// next hourly pass. The hard case is the one a dropped wake leaves behind:
// the lease goes away, a new host's wake arrives and is refused, and the
// lease comes back before any gate tick saw it go. The refused wake itself
// has to count as seeing it go.
func TestWarmOrdersWhenTheLeaseComesBackBetweenTicks(t *testing.T) {
	w, add, issuer, lostSeen, orders := leaseWarm(t)
	w.gateTick = 100 * time.Millisecond
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	issuer.Store(false)
	add("new.customer.test")
	w.nudge()
	select {
	case <-lostSeen: // the wake read the gate while the lease was away
	case <-time.After(2 * time.Second):
		t.Fatal("the wake never read the gate")
	}
	issuer.Store(true)
	waitCount(t, orders, 1, "orders after the lease came back")
	waitCount(t, &passes, 2, "passes")
}

// The gate check keeps its own deadline. Reloads all over the fleet wake the
// loop far more often than once a minute; if each wake restarted the gate
// wait, a box that had just taken the lease would never look, and a host
// already on the DNS schedule (which a wake does not count as new) would
// wait for the hourly pass.
func TestWarmGateCheckIsNotPostponedByWakes(t *testing.T) {
	w, add, issuer, _, orders := leaseWarm(t)
	w.gateTick = 50 * time.Millisecond
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	pointing := atomic.Bool{}
	w.pointsHere = func(h string) bool { return h == "old.customer.test" || pointing.Load() }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	// A host that misses DNS while this box is the issuer: it goes on the
	// schedule, a minute out, so a wake does not count it as new.
	add("pending.customer.test")
	issuer.Store(false)
	time.Sleep(150 * time.Millisecond) // a gate tick sees the lease go
	w.mu.Lock()
	w.dnsMisses["pending.customer.test"] = dnsMiss{first: time.Now(), next: time.Now().Add(time.Hour)}
	w.mu.Unlock()
	pointing.Store(true)
	issuer.Store(true)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				w.nudge()
			}
		}
	}()
	waitCount(t, orders, 1, "orders while wakes kept arriving")
}

// The loop's DNS probe is what turns a customer finishing their DNS into an
// order: once the pending host points here, a pass runs and orders it.
func TestWarmLoopOrdersOnceAPendingHostPoints(t *testing.T) {
	var pointing atomic.Bool
	w, clock, _, orders := dnsWarm(t, "www.customer.test", &pointing)
	passes := loopWarm(t, w)
	time.Sleep(20 * time.Millisecond)
	if passes.Load() != 1 {
		t.Fatalf("passes = %d before the host was due, want 1", passes.Load())
	}
	pointing.Store(true)
	clock.advance(warmDNSRetryFast)
	waitCount(t, orders, 1, "orders once the host points")
}

// Losing the lease with a DNS re-check due must not spin the loop until the
// next gate tick. probeDNS stands down without moving the schedule, so the
// loop has to stop counting a re-check it cannot run.
func TestWarmLoopDoesNotSpinOnADueProbeAfterLosingTheLease(t *testing.T) {
	var issuer atomic.Bool
	issuer.Store(true)
	var gateReads atomic.Int32
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil },
		func(string) bool { return false },
		func() (context.Context, bool) {
			gateReads.Add(1)
			return context.Background(), issuer.Load()
		},
		nil,
	)
	w.gateTick = time.Hour
	var passes atomic.Int32
	w.passDone = func() { passes.Add(1) }
	startWarm(t, w)
	waitCount(t, &passes, 1, "passes")
	// Bring the boot pass's re-check forward to just ahead, then make the
	// loop take its new wait: a wake while still the issuer is dropped (the
	// host is on the schedule), and the loop recomputes.
	w.mu.Lock()
	m := w.dnsMisses["www.customer.test"]
	m.next = time.Now().Add(40 * time.Millisecond)
	w.dnsMisses["www.customer.test"] = m
	w.mu.Unlock()
	w.nudge()
	time.Sleep(10 * time.Millisecond)
	issuer.Store(false) // lost before the re-check comes due
	time.Sleep(80 * time.Millisecond)
	before := gateReads.Load()
	time.Sleep(100 * time.Millisecond)
	if n := gateReads.Load() - before; n > 5 {
		t.Fatalf("the gate was read %d times in 100ms: the loop is spinning on a re-check it cannot run", n)
	}
}

// A pending host that keeps missing never runs a pass: the probe is DNS-only.
func TestWarmLoopProbeOfAMissingHostRunsNoPass(t *testing.T) {
	var pointing atomic.Bool
	w, clock, checks, _ := dnsWarm(t, "www.customer.test", &pointing)
	passes := loopWarm(t, w)
	for i := 0; i < 3; i++ {
		clock.advance(warmDNSRetryFast)
		waitCount(t, checks, int32(i+2), "DNS checks")
	}
	if passes.Load() != 1 {
		t.Fatalf("passes = %d, want 1 — probing a missing host ran a full pass", passes.Load())
	}
}

// nudge is called from the reload path and the home map's refresh; it must
// never block them, with or without a loop running.
func TestWarmNudgeNeverBlocks(t *testing.T) {
	w := newCertWarm(nil, nil, nil, nil, nil)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			w.nudge()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("nudge blocked")
	}
	var nilWarm *certWarm
	nilWarm.nudge() // no panic
}

// The reload hook was a single slot the wildcard manager held. Both it and
// the warm need it now, so registering a second hook must not drop the first.
func TestOnReloadKeepsEveryHook(t *testing.T) {
	e := &Edge{}
	var a, b atomic.Int32
	e.OnReload(func() { a.Add(1) })
	e.OnReload(func() { b.Add(1) })
	e.runReloadHooks()
	if a.Load() != 1 || b.Load() != 1 {
		t.Fatalf("hooks ran a=%d b=%d, want 1 each", a.Load(), b.Load())
	}
}

// The home map wakes the warm when the set of hosts homed ELSEWHERE changes.
// That is how the issuer hears about a custom domain attached on another
// box: setHostsWake only fires on platform-class names, which never include
// a custom domain.
func TestHomeMapServedWakeFiresOnACustomDomain(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"app.acct.apps.test":{"role":"home","platform":true}}}`)
	m := newHomeMap(s, "annie")
	var woke atomic.Int32
	m.setServedWake(func() { woke.Add(1) })
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 1)
	refreshHomeMap(t, m) // unchanged: no wake
	time.Sleep(20 * time.Millisecond)
	if woke.Load() != 1 {
		t.Fatalf("an unchanged refresh woke the warm (%d)", woke.Load())
	}
	// A custom domain attached on betty: unclassed, exact, dialable.
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"app.acct.apps.test":{"role":"home","platform":true},"www.customer.test":{"role":"home","alias":true}}}`)
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 2)
	// Betty's address moving changes no name: no wake.
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"3.3.3.3","hosts":{"app.acct.apps.test":{"role":"home","platform":true},"www.customer.test":{"role":"home","alias":true}}}`)
	refreshHomeMap(t, m)
	time.Sleep(20 * time.Millisecond)
	if woke.Load() != 2 {
		t.Fatalf("a moved address woke the warm (%d)", woke.Load())
	}
	// The platform-class wake and the served wake are separate hooks: setting
	// one must not replace the other.
	var platform atomic.Int32
	m.setHostsWake(func() { platform.Add(1) })
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"3.3.3.3","hosts":{"app.acct.apps.test":{"role":"home","platform":true},"www.customer.test":{"role":"home","alias":true},"two.acct.apps.test":{"role":"home","platform":true}}}`)
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 3)
	waitWoke(t, &platform, 1)

	var nilMap *homeMap
	nilMap.setServedWake(func() {}) // no panic
}
