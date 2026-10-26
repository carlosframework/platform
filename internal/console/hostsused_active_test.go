package console

// Enforcement once the history is active (nearest-region never-reuse plan,
// Task 7; spec §2-§4): recovery publishes only marked allocations, two
// creates of one new hostname end with one publication, the nearest-region
// switch needs active, and a create on a target complete did not examine,
// or on a closed fleet, is refused (S4).

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// recordedTargets fills an active state's recorded targets, when the test
// gave none, from the roster as it is now: what activation would have
// recorded had it run at this point.
func recordedTargets(srv *Server, st provision.HostsState) provision.HostsState {
	if st.Mode != provision.HostsModeActive || st.RegionTargets != nil || st.FleetTargets != nil || srv.cfg.Releases == nil {
		return st
	}
	r, err := HostsActivation{Releases: srv.cfg.Releases, Registry: srv.cfg.Registry}.Roster(context.Background())
	if err != nil {
		return st
	}
	st.FleetTargets, st.RegionTargets = r.Fleets, []string{}
	for _, ts := range r.Regions {
		st.RegionTargets = append(st.RegionTargets, ts...)
	}
	return st
}

// forceHostsState writes st and has srv read it, as a console start would.
// An active state with no recorded targets records the roster as it is now
// (recordedTargets).
func forceHostsState(t *testing.T, srv *Server, st provision.HostsState) {
	t.Helper()
	ctx := context.Background()
	st = recordedTargets(srv, st)
	_, etag, err := provision.ReadHostsState(ctx, srv.cfg.Releases)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.WriteHostsState(ctx, srv.cfg.Releases, st, etag); err != nil {
		t.Fatal(err)
	}
	srv.hosts.reset()
	if got, err := srv.hostsMode(ctx); err != nil || got != st.Mode {
		t.Fatalf("mode = %q %v, want %q", got, err, st.Mode)
	}
	// As if the start-up check had passed (its own tests are in
	// hostsused_tripwire_test.go).
	srv.hosts.mu.Lock()
	srv.hosts.verified = true
	srv.hosts.mu.Unlock()
}

func dropMark(t *testing.T, st release.Store, host string) {
	t.Helper()
	if err := st.Delete(context.Background(), provision.HostsUsedKey(host)); err != nil {
		t.Fatal(err)
	}
}

// TestRecoveryRefusesUnmarkedPublication: once active, recovery publishes
// an allocation's record only when its hostname is marked. An allocation
// begun by a console from before the history (no mark) is left pending,
// and the history is invalidated. Both replay branches: the record absent,
// and a stale body under the key.
func TestRecoveryRefusesUnmarkedPublication(t *testing.T) {
	for _, step := range []string{"record", "stale"} {
		t.Run(step, func(t *testing.T) {
			l := newLtOn(t)
			if step == "stale" {
				retiredSlot(t, l.fx.rel, ltOne)
				legacyBody(t, l.fx.rel, ltApp, ltOne, "edge")
			}
			a := l.pendingCreate(t, ltOne, step)
			dropMark(t, l.fx.rel, ltOne) // as an older console's allocation would be
			forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
			recoverOn(t, l.fx.srv)
			oneAlloc(t, l.fx.st, ltOne, lifetimePending)
			if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
				if rec := decodeRec(t, raw); int64(rec.Incarnation) == a.Incarnation {
					t.Fatalf("the unmarked allocation published: %s", raw)
				}
			}
			st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel)
			if err != nil || st.Mode != provision.HostsModeInvalidated {
				t.Fatalf("state = %+v %v, want invalidated", st, err)
			}
			// Marked again (by a re-inventory), recovery publishes it.
			if _, err := provision.MarkHostUsed(context.Background(), l.fx.rel, provision.HostUse{Host: ltOne, Source: "test"}); err != nil {
				t.Fatal(err)
			}
			forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
			recoverOn(t, l.fx.srv)
			oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
		})
	}
}

// TestRecoveryMarksBeforeActivation: before the history is active, a
// replayed allocation marks its hostname create-only and publishes.
func TestRecoveryMarksBeforeActivation(t *testing.T) {
	l := newLtOn(t)
	l.pendingCreate(t, ltOne, "record")
	dropMark(t, l.fx.rel, ltOne)
	recoverOn(t, l.fx.srv)
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	if !marked(t, l.fx.rel, ltOne) {
		t.Fatal("recovery published without marking")
	}
}

// TestConcurrentCreatesOneWins: two apps create one new hostname at once,
// both past every other check: exactly one publishes, the other is refused.
func TestConcurrentCreatesOneWins(t *testing.T) {
	lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
		fx, member, domain := canaryDoorFixture(t, "code-race", "bar")
		bucket := wrapBucket(fx)
		on(t, markCase{fx: fx, bucket: bucket})
		forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
		host := "shared." + domain
		// The first create to reach its mark waits there (up to a second)
		// for the second: with lifetimes on the hostname lock serialises
		// them, and the barrier gives up.
		arrived := make(chan struct{}, 2)
		var n atomic.Int32
		bucket.setHook(func(op, key string) error {
			if op == "put" && key == provision.HostsUsedKey(host) {
				arrived <- struct{}{}
				if n.Add(1) == 1 {
					select {
					case <-time.After(time.Second):
					case <-waitSecond(arrived):
					}
				}
			}
			return nil
		})
		var wg sync.WaitGroup
		codes := make([]int, 2)
		for i, app := range []string{"titogo", "bar"} {
			wg.Add(1)
			go func(i int, app string) {
				defer wg.Done()
				codes[i], _, _ = rawReq(t, http.MethodPost, instancesURL(fx, "bab", app), member, `{"host":"`+host+`"}`)
			}(i, app)
		}
		wg.Wait()
		bucket.setHook(nil)
		published := 0
		for _, app := range []string{"titogo", "bar"} {
			if _, err := provision.GetRecord(context.Background(), fx.rel, "bab", app, host); err == nil {
				published++
			}
		}
		created := 0
		for _, c := range codes {
			if c == http.StatusCreated {
				created++
			}
		}
		if published != 1 || created != 1 {
			t.Fatalf("codes %v, %d published; want one created and one refused", codes, published)
		}
	})
}

// waitSecond is a channel that closes when a second arrival is queued.
func waitSecond(arrived chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for len(arrived) < 2 {
			time.Sleep(5 * time.Millisecond)
		}
		close(done)
	}()
	return done
}

// TestAppRegionsNeedActive: the nearest-region switch has no effect until
// the history is active.
func TestAppRegionsNeedActive(t *testing.T) {
	fx, _, _ := fillFixture(t, "uk")
	fx.srv.cfg.AppRegions = true
	for _, c := range []struct {
		mode string
		want bool
	}{
		{provision.HostsModeIncomplete, false},
		{provision.HostsModeInvalidated, false},
		{provision.HostsModeActive, true},
	} {
		forceHostsState(t, fx.srv, provision.HostsState{Mode: c.mode})
		if got := fx.srv.appRegionsOn(); got != c.want {
			t.Errorf("appRegionsOn in %s = %v, want %v", c.mode, got, c.want)
		}
	}
}

// TestStoredNonHomeRegionBeforeComplete: before the history is active an
// app with a stored non-home region creates there as today.
func TestStoredNonHomeRegionBeforeComplete(t *testing.T) {
	fx, token, u := fillFixture(t, "uk")
	fx.srv.cfg.AppRegions = true
	if rec := mustCreate(t, u, token, `{"host":"a.go.tito.io"}`); rec.Region != "uk" || rec.RegionFrom != "app" {
		t.Fatalf("create = %+v, want the stored region", rec)
	}
}

// TestNearestRegionAfterComplete: once active, with uk examined, the
// stored region is used and the picker offers uk.
func TestNearestRegionAfterComplete(t *testing.T) {
	fx, token, u := fillFixture(t, "uk")
	fx.srv.cfg.AppRegions = true
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"}})
	if rec := mustCreate(t, u, token, `{"host":"a.go.tito.io"}`); rec.Region != "uk" {
		t.Fatalf("create = %+v, want uk", rec)
	}
	snap, err := fx.srv.liveEdges(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCandidate(fx.srv.regionCands(snap), "uk"); !ok || !c.Eligible {
		t.Fatalf("uk candidate = %+v %v, want eligible", c, ok)
	}
}

// TestUnexaminedTargetRefused: once active, a region complete did not
// examine takes no data-kind create (S4), and the automatic choices skip it.
func TestUnexaminedTargetRefused(t *testing.T) {
	fx, token, u := fillFixture(t, "ie")
	fx.srv.cfg.AppRegions = true
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie"}})
	code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"b.go.tito.io","region":"uk"}`)
	if code != http.StatusConflict || ltErr(out) != msgHostsTargetUnexamined(fx.srv.placeOf("uk", fx.srv.candsOrHome(context.Background()))) {
		t.Fatalf("create in an unexamined region = %d %s, want 409 S4", code, out)
	}
	// Exempt kinds are not refused.
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"c.go.tito.io","region":"uk","kind":"static"}`); code != http.StatusCreated {
		t.Fatalf("static create in an unexamined region = %d %s, want 201", code, out)
	}
	snap, err := fx.srv.liveEdges(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCandidate(fx.srv.regionCands(snap), "uk"); !ok || c.Eligible {
		t.Fatalf("uk candidate = %+v %v, want it skipped", c, ok)
	}
	// The home is always examined.
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"d.go.tito.io"}`); code != http.StatusCreated {
		t.Fatalf("create at home = %d %s, want 201", code, out)
	}
}

// TestClosedFleetRefused: a closed fleet takes no data-kind create, and no
// app is created placed on it (S4).
func TestClosedFleetRefused(t *testing.T) {
	fx, token := instanceFixture(t, "code-closed-fleet")
	reg := openTestReg(t, fx)
	if _, err := reg.CreateFleet(registry.Fleet{Name: "fx", Account: "bab", Bucket: "fx-data"}); err != nil {
		t.Fatal(err)
	}
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Closed: []string{"fleet:fx"}, Examined: []string{"fleet:fx"}})
	status, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/bab/new", token, `{"name":"placed","place":"fleet/fx"}`)
	if status != http.StatusConflict || ltErr(out) != msgHostsTargetUnexamined("fleet fx") {
		t.Fatalf("app create on a closed fleet = %d %s, want 409 S4", status, out)
	}
	if ref := fx.srv.hostsTargetRefusal(context.Background(), "fleet/fx"); ref == nil || ref.Msg != msgHostsTargetUnexamined("fleet fx") {
		t.Fatalf("a data-kind create on a closed fleet = %+v, want S4", ref)
	}
	// Not examined at all: the same refusal.
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	if ref := fx.srv.hostsTargetRefusal(context.Background(), "fleet/fx"); ref == nil {
		t.Fatal("a data-kind create on an unexamined fleet was admitted")
	}
	// Before the history is active, nothing is refused.
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeIncomplete, Closed: []string{"fleet:fx"}})
	if ref := fx.srv.hostsTargetRefusal(context.Background(), "fleet/fx"); ref != nil {
		t.Fatalf("incomplete refused: %+v", ref)
	}
}

// historyActive holds an active hostname history in srv's process, with
// every region the region fixtures use examined: app regions switch on only
// once the history is active (nearest-region never-reuse, Task 7).
func historyActive(srv *Server) {
	st := recordedTargets(srv, provision.HostsState{Mode: provision.HostsModeActive,
		Examined: []string{"region:ie", "region:uk", "region:au", "region:us", "region:jp", "region:de", "region:ca"}})
	srv.hosts.mu.Lock()
	defer srv.hosts.mu.Unlock()
	srv.hosts.state = st
	srv.hosts.verified = true
}

// TestFailedInvalidationStillRefuses (Astra Task 7 r1, P1): a breach found
// while the invalidated mode cannot be written still refuses data-kind
// creates in this process, and the mode is written once the store answers.
func TestFailedInvalidationStillRefuses(t *testing.T) {
	old := hostsInvalidateRetry
	hostsInvalidateRetry = 10 * time.Millisecond
	t.Cleanup(func() { hostsInvalidateRetry = old })
	l := newLtOn(t)
	l.pendingCreate(t, ltOne, "record")
	dropMark(t, l.fx.rel, ltOne)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	l.bucket.setHook(failNth("put", provision.HostsModeKey, 1, true))
	recoverOn(t, l.fx.srv)
	if code, out := l.create(t, "after.shop.example.com"); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
		t.Fatalf("create after a breach whose write failed = %d %s, want 503 S5", code, out)
	}
	if st, _, _ := provision.ReadHostsState(context.Background(), l.fx.rel); st.Mode != provision.HostsModeActive {
		t.Fatalf("fixture: the store already says %s", st.Mode)
	}
	l.bucket.setHook(nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel)
		if err == nil && st.Mode == provision.HostsModeInvalidated {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the invalidation was never written: %+v %v", st, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code, out := l.create(t, "later.shop.example.com"); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
		t.Fatalf("create once written = %d %s, want 503 S5", code, out)
	}
}

// TestUnexaminedTargetRefusedAtEveryDoor (Astra Task 7 r1, P2): S4 through
// the real doors, lifetimes off and on, with nothing published.
func TestUnexaminedTargetRefusedAtEveryDoor(t *testing.T) {
	for _, d := range markDoors {
		if d.name != "region" && d.name != "sidecar" {
			// The others create at home, which is always examined. A stored
			// app region that is unexamined fails the app-region
			// eligibility first (an ineligible candidate), as the brief says.
			continue
		}
		t.Run(d.name, func(t *testing.T) {
			lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
				c := d.build(t)
				on(t, c)
				forceHostsState(t, c.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
				code, out := c.create(t)
				if code != http.StatusConflict || !strings.HasPrefix(ltErr(out), "New instances can't be created on ") {
					t.Fatalf("create on an unexamined region = %d %s, want 409 S4", code, out)
				}
				if recordPresent(t, c, c.recordKey) || markOf(t, c) != nil {
					t.Fatal("the refused create wrote something")
				}
			})
		})
	}
	t.Run("closed fleet", func(t *testing.T) {
		lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
			fx, token := placeFixture(t, "code-s4-fleet")
			on(t, markCase{fx: fx})
			m := titoManifest()
			m.Pool, m.Regions = "", nil
			enableInstances(t, fx, "titogo", m)
			if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/place", map[string]string{"target": "fleet/pi"}, token); status != http.StatusOK {
				t.Fatalf("place = %d %v", status, out)
			}
			forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"fleet:pi"}, Closed: []string{"fleet:pi"}})
			code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "titogo"), token, `{"host":"fl.go.tito.io"}`)
			if code != http.StatusConflict || ltErr(out) != msgHostsTargetUnexamined("fleet pi") {
				t.Fatalf("create on a closed fleet = %d %s, want 409 S4", code, out)
			}
		})
	})
}

// TestAutomaticRegionNeedsTheHistory (Astra Task 7 r1, P2): a new app's
// automatic region stays home until the history is active, and then picks
// only an examined region.
func TestAutomaticRegionNeedsTheHistory(t *testing.T) {
	fx, token := regionFixture(t)
	for _, c := range []struct {
		name string
		st   provision.HostsState
		want string
	}{
		{"before", provision.HostsState{Mode: provision.HostsModeIncomplete}, "ie"},
		{"after", provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"}}, "uk"},
		{"unexamined", provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie"}}, "ie"},
	} {
		forceHostsState(t, fx.srv, c.st)
		status, res := postJSON(t, newAppURL(fx), map[string]string{"name": "app-" + c.name, "timezone": "Europe/London"}, token)
		if status != http.StatusOK || res["region"] != c.want {
			t.Fatalf("%s: create = %d %v, want region %s", c.name, status, res, c.want)
		}
	}
}
