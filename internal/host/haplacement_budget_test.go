package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/release"
)

func (f *coldPlacementProcesses) marker(ref string) {
	f.t.Helper()
	raw, err := hafresh.MarkerBody(1, hafresh.Marker{V: 1, Box: ref, IID: "i-" + ref, Clean: true})
	if err != nil {
		f.t.Fatal(err)
	}
	f.fixture.PutLock("instances/"+coldPlacementHost, raw)
}
func (f *coldPlacementProcesses) held(ref string) {
	f.t.Helper()
	raw, err := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: ref, IID: "i-" + ref}, 123, true), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		f.t.Fatal(err)
	}
	f.fixture.PutLock("instances/"+coldPlacementHost, raw)
}
func coldBudget(t *testing.T, b *coldPlacementProcess, g, p, l int64) {
	t.Helper()
	if b.reads() != g || b.putCount.Load() != p || b.listCount.Load() != l {
		t.Fatalf("G/P/L=%d/%d/%d, want %d/%d/%d", b.reads(), b.putCount.Load(), b.listCount.Load(), g, p, l)
	}
}
func testColdPlacementBudgetRows(t *testing.T) {
	t.Run("waking-zero", testColdPlacementWakingBudget)
	t.Run("legacy-zero", func(t *testing.T) {
		f := newColdPlacementProcesses(t)
		a := f.box("leo")
		a.call(coldCommand{Op: "forward", Legacy: true, Snapshot: f.snapshot("leo", "sophie")})
		coldBudget(t, a, 0, 0, 0)
	})
	for _, row := range []string{"local-marker", "forwarded-marker", "cached-marker", "absent-prefix", "no-snapshot", "local-denied", "probe-error", "probe-malformed", "acquire-error", "cas-one-conflict", "cas-three-conflicts", "leftover-prefix"} {
		t.Run(row, func(t *testing.T) {
			f := newColdPlacementProcesses(t)
			a, b := f.box("leo"), f.box("sophie")
			s := f.snapshot("leo", "sophie")
			if row != "absent-prefix" && row != "leftover-prefix" {
				f.marker("sophie")
			}
			switch row {
			case "local-marker":
				s.Serving[0].MemFreeMiB = 900
				f.marker("leo")
			case "no-snapshot":
				s.Usable = false
			case "local-denied":
				s.LocalDenied = true
				s.Serving = nil
			case "probe-error":
				f.fixture.FailNext("GET", 400)
			case "probe-malformed":
				f.fixture.PutLock("instances/"+coldPlacementHost, []byte(`{"generation":1}`))
			case "leftover-prefix":
				f.fixture.PutObject("instances/"+coldPlacementHost+"/unowned", []byte("data"))
			}
			d := a.call(coldCommand{Op: "forward", Snapshot: s}).Decision
			if row == "local-denied" {
				if !d.Unavailable {
					t.Fatal("non-serving ingress not refused", d)
				}
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 0, 0, 0)
				return
			}
			target := b
			if row == "local-marker" || row == "no-snapshot" || row == "probe-error" || row == "probe-malformed" {
				target = a
				if d.Ref != "" {
					t.Fatal("expected Base/local", d)
				}
			} else if d.Ref != "sophie" {
				t.Fatal("expected peer", d)
			}
			if row == "cached-marker" {
				a.call(coldCommand{Op: "forward", Snapshot: s})
				coldBudget(t, a, 1, 0, 0)
			}
			switch row {
			case "acquire-error":
				f.fixture.FailNext("GET", 400)
			case "cas-one-conflict":
				f.fixture.FailNext("PUT", 412)
			case "cas-three-conflicts":
				for i := 1; i <= 3; i++ {
					f.fixture.FailNth("PUT", i, 412)
				}
			}
			answer := target.call(coldCommand{Op: "acquire"})
			refuse := row == "probe-malformed" || row == "acquire-error" || row == "cas-three-conflicts" || row == "leftover-prefix"
			if (answer.Error != "") != refuse {
				t.Fatalf("acquire=%+v row=%s", answer, row)
			}
			if !refuse && !answer.HA {
				t.Fatal("acquire used legacy lease")
			}
			switch row {
			case "local-marker", "no-snapshot", "probe-error":
				coldBudget(t, a, 2, 1, 0)
				coldBudget(t, b, 0, 0, 0)
			case "probe-malformed":
				coldBudget(t, a, 2, 0, 0)
				coldBudget(t, b, 0, 0, 0)
			case "absent-prefix":
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 1, 1, 1)
			case "leftover-prefix":
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 1, 0, 1)
			case "acquire-error":
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 1, 0, 0)
			case "cas-one-conflict":
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 2, 2, 0)
			case "cas-three-conflicts":
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 3, 3, 0)
			default:
				coldBudget(t, a, 1, 0, 0)
				coldBudget(t, b, 1, 1, 0)
			}
		})
	}
	t.Run("true-holder-positive-and-suspect", func(t *testing.T) {
		f := newColdPlacementProcesses(t)
		f.held("sophie")
		a := f.box("leo")
		s := f.snapshot("leo", "sophie")
		d := a.call(coldCommand{Op: "forward", Snapshot: s}).Decision
		if d.Kind != edge.Holder || d.Ref != "sophie" {
			t.Fatal(d)
		}
		a.call(coldCommand{Op: "forward", Snapshot: s})
		coldBudget(t, a, 1, 0, 0)
		a.call(coldCommand{Op: "note", Result: edge.ForwardResult{Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen, Kind: d.Kind, Outcome: edge.ForwardUnreachable}})
		d = a.call(coldCommand{Op: "forward", Snapshot: s}).Decision
		if !d.Refuse {
			t.Fatal("true holder suspect did not refuse", d)
		}
		// N-HA15: an unreachable cached holder costs one bounded re-read per
		// suspect window; a still-held lock keeps refusing with no further read.
		coldBudget(t, a, 2, 0, 0)
		if d = a.call(coldCommand{Op: "forward", Snapshot: s}).Decision; !d.Refuse {
			t.Fatal("true holder suspect stopped refusing", d)
		}
		coldBudget(t, a, 2, 0, 0)
	})
	t.Run("recovery-suspect-keeps-negative", func(t *testing.T) {
		f := newColdPlacementProcesses(t)
		f.expiredOwner("sophie", "i-sophie")
		a := f.box("leo")
		s := f.snapshot("leo", "sophie")
		d := a.call(coldCommand{Op: "forward", Snapshot: s}).Decision
		if d.Kind != edge.Recovery || d.Ref != "sophie" {
			t.Fatal(d)
		}
		a.call(coldCommand{Op: "note", Result: edge.ForwardResult{Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen, Kind: d.Kind, Outcome: edge.ForwardUnreachable}})
		d = a.call(coldCommand{Op: "forward", Snapshot: s}).Decision
		if d.Ref != "" || d.Refuse || d.Unavailable {
			t.Fatal("failed Recovery stranded Base", d)
		}
		if a.call(coldCommand{Op: "acquire"}).Error == "" {
			t.Fatal("unconfirmed takeover")
		}
		coldBudget(t, a, 2, 0, 0)
	})
	t.Run("expiry-equality-and-missing-proof", testColdPlacementExpiryEquality)
	t.Run("publication-and-awake-projection", testColdPlacementPublicationBudget)
	t.Run("publication-S3-index-and-retries", testColdPlacementPublicationS3Budget)
	t.Run("full-fold-and-projection", testColdPlacementFoldBudget)
}

type coldBudgetStore struct {
	release.Store
	g, p, l, d int
}

func (s *coldBudgetStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	s.g++
	return s.Store.Get(ctx, k)
}
func (s *coldBudgetStore) Put(ctx context.Context, k string, b []byte, m string) (string, error) {
	s.p++
	return s.Store.Put(ctx, k, b, m)
}
func (s *coldBudgetStore) List(ctx context.Context, k string) ([]string, error) {
	s.l++
	return s.Store.List(ctx, k)
}
func (s *coldBudgetStore) Delete(ctx context.Context, k string) error {
	s.d++
	return s.Store.Delete(ctx, k)
}
func testColdPlacementPublicationBudget(t *testing.T) {
	reg, _, svc, _ := wakeFixture(t, coldPlacementHost, time.Hour, nil)
	armHAPlacementWitness(svc, func(context.Context, string, string, string) error { return nil })
	t.Cleanup(func() { setHAAwakeApps(nil) })
	base := release.NewDirStore(t.TempDir())
	base.EnableChangeIndex()
	store := &coldBudgetStore{Store: base}
	ident := edgesFile{Box: "leo", Capabilities: []string{capRegionHA1}, Headroom: headroomFor([]string{capRegionHA1}, t.TempDir(), reg)}
	var last []byte
	if err := edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true); err != nil {
		t.Fatal(err)
	}
	store.g, store.p, store.l, store.d = 0, 0, 0, 0
	_ = svc.AwakeApps()
	_ = headroomFor([]string{capRegionHA1}, t.TempDir(), reg)
	// A changing apps map alone is outside the two-second write gate.
	ident.Headroom.Apps = map[string]int{"bab/shop": 17}
	if err := edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, false); err != nil {
		t.Fatal(err)
	}
	if store.g+store.p+store.l+store.d != 0 {
		t.Fatalf("no-op/projection calls: %+v", store)
	}
	if err := edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true); err != nil {
		t.Fatal(err)
	}
	// DirStore's index calls happen inside Put; these two calls are counted
	// by the separate S3 transport test below, never called zero.
	if store.g != 1 || store.p != 1 || store.l != 0 || store.d != 0 {
		t.Fatalf("timed replacement wrapper calls: %+v", store)
	}
}

func testColdPlacementPublicationS3Budget(t *testing.T) {
	for _, row := range []string{"normal", "max-retries", "failed-replacement"} {
		t.Run(row, func(t *testing.T) {
			fixture := locktest.NewLockFixture(t)
			store, err := release.NewDeploymentS3StoreIn(t.Context(), fixture.Bucket, "eu-west-1")
			if err != nil {
				t.Fatal(err)
			}
			reg := edgesTestRegistry(t)
			seedRoute(t, reg, coldPlacementHost)
			ident := edgesFile{Box: "leo", Capabilities: []string{capRegionHA1}, Headroom: &edgeHeadroom{MemFreeMiB: 100}}
			var last []byte
			if err := edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true); err != nil {
				t.Fatal(err)
			}
			begin := len(fixture.Requests())
			if row != "normal" {
				n := 2
				if row == "failed-replacement" {
					n = 3
				}
				for i := 0; i < n; i++ {
					fixture.FailNextMatching("PUT", 412, func(key string, _ []byte) bool { return key == edgesFileKey("leo") })
				}
			}
			if row == "max-retries" {
				for i := 0; i < 3; i++ {
					fixture.FailNextMatching("PUT", 412, func(key string, _ []byte) bool { return key == release.ChangeIndexKey })
				}
			}
			err = edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true)
			if (err != nil) != (row == "failed-replacement") {
				t.Fatalf("%s: %v", row, err)
			}
			g, p, l, d := 0, 0, 0, 0
			for _, r := range fixture.Requests()[begin:] {
				switch {
				case strings.HasPrefix(r, "GET "):
					g++
				case strings.HasPrefix(r, "PUT "):
					p++
				case strings.HasPrefix(r, "LIST "):
					l++
				case strings.HasPrefix(r, "DELETE "):
					d++
				}
			}
			want := 2
			if row == "max-retries" {
				want = 7
			}
			if row == "failed-replacement" {
				want = 3
			}
			if g != want || p != want || l != 0 || d != 0 {
				t.Fatalf("%s G/P/L/D=%d/%d/%d/%d, want %d/%d/0/0", row, g, p, l, d, want, want)
			}
		})
	}
}

func testColdPlacementWakingBudget(t *testing.T) {
	f := newColdPlacementProcesses(t)
	f.marker("leo")
	a := f.box("leo")
	paused := &coldGetPause{began: make(chan struct{}), release: make(chan struct{})}
	a.pause.Store(paused)
	t.Cleanup(func() { paused.once.Do(func() { close(paused.release) }) })
	if answer := a.call(coldCommand{Op: "begin"}); answer.Error != "" {
		t.Fatal(answer.Error)
	}
	select {
	case <-paused.began:
	case <-time.After(3 * time.Second):
		t.Fatal("real Service never entered acquire")
	}
	before := a.reads()
	decision := a.call(coldCommand{Op: "forward", Snapshot: f.snapshot("leo", "sophie")}).Decision
	if decision.Ref != "" || decision.Refuse || decision.Unavailable || a.reads() != before {
		t.Fatalf("waking request re-probed: %+v, GET %d->%d", decision, before, a.reads())
	}
	paused.once.Do(func() { close(paused.release) })
	if answer := a.call(coldCommand{Op: "wait-wake"}); answer.Status != 503 {
		t.Fatalf("injected acquire failure: %+v", answer)
	}
	coldBudget(t, a, 1, 0, 0)
}

func testColdPlacementExpiryEquality(t *testing.T) {
	now := time.Now()
	self := hafresh.Self{Ref: "leo", IID: "i-leo", Account: "111122223333", Region: "eu-west-1"}
	view := hafresh.View{Lock: hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(self, 123, true), ExpiresAt: now}}
	if d := hafresh.DecideAcquire(view, self, now, 15*time.Minute, hafresh.Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { t.Error("equality requested proof"); return true, nil }}); d.Action != hafresh.ActHeld {
		t.Fatal("equality was not held", d)
	}
	if d := hafresh.DecideAcquire(view, self, now.Add(time.Nanosecond), 15*time.Minute, hafresh.Proofs{LocalEligible: func() bool { return true }}); d.Action != hafresh.ActRefuse {
		t.Fatal("missing proof did not refuse", d)
	}
}
