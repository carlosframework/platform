package host

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

type telemetryBlockingStore struct {
	release.Store
	key     string
	entered chan struct{}
	resume  chan struct{}
}

func (s *telemetryBlockingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		close(s.entered)
		select {
		case <-s.resume:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key)
}

type telemetryObservations struct{ obs []analytics.Obs }

func (m *telemetryObservations) Observe(ob analytics.Obs) { m.obs = append(m.obs, ob) }

func TestTelemetryPassRecordOnlySerializesReadAndPublication(t *testing.T) {
	for _, armed := range []bool{false, true} {
		name := "disarmed"
		if armed {
			name = "armed"
		}
		for _, beforeRead := range []bool{true, false} {
			phase := "after_read"
			if beforeRead {
				phase = "before_read"
			}
			t.Run(name+"/"+phase, func(t *testing.T) {
				testTelemetryPassRecordOnlySerialized(t, armed, beforeRead)
			})
		}
	}
}

func testTelemetryPassRecordOnlySerialized(t *testing.T, armed, beforeRead bool) {
	t.Setenv("CARLOS_EDGE_PROTECT", "block")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newCICountingStore(t)
	reg := edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{
		Host: "shop.example.com", Kind: "static", Account: "bab", App: "shop", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "shop", "current"), 0o755); err != nil {
		t.Fatal(err)
	}
	edge.WithLocalStatic(root)(e)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	meter := &telemetryObservations{}
	e.EnableAnalytics(meter)
	prevA, prevP, prevO := analyticsSink.Load(), protectionSink.Load(), assetOwnersSource.Load()
	keepChangeIndex(t)
	t.Cleanup(func() {
		analyticsSink.Store(prevA)
		protectionSink.Store(prevP)
		assetOwnersSource.Store(prevO)
		protectionLast.reset()
	})
	protectionLast.reset()
	clearChangeIndex()
	if armed {
		armedChangeWatch.Store(release.NewChangeWatch(s))
	}
	setOn := func(on bool) {
		t.Helper()
		if err := telemetry.Update(ctx, s, telemetry.AppKey("bab", "shop"), func(st *telemetry.Settings) {
			st.Analytics = &telemetry.Analytics{Count: telemetry.CountOff}
			st.Protection = nil
			if on {
				st.Analytics.Count = telemetry.CountEdge
				st.Protection = &telemetry.Protection{Mode: telemetry.ProtectRecordOnly}
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	setOn(beforeRead)

	paused, resume := make(chan struct{}), make(chan struct{})
	published, finishPublish := make(chan struct{}), make(chan struct{})
	releaseRead := sync.OnceFunc(func() { close(resume) })
	releasePublish := sync.OnceFunc(func() { close(finishPublish) })
	var workers sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		releaseRead()
		releasePublish()
		workers.Wait()
	})
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("telemetry pass did not reach the handshake")
		}
	}
	assertLocked := func() {
		t.Helper()
		// This pins exclusion without depending on whether the waiting
		// goroutine has been scheduled yet.
		if telemetryPassMu.TryLock() {
			telemetryPassMu.Unlock()
			t.Error("telemetry pass mutex is not held through read and publication")
		}
	}
	type event struct {
		stage string
		on    bool
	}
	events := make(chan event, 12)
	var ownerCalls, protectionCalls atomic.Int32
	secondEntered := make(chan struct{})
	setAssetOwnersSource(func() []registry.Route {
		assertLocked()
		events <- event{stage: "owners"}
		if ownerCalls.Add(1) == 1 {
			if beforeRead {
				close(paused)
				<-resume
			}
		} else {
			close(secondEntered)
		}
		return []registry.Route{{Account: "bdk", App: "cart"}}
	})
	setAnalyticsSink(func(m map[string]bool) {
		assertLocked()
		e.SetAnalyticsOn(m)
		events <- event{"analytics", m["bab/shop"]}
	})
	setProtectionSink(func(m map[string]edge.ProtectionSwitches) {
		assertLocked()
		e.SetProtectionSwitches(m)
		events <- event{"record-only", m["bab/shop"].RecordOnly}
		if protectionCalls.Add(1) == 1 {
			close(published)
			<-finishPublish
			assertLocked()
		}
	})
	var firstStore release.Store = s
	if !beforeRead {
		// The far asset read follows shop's read, so the first pass has
		// already read off while its publication is held back.
		firstStore = &telemetryBlockingStore{
			Store: s, key: telemetry.AppKey("bdk", "cart"), entered: paused, resume: resume,
		}
	}
	firstDone, secondDone := make(chan struct{}), make(chan struct{})
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer close(firstDone)
		telemetryPass(ctx, firstStore, reg)
	}()
	await(paused)
	assertLocked()
	secondStarted := make(chan struct{})
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer close(secondDone)
		assertLocked()
		close(secondStarted)
		telemetryPass(ctx, s, reg)
	}()
	await(secondStarted)
	if beforeRead {
		// A started first but has not read yet; B has started too. A must
		// read and publish before B can enter the owners hook.
		setOn(false)
	} else {
		setOn(true)
	}
	releaseRead()
	await(published)
	assertLocked()
	select {
	case <-secondEntered:
		t.Error("second pass entered before the first finished publishing")
	default:
	}
	protectionLast.mu.Lock()
	firstRemembered := protectionLast.m["bab/shop"].RecordOnly
	protectionLast.mu.Unlock()
	if firstRemembered {
		t.Error("first pass remembered on, want the off value it read")
	}
	setOn(true)
	if armed {
		// A new reader must still obey the process-wide pass lock.
		armedChangeWatch.Store(release.NewChangeWatch(s))
	}
	releasePublish()
	await(firstDone)
	await(secondDone)
	var got []event
	for len(events) > 0 {
		got = append(got, <-events)
	}
	want := []event{
		{stage: "owners"}, {"analytics", false}, {"record-only", false},
		{stage: "owners"}, {"analytics", true}, {"record-only", true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("pass order and values = %v, want %v", got, want)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "http://shop.example.com/.env", nil))
	if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" || w.Header().Get("X-Carlos-Ref") != "" {
		t.Errorf("record-only request = %d %q, want static 404 without a protection reference", w.Code, w.Body.String())
	}
	if len(meter.obs) != 1 {
		t.Errorf("analytics observations = %d, want 1", len(meter.obs))
	}
	protectionLast.mu.Lock()
	remembered := protectionLast.m["bab/shop"].RecordOnly
	protectionLast.mu.Unlock()
	if !remembered {
		t.Error("remembered record-only value is off, want the latest read's on value")
	}
	// A failed read must reuse the newer remembered value too.
	assetOwnersSource.Store(nil)
	setAnalyticsSink(e.SetAnalyticsOn)
	setProtectionSink(e.SetProtectionSwitches)
	armedChangeWatch.Store(nil)
	failed := &keysFailingStore{ciCountingStore: s}
	failed.failing(telemetry.AppKey("bab", "shop"))
	telemetryPass(ctx, failed, reg)
	w = httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "http://shop.example.com/.env", nil))
	if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" || w.Header().Get("X-Carlos-Ref") != "" {
		t.Errorf("failed read undid record-only: %d %q", w.Code, w.Body.String())
	}
}

func TestTelemetrySwitchesResolvePerRoute(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	for _, rt := range []registry.Route{
		{Host: "a.example", Kind: "instance", Account: "bab", App: "web", Status: "ready"},
		{Host: "b.example", Kind: "service", Account: "bab", App: "api", Status: "ready"},
		{Host: "c.example", Kind: "static", Account: "zzz", App: "site", Status: "ready"},
		{Host: "status.example", Kind: "status", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	telemetry.Update(ctx, s, telemetry.AccountKey("bab"), func(st *telemetry.Settings) { st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge} })
	telemetry.Update(ctx, s, telemetry.AppKey("bab", "api"), func(st *telemetry.Settings) { st.Analytics = &telemetry.Analytics{Count: telemetry.CountOff} })
	on, err := telemetrySwitches(ctx, s, reg)
	if err != nil {
		t.Fatal(err)
	}
	if !on["bab/web"] || on["bab/api"] || on["zzz/site"] {
		t.Fatalf("switches = %v", on)
	}
	if _, ok := on["/"]; ok {
		t.Fatal("status routes have no app and must not appear")
	}
}

// keysFailingStore fails every Get of the keys in fail while it is set.
type keysFailingStore struct {
	*ciCountingStore
	mu   sync.Mutex
	fail map[string]bool
}

func (s *keysFailingStore) failing(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = map[string]bool{}
	for _, k := range keys {
		s.fail[k] = true
	}
}

func (s *keysFailingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	failed := s.fail[key]
	s.mu.Unlock()
	if failed {
		s.note("Get", key)
		return nil, "", errors.New("503 slow down")
	}
	return s.ciCountingStore.Get(ctx, key)
}

// The record-only switch map (probe-burst plan Task 5) rides the analytics
// pass to its own sink: every app the box routes, plus every app its far
// asset catch serves without a route (one app-level read each, the account
// never read for them). A failed read keeps the app's last known value, on
// or off, rather than flipping it by error; disarmed, too, where nothing
// else is remembered between passes.
func TestTelemetryPassRecordOnlyMap(t *testing.T) {
	ctx := context.Background()
	cs := newCICountingStore(t)
	fs := &keysFailingStore{ciCountingStore: cs}
	reg := telemetryRoutes(t, "bab", "shop", "blog")
	setRecordOnly := func(acct, app string, on bool) {
		t.Helper()
		if err := telemetry.Update(ctx, cs, telemetry.AppKey(acct, app), func(st *telemetry.Settings) {
			st.Protection = nil
			if on {
				st.Protection = &telemetry.Protection{Mode: telemetry.ProtectRecordOnly}
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	setRecordOnly("bab", "shop", true)
	setRecordOnly("bdk", "cart", true)

	var pushed []map[string]bool
	prevA, prevP, prevO := analyticsSink.Load(), protectionSink.Load(), assetOwnersSource.Load()
	t.Cleanup(func() {
		analyticsSink.Store(prevA)
		protectionSink.Store(prevP)
		assetOwnersSource.Store(prevO)
		protectionLast.reset()
	})
	protectionLast.reset()
	setAnalyticsSink(func(map[string]bool) {})
	setProtectionSink(func(m map[string]edge.ProtectionSwitches) {
		on := map[string]bool{}
		for k, sw := range m {
			on[k] = sw.RecordOnly
		}
		pushed = append(pushed, on)
	})
	// bdk/cart is served here only as declared assets homed on another box.
	setAssetOwnersSource(func() []registry.Route {
		return []registry.Route{{Host: "cart.example.com", Account: "bdk", App: "cart", Kind: "instance"}}
	})
	pass := func() map[string]bool {
		t.Helper()
		n := len(pushed)
		telemetryPass(ctx, fs, reg)
		if len(pushed) != n+1 {
			t.Fatalf("the pass pushed %d maps, want 1", len(pushed)-n)
		}
		return pushed[len(pushed)-1]
	}
	want := func(got map[string]bool, keys ...string) {
		t.Helper()
		w := map[string]bool{}
		for _, k := range keys {
			w[k] = true
		}
		if !maps.Equal(got, w) {
			t.Fatalf("record-only map %v, want %v", got, w)
		}
	}

	cs.reset()
	want(pass(), "bab/shop", "bdk/cart")
	if a, b := cs.count("Get", telemetry.AppKey("bdk", "cart")), cs.count("Get", telemetry.AccountKey("bdk")); a != 1 || b != 0 {
		t.Fatalf("the far app's reads: app %d account %d, want 1 and 0: %v", a, b, cs.got())
	}

	// Its reads fail: both switches stay on, and blog stays off.
	fs.failing(telemetry.AppKey("bab", "shop"), telemetry.AppKey("bdk", "cart"), telemetry.AppKey("bab", "blog"))
	want(pass(), "bab/shop", "bdk/cart")

	// shop is switched off and blog on while the reads still fail: nothing
	// moves until they succeed.
	setRecordOnly("bab", "shop", false)
	setRecordOnly("bab", "blog", true)
	want(pass(), "bab/shop", "bdk/cart")
	fs.failing()
	want(pass(), "bab/blog", "bdk/cart")

	// An app the box no longer serves is forgotten: a failed read for it
	// when it returns starts from off.
	setAssetOwnersSource(func() []registry.Route { return nil })
	want(pass(), "bab/blog")
	setAssetOwnersSource(func() []registry.Route {
		return []registry.Route{{Host: "cart.example.com", Account: "bdk", App: "cart", Kind: "instance"}}
	})
	fs.failing(telemetry.AppKey("bdk", "cart"))
	want(pass(), "bab/blog")
}

// Armed, a far asset app's settings ride the same change-index gate as a
// routed app's: read on the first pass, not on a quiet one, and read again
// when its own file moves. The request budget is one gated read per app.
func TestTelemetryPassRecordOnlyGatedForAssetOwners(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := newCICountingStore(t)
	reg := telemetryRoutes(t, "bab", "shop")
	owners := []registry.Route{{Host: "cart.example.com", Account: "bdk", App: "cart", Kind: "instance"}}
	w := release.NewChangeWatch(cs)
	pollWatch(t, w)
	r := newTelemetryReads(w)
	clock := newGateClock()
	pass := func() telemetrySwitchSet {
		t.Helper()
		set, err := telemetrySettle(ctx, cs, reg, r, clock.now(), owners)
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	cs.reset()
	if set := pass(); set.protection["bdk/cart"].RecordOnly || len(set.unread) != 0 {
		t.Fatalf("first pass %+v", set)
	}
	if n := cs.count("Get", telemetry.AppKey("bdk", "cart")); n != 1 {
		t.Fatalf("the first pass read the far app %d time(s), want 1", n)
	}
	clock.add(time.Minute)
	pollWatch(t, w)
	cs.reset()
	pass()
	if n := cs.count("Get", ""); n != 0 {
		t.Fatalf("a quiet pass read %v", cs.got())
	}
	if err := telemetry.Update(ctx, cs, telemetry.AppKey("bdk", "cart"), func(st *telemetry.Settings) {
		st.Protection = &telemetry.Protection{Mode: telemetry.ProtectRecordOnly}
	}); err != nil {
		t.Fatal(err)
	}
	clock.add(time.Minute)
	pollWatch(t, w)
	cs.reset()
	if set := pass(); !set.protection["bdk/cart"].RecordOnly {
		t.Fatalf("after the far app's change %+v, want it on", set)
	}
	if got := cs.got(); !slices.Equal(got, []string{"Get " + telemetry.AppKey("bdk", "cart")}) {
		t.Fatalf("after the far app's change the pass read %v, want its telemetry.json only", got)
	}
}

// Both of an app's switches come from the one read and go to the edge in the
// one map, for the box's routes and its far asset apps alike, and a failed
// read keeps an app's last known pair. Neither switch follows the other: an
// app may have both, either or none.
func TestTelemetryPassProtectionSwitches(t *testing.T) {
	ctx := context.Background()
	cs := newCICountingStore(t)
	fs := &keysFailingStore{ciCountingStore: cs}
	reg := telemetryRoutes(t, "bab", "shop", "blog")
	set := func(acct, app string, p *telemetry.Protection) {
		t.Helper()
		if err := telemetry.Update(ctx, cs, telemetry.AppKey(acct, app), func(st *telemetry.Settings) { st.Protection = p }); err != nil {
			t.Fatal(err)
		}
	}
	set("bab", "shop", &telemetry.Protection{Mode: telemetry.ProtectRecordOnly, Probes: telemetry.ProbesBlock})
	set("bab", "blog", &telemetry.Protection{Mode: telemetry.ProtectRecordOnly})
	set("bdk", "cart", &telemetry.Protection{Probes: telemetry.ProbesBlock})

	var pushed []map[string]edge.ProtectionSwitches
	prevA, prevP, prevO := analyticsSink.Load(), protectionSink.Load(), assetOwnersSource.Load()
	t.Cleanup(func() {
		analyticsSink.Store(prevA)
		protectionSink.Store(prevP)
		assetOwnersSource.Store(prevO)
		protectionLast.reset()
	})
	protectionLast.reset()
	setAnalyticsSink(func(map[string]bool) {})
	setProtectionSink(func(m map[string]edge.ProtectionSwitches) { pushed = append(pushed, maps.Clone(m)) })
	setAssetOwnersSource(func() []registry.Route {
		return []registry.Route{{Host: "cart.example.com", Account: "bdk", App: "cart", Kind: "instance"}}
	})
	want := func(when string, w map[string]edge.ProtectionSwitches) {
		t.Helper()
		pushed = nil
		telemetryPass(ctx, fs, reg)
		if len(pushed) != 1 || !maps.Equal(pushed[0], w) {
			t.Fatalf("%s: pushed %+v, want %+v once", when, pushed, w)
		}
	}
	first := map[string]edge.ProtectionSwitches{
		"bab/shop": {RecordOnly: true, BlockProbes: true},
		"bab/blog": {RecordOnly: true},
		"bdk/cart": {BlockProbes: true},
	}
	want("first pass", first)

	// The reads fail while both apps change: nothing moves until they succeed.
	fs.failing(telemetry.AppKey("bab", "shop"), telemetry.AppKey("bdk", "cart"))
	set("bab", "shop", &telemetry.Protection{Probes: telemetry.ProbesBlock})
	set("bdk", "cart", nil)
	want("reads failing", first)
	fs.failing()
	want("reads back", map[string]edge.ProtectionSwitches{
		"bab/shop": {BlockProbes: true},
		"bab/blog": {RecordOnly: true},
	})

	// The owner's exceptions go with the switch, and only while it is on.
	excepted := &telemetry.Protection{}
	excepted.SetProbesExcept("/wordpress")
	set("bab", "blog", excepted)
	set("bab", "shop", nil)
	want("exceptions, not blocking", map[string]edge.ProtectionSwitches{})
	excepted.SetProbes(true)
	set("bab", "blog", excepted)
	want("exceptions, blocking", map[string]edge.ProtectionSwitches{
		"bab/blog": {BlockProbes: true, ProbesExcept: "/wordpress"},
	})
}
