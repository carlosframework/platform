package activator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

type suspectTestPage struct{ subject, body string }
type suspectTestPages struct {
	mu    sync.Mutex
	pages []suspectTestPage
}

func (p *suspectTestPages) wire(t *testing.T, b *ExecBackend) {
	t.Helper()
	b.Page = func(ctx context.Context, level, subject, body string) error {
		if ctx.Err() != nil {
			t.Errorf("spent page context: %v", ctx.Err())
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
			t.Errorf("page deadline: %v, %v", deadline, ok)
		}
		if level != alerting.LevelWarning {
			t.Errorf("page level: %s", level)
		}
		// A page sink may read the metric; the tracker must release its lock first.
		b.SuspectHolderHosts(time.Now())
		p.mu.Lock()
		defer p.mu.Unlock()
		p.pages = append(p.pages, suspectTestPage{subject, body})
		return nil
	}
}
func (p *suspectTestPages) snapshot() []suspectTestPage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]suspectTestPage(nil), p.pages...)
}
func suspectRefuse(t *testing.T, b *ExecBackend, rt registry.Route) {
	t.Helper()
	_, err := b.Acquire(context.Background(), rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) {
		t.Fatalf("expected refused acquire, got %v", err)
	}
	if lockWrites(t, b, rt) != 0 {
		t.Fatal("refused acquire wrote a lock")
	}
}

func TestSuspectHolderThresholdAndHourly(t *testing.T) {
	logs := captureLog(t)
	startExpiry := time.Now().Add(-time.Hour).Truncate(time.Second)
	b, rt, _ := takeoverBackend(t, startExpiry, &terminatedOracle{})
	now := startExpiry.Add(time.Second)
	start := startExpiry
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	suspectRefuse(t, b, rt)
	now = start.Add(9*time.Minute + 59*time.Second)
	suspectRefuse(t, b, rt)
	if got := len(pages.snapshot()); got != 0 {
		t.Fatalf("pages before 10 minutes=%d", got)
	}
	if n := b.SuspectHolderHosts(now); n != 0 {
		t.Fatalf("early count=%d", n)
	}
	now = start.Add(10 * time.Minute)
	suspectRefuse(t, b, rt)
	wantBody := fmt.Sprintf("Instance %s has an expired lease. EC2 has not confirmed that this instance terminated. The leases for these hosts expired at least 10 minutes ago: %s. If the instance is in an Auto Scaling group, terminate it in that group. If it is a fixed box, check its access to S3 and its agent first. This page repeats every hour while takeover remains refused. (ha_suspect_holder)", "i-b", rt.Host)
	if got := pages.snapshot(); len(got) != 1 || got[0].subject != "Instance i-b is holding hosts it does not serve." || got[0].body != wantBody {
		t.Fatalf("crossing pages=%+v", got)
	}
	if n := b.SuspectHolderHosts(now); n != 1 {
		t.Fatalf("crossing count=%d", n)
	}
	if n := b.SuspectHolderHosts(now.Add(5*time.Minute - time.Nanosecond)); n != 1 {
		t.Fatalf("fresh count=%d", n)
	}
	if n := b.SuspectHolderHosts(now.Add(5 * time.Minute)); n != 0 {
		t.Fatalf("stale count=%d", n)
	}
	for _, d := range []time.Duration{20 * time.Minute, 40 * time.Minute, 60 * time.Minute, 70*time.Minute - time.Nanosecond} {
		now = start.Add(d)
		suspectRefuse(t, b, rt)
	}
	if got := len(pages.snapshot()); got != 1 {
		t.Fatalf("pages within hour=%d", got)
	}
	now = start.Add(70 * time.Minute)
	suspectRefuse(t, b, rt)
	if got := len(pages.snapshot()); got != 2 {
		t.Fatalf("hourly pages=%d", got)
	}
	if n := strings.Count(logs.String(), "(ha_suspect_holder)"); n != 1 {
		t.Fatalf("crossing logs=%d", n)
	}
}

func TestSuspectHolderGroupingAndLimit(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	now := time.Now()
	start := now
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	report := func(host, owner string) {
		b.note(host, owner, false, start, 1, now)
	}
	for i := 11; i >= 0; i-- {
		report(fmt.Sprintf("host-%02d.example.com", i), "i-b")
	}
	now = start.Add(9 * time.Minute)
	for i := 0; i < 12; i++ {
		report(fmt.Sprintf("host-%02d.example.com", i), "i-b")
	}
	now = start.Add(10 * time.Minute)
	report("host-00.example.com", "i-b")
	got := pages.snapshot()
	want := []string{}
	for i := 0; i < 10; i++ {
		want = append(want, fmt.Sprintf("host-%02d.example.com", i))
	}
	if len(got) != 1 || !strings.Contains(got[0].body, strings.Join(want, ", ")+" and 2 more") || strings.Contains(got[0].body, "host-10") {
		t.Fatalf("group page=%+v", got)
	}
	report("other.example.com", "i-c")
	now = now.Add(10 * time.Minute)
	report("other.example.com", "i-c")
	if got := pages.snapshot(); len(got) != 2 || !strings.Contains(got[1].subject, "i-c") {
		t.Fatalf("owner pages=%+v", got)
	}
}

func TestSuspectHolderRecoveryClears(t *testing.T) {
	for _, mode := range []string{"terminated", "same-box"} {
		t.Run(mode, func(t *testing.T) {
			oracle := &terminatedOracle{yes: map[string]bool{}}
			b, rt, _ := takeoverBackend(t, time.Now().Add(-time.Minute), oracle)
			now := time.Now()
			b.suspectHolders.now = func() time.Time { return now }
			var pages suspectTestPages
			pages.wire(t, b)
			suspectRefuse(t, b, rt)
			now = now.Add(10 * time.Minute)
			suspectRefuse(t, b, rt)
			switch mode {
			case "terminated":
				oracle.yes["i-b"] = true
			case "same-box":
				putLockFor(t, b, rt, leaseBody(t, hafresh.OwnerFor(lease.CurrentSelf(), 7, true), time.Now().Add(-time.Minute)))
				sameBoxReady(b)
			}
			l, err := b.Acquire(context.Background(), rt)
			if err != nil {
				t.Fatal(err)
			}
			releaseHALease(t, l)
			if n := b.SuspectHolderHosts(now); n != 0 {
				t.Fatalf("successful acquire retained %d suspects", n)
			}
			expiry := now
			b.note(rt.Host, "i-c", false, expiry, 1, now)
			now = now.Add(9*time.Minute + 59*time.Second)
			b.note(rt.Host, "i-c", false, expiry, 1, now)
			if got := len(pages.snapshot()); got != 1 {
				t.Fatalf("new owner paged early: %d", got)
			}
		})
	}
}

func TestSuspectHolderResetOwnerAndGap(t *testing.T) {
	for _, changeOwner := range []bool{false, true} {
		t.Run(fmt.Sprint(changeOwner), func(t *testing.T) {
			b := &ExecBackend{ServedPools: eligibleSharedPools}
			now := time.Now()
			start := now
			b.suspectHolders.now = func() time.Time { return now }
			var pages suspectTestPages
			pages.wire(t, b)
			rt := registry.Route{Host: "host.example.com"}
			b.note(rt.Host, "i-b", false, start.Add(-time.Second), 1, now)
			owner := "i-b"
			now = start.Add(30 * time.Minute)
			if changeOwner {
				owner = "i-c"
				now = start.Add(9 * time.Minute)
			}
			expiry := now
			b.note(rt.Host, owner, false, expiry, 2, now)
			now = now.Add(9*time.Minute + 59*time.Second)
			b.note(rt.Host, owner, false, expiry, 2, now)
			if len(pages.snapshot()) != 0 {
				t.Fatal("reset clock paged early")
			}
			now = now.Add(time.Second)
			b.note(rt.Host, owner, false, expiry, 2, now)
			if len(pages.snapshot()) != 1 {
				t.Fatal("reset clock failed to page")
			}
		})
	}
}

func TestSuspectHolderFinalizerExcludedAndConfirmedClear(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	now := time.Now()
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	rt := registry.Route{Host: "host.example.com"}
	ctx := context.WithValue(context.Background(), adoptionCauseKey{}, "b")
	b.reportTakeover(ctx, rt, "i-b", false, nil)
	now = now.Add(10 * time.Minute)
	b.reportTakeover(ctx, rt, "i-b", false, nil)
	if got := pages.snapshot(); len(got) != 1 || strings.Contains(got[0].body, "ha_suspect_holder") {
		t.Fatalf("finalizer pages=%+v", got)
	}
	if b.SuspectHolderHosts(now) != 0 {
		t.Fatal("finalizer tracked as suspect")
	}
	expiry := now
	b.note(rt.Host, "i-b", false, expiry, 1, now)
	now = now.Add(10 * time.Minute)
	b.note(rt.Host, "i-b", false, expiry, 1, now)
	if b.SuspectHolderHosts(now) != 1 {
		t.Fatal("visitor not tracked")
	}
	b.reportTakeover(ctx, rt, "i-b", true, nil)
	if b.SuspectHolderHosts(now) != 0 {
		t.Fatal("confirmed termination not cleared")
	}
}

func TestSuspectHolderSameBox(t *testing.T) {
	logs := captureLog(t)
	b, rt := haBackend(t, "host.example.com")
	b.StartupSwept = func() bool { return false }
	expiry := time.Now().Add(-time.Hour).Truncate(time.Second)
	now := expiry.Add(time.Second)
	putLockFor(t, b, rt, leaseBody(t, hafresh.OwnerFor(lease.CurrentSelf(), 7, true), expiry))
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	before := len(haFixOf(b).fx.Requests())
	for _, d := range []time.Duration{0, 10 * time.Minute} {
		now = now.Add(d)
		suspectRefuse(t, b, rt)
	}
	wantBody := fmt.Sprintf("This box could not prove that its earlier processes for these hosts have stopped: %s. Their leases expired at least 10 minutes ago. No other box may take them without proof. If this box is in an Auto Scaling group, terminate it in that group. If it is a fixed box, check the agent's startup sweep and cgroup delegation. This page repeats every hour while takeover remains refused. (ha_suspect_holder_same_box)", rt.Host)
	if got := pages.snapshot(); len(got) != 1 || got[0].subject != "Box i-a cannot recover hosts after a restart." || got[0].body != wantBody {
		t.Fatalf("same-box pages=%+v", got)
	}
	if len(haFixOf(b).fx.Requests()) != before+2 || lockWrites(t, b, rt) != 0 {
		t.Fatal("same-box tracking added storage requests")
	}
	if strings.Count(logs.String(), "(ha_suspect_holder_same_box)") != 1 {
		t.Fatalf("same-box log: %s", logs)
	}
}

func TestSuspectHolderConcurrentSpentContext(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	now := time.Now()
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	rt := registry.Route{Host: "host.example.com"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.OwnerTerminated = func(context.Context, string) (bool, error) { return false, context.Canceled }
	view := hafresh.View{Lock: hafresh.Lock{Owner: heldByB, Generation: 1, ExpiresAt: now}}
	observe := b.observeHARefusal(ctx, rt)
	observe(view, hafresh.Decision{Action: hafresh.ActRefuse, Reason: hafresh.ReasonOtherExpired})
	now = now.Add(10 * time.Minute)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			observe(view, hafresh.Decision{Action: hafresh.ActRefuse, Reason: hafresh.ReasonOtherExpired})
			b.SuspectHolderHosts(now)
		})
	}
	wg.Wait()
	if got := len(pages.snapshot()); got != 1 {
		t.Fatalf("concurrent pages=%d", got)
	}
}

func TestSuspectHolderNilPageStillCounts(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	now := time.Now()
	expiry := now
	b.suspectHolders.now = func() time.Time { return now }
	rt := registry.Route{Host: "host.example.com"}
	b.note(rt.Host, "i-b", false, expiry, 1, now)
	now = now.Add(10 * time.Minute)
	b.note(rt.Host, "i-b", false, expiry, 1, now)
	if b.SuspectHolderHosts(now) != 1 {
		t.Fatal("nil page lost suspect")
	}
}

func TestSuspectHolderAcquireBetweenRefusals(t *testing.T) {
	startExpiry := time.Now().Add(-time.Hour).Truncate(time.Second)
	b, rt, _ := takeoverBackend(t, startExpiry, &terminatedOracle{})
	now := startExpiry.Add(time.Second)
	start := now
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	suspectRefuse(t, b, rt)
	now = start.Add(5 * time.Minute)
	putLockFor(t, b, rt, leaseBody(t, hafresh.OwnerFor(lease.CurrentSelf(), 7, true), time.Now().Add(-time.Minute)))
	sameBoxReady(b)
	l, err := b.Acquire(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	putLockFor(t, b, rt, leaseBody(t, heldByB, start.Add(5*time.Minute)))
	writes := lockWrites(t, b, rt)
	for _, d := range []time.Duration{5 * time.Minute, 10 * time.Minute} {
		now = start.Add(d)
		if _, err := b.Acquire(context.Background(), rt); err == nil {
			t.Fatal("foreign owner was acquired")
		}
	}
	if len(pages.snapshot()) != 0 {
		t.Fatal("acquire between refusals did not reset clock")
	}
	now = start.Add(15 * time.Minute)
	if _, err := b.Acquire(context.Background(), rt); err == nil {
		t.Fatal("foreign owner was acquired")
	}
	if len(pages.snapshot()) != 1 {
		t.Fatal("new refusal period did not page")
	}
	if lockWrites(t, b, rt) != writes {
		t.Fatal("later refusals wrote a lock")
	}
}

func TestSuspectHolderPageListsOnlySustainedRecentRefusals(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	now := time.Now()
	start := now
	b.suspectHolders.now = func() time.Time { return now }
	var pages suspectTestPages
	pages.wire(t, b)
	report := func(host string) {
		expiry := start.Add(-time.Nanosecond)
		if host == "young.example.com" {
			expiry = now.Add(-time.Nanosecond)
		}
		b.note(host, "i-b", false, expiry, 1, now)
	}
	report("stale.example.com")
	report("active.example.com")
	now = start.Add(9 * time.Minute)
	report("young.example.com")
	now = start.Add(10 * time.Minute)
	report("active.example.com")
	got := pages.snapshot()
	if len(got) != 1 || !strings.Contains(got[0].body, "active.example.com") || strings.Contains(got[0].body, "stale.example.com") || strings.Contains(got[0].body, "young.example.com") {
		t.Fatalf("page hosts=%+v", got)
	}
}

func TestSuspectHolderUsesObservedExpiry(t *testing.T) {
	for _, adapter := range []bool{false, true} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("adapter=%t/late=%t", adapter, late), func(t *testing.T) {
				expiry := time.Now().Add(-time.Hour).Truncate(time.Second)
				oracle := &terminatedOracle{}
				b, rt, _ := takeoverBackend(t, expiry, oracle)
				if adapter {
					b.TerminationProofs = &lease.TerminationProofAdapter{}
				}
				before := len(haFixOf(b).fx.Requests())
				now := expiry.Add(4*time.Minute + 13*time.Second)
				b.suspectHolders.now = func() time.Time { return now }
				var pages suspectTestPages
				pages.wire(t, b)
				if late {
					now = expiry.Add(14 * time.Minute)
				} else {
					suspectRefuse(t, b, rt)
					now = expiry.Add(9*time.Minute + 59*time.Second)
					suspectRefuse(t, b, rt)
					if len(pages.snapshot()) != 0 || b.SuspectHolderHosts(now) != 0 {
						t.Fatal("paged before expiry + 10 minutes")
					}
					now = expiry.Add(10 * time.Minute)
				}
				suspectRefuse(t, b, rt)
				if len(pages.snapshot()) != 1 || b.SuspectHolderHosts(now) != 1 {
					t.Fatalf("expiry-based threshold: pages=%d count=%d", len(pages.snapshot()), b.SuspectHolderHosts(now))
				}
				probes := 3
				if late {
					probes = 1
				}
				if len(haFixOf(b).fx.Requests())-before != probes {
					t.Fatal("tracker added storage reads")
				}
				if !adapter && len(oracle.calls()) != probes {
					t.Fatal("tracker added termination reads")
				}
			})
		}
	}
}

func TestSuspectHolderUsesObservedExpiryChanges(t *testing.T) {
	for _, change := range []string{"owner", "generation", "renewal", "zero", "future"} {
		t.Run(change, func(t *testing.T) {
			b := &ExecBackend{}
			var pages suspectTestPages
			pages.wire(t, b)
			expiry := time.Now().Add(-time.Hour)
			now := expiry.Add(9 * time.Minute)
			b.note("host", "i-b", false, expiry, 1, now)
			owner, gen, next := "i-b", int64(1), expiry.Add(8*time.Minute)
			switch change {
			case "owner":
				owner = "i-c"
			case "generation":
				gen = 2
			case "zero":
				next = time.Time{}
			case "future":
				next = now.Add(time.Hour)
			}
			b.note("host", owner, false, next, gen, now)
			now = expiry.Add(10 * time.Minute)
			b.note("host", owner, false, next, gen, now)
			if len(pages.snapshot()) != 0 || b.SuspectHolderHosts(now) != 0 {
				t.Fatal("earlier lease deadline survived")
			}
			if change == "zero" || change == "future" {
				if len(b.suspectHolders.hosts) != 0 {
					t.Fatal("invalid/future expiry retained")
				}
				return
			}
			now = next.Add(10 * time.Minute)
			b.note("host", owner, false, next, gen, now)
			if len(pages.snapshot()) != 1 || b.SuspectHolderHosts(now) != 1 {
				t.Fatal("replacement lease did not page at its expiry + 10m")
			}
			if entry := b.suspectHolders.hosts["host"]; entry.ownerIID != owner || entry.generation != gen || !entry.expiresAt.Equal(next) {
				t.Fatalf("entry=%+v", entry)
			}
		})
	}
}

func TestSuspectHolderUsesObservedExpiryExclusions(t *testing.T) {
	for _, mode := range []string{"pool", "capacity", "legacy", "malformed-marker", "missing-iid", "zero-expiry", "held", "no-proof", "finalizer"} {
		t.Run(mode, func(t *testing.T) {
			expiry := time.Now().Add(-time.Hour).Truncate(time.Second)
			oracle := &terminatedOracle{}
			b, rt, _ := takeoverBackend(t, expiry, oracle)
			now := expiry.Add(14 * time.Minute)
			b.suspectHolders.now = func() time.Time { return now }
			var pages suspectTestPages
			pages.wire(t, b)
			ctx := context.Background()
			switch mode {
			case "pool":
				b.ServedPools = nil
				rt.Pool = "hapair"
			case "capacity":
				ctx = context.WithValue(ctx, dutyContextKey{}, dutyRestriction{allow: func(hafresh.View) error { return errors.New("capacity refused") }})
			case "legacy":
				putLockFor(t, b, rt, leaseBody(t, "old:123", expiry))
			case "malformed-marker":
				putLockFor(t, b, rt, leaseBody(t, "released/v1;ref=b;iid=i-b", expiry))
			case "missing-iid":
				putLockFor(t, b, rt, leaseBody(t, "box/v1;ref=b;pid=7;ha=1", expiry))
			case "zero-expiry":
				putLockFor(t, b, rt, leaseBody(t, heldByB, time.Time{}))
			case "held":
				putLockFor(t, b, rt, leaseBody(t, heldByB, time.Now().Add(time.Hour)))
			case "no-proof":
				b.OwnerTerminated = nil
			case "finalizer":
				ctx = context.WithValue(ctx, adoptionCauseKey{}, "b")
			}
			for range 2 {
				if l, err := b.Acquire(ctx, rt); err == nil {
					releaseHALease(t, l)
					t.Fatal("excluded refusal acquired")
				}
				now = now.Add(11 * time.Minute)
			}
			if len(b.suspectHolders.hosts) != 0 || b.SuspectHolderHosts(now) != 0 {
				t.Fatal("excluded refusal entered visitor tracker")
			}
			wantPages := 0
			if mode == "finalizer" {
				wantPages = 1
			}
			if len(pages.snapshot()) != wantPages {
				t.Fatalf("pages=%+v", pages.snapshot())
			}
			if lockWrites(t, b, rt) != 0 {
				t.Fatal("refusal wrote lease")
			}
		})
	}
}

func TestSuspectHolderIdleEvictionAndHeldRenewal(t *testing.T) {
	b := &ExecBackend{}
	expiry := time.Now().Add(-time.Hour)
	b.note("idle", "i-b", false, expiry, 1, expiry.Add(time.Second))
	b.note("active", "i-c", false, expiry, 1, expiry.Add(30*time.Minute+time.Second))
	if _, ok := b.suspectHolders.hosts["idle"]; ok {
		t.Fatal("idle entry retained")
	}
	view := hafresh.View{Lock: hafresh.Lock{Owner: heldByB, Generation: 2, ExpiresAt: time.Now().Add(time.Hour)}}
	b.observeHARefusal(context.Background(), registry.Route{Host: "active"})(view, hafresh.Decision{Action: hafresh.ActHeld, Reason: heldByB})
	if len(b.suspectHolders.hosts) != 0 {
		t.Fatal("renewed held lease retained expired suspicion")
	}
}

func TestSuspectHolderGenerationChangesWithoutExpiryChange(t *testing.T) {
	b := &ExecBackend{}
	expiry := time.Now().Add(-time.Hour)
	now := expiry.Add(9 * time.Minute)
	b.note("host", "i-b", false, expiry, 1, now)
	b.note("host", "i-b", false, expiry, 2, now)
	if entry := b.suspectHolders.hosts["host"]; entry.generation != 2 || !entry.expiresAt.Equal(expiry) {
		t.Fatalf("entry=%+v", entry)
	}
	if b.SuspectHolderHosts(now) != 0 {
		t.Fatal("generation change caused early count")
	}
}
