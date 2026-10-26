package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type stubTenancies struct {
	next []map[string]activator.Tenancy
}

// Tenancies answers its queued views in turn, the last one forever.
func (s *stubTenancies) Tenancies() map[string]activator.Tenancy {
	v := s.next[0]
	if len(s.next) > 1 {
		s.next = s.next[1:]
	}
	return v
}

// TestMetricsOwnersTagsWhatTheBoxVouches is the box half end to end: a
// real registry, the activator's view, the sampler's tick and flush, and
// the chunk the console reads. A unit is tagged only when the activator's
// entry and the registry row name one tenant across the whole read.
func TestMetricsOwnersTagsWhatTheBoxVouches(t *testing.T) {
	const own, prev, moved, gone = "own.example.com", "prev.example.com", "moved.example.com", "gone.example.com"
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, rt := range []registry.Route{
		{Host: own, Kind: "instance", Account: "bdn", App: "shop", Provisioned: true},
		// The successor's row, while the predecessor's entry still stops.
		{Host: prev, Kind: "instance", Account: "bdn", App: "shop", Provisioned: true},
		{Host: moved, Kind: "instance", Account: "bdn", App: "shop", Provisioned: true},
		{Host: gone, Kind: "instance", Account: "bdn", App: "shop", Provisioned: true},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	view := func(movedEntry uint64) map[string]activator.Tenancy {
		return map[string]activator.Tenancy{
			own:   {Account: "bdn", App: "shop", Entry: 1},
			prev:  {Account: "rival", App: "shop", Entry: 2},
			moved: {Account: "bdn", App: "shop", Entry: movedEntry},
			gone:  {Account: "bdn", App: "shop", Entry: 4},
		}
	}
	// moved gets a new entry between the two reads (a stop and a wake
	// during the cgroup read); gone is a leftover from a previous agent.
	src := &stubTenancies{next: []map[string]activator.Tenancy{view(3), view(5)}}
	owners := func() map[string]metrics.Vouch {
		return metricsOwners(reg, src, func(h string) bool { return h == gone })
	}

	f := 0.4
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	sm := &sampler{}
	sm.tick(sampleProbes{
		procStat: func() *metrics.CPUCounters { return nil },
		loadavg:  func() (*float64, *float64, *float64) { return nil, nil, nil },
		memFrac:  func() *float64 { return &f },
		diskFrac: func() *float64 { return &f },
		units: func() map[string]unitRaw {
			out := map[string]unitRaw{}
			for _, h := range []string{own, prev, moved, gone} {
				out["carlos-exec@"+h] = unitRaw{}
			}
			// A unit-backed tenant is never vouched, whatever the activator says.
			out["carlos-app@"+own+".service"] = unitRaw{}
			return out
		},
		owners: owners,
		now:    func() time.Time { return at },
	})
	store := release.NewDirStore(t.TempDir())
	if err := metricsFlush(context.Background(), store, "box-b", sm, at); err != nil {
		t.Fatal(err)
	}
	body, _, err := store.Get(context.Background(), metrics.RawKey("box-b", metrics.HourOf(at)))
	if err != nil {
		t.Fatal(err)
	}
	var chunk metrics.RawChunk
	if err := json.Unmarshal(body, &chunk); err != nil || len(chunk.Samples) != 1 {
		t.Fatalf("chunk = %s (%v)", body, err)
	}
	units := chunk.Samples[0].Units
	if o := units["carlos-exec@"+own].Owner; o == nil || *o != (metrics.Owner{Account: "bdn", App: "shop"}) {
		t.Fatalf("own unit owner = %+v", o)
	}
	for _, u := range []string{"carlos-exec@" + prev, "carlos-exec@" + moved, "carlos-exec@" + gone, "carlos-app@" + own + ".service"} {
		if o := units[u].Owner; o != nil {
			t.Errorf("%s tagged %+v, want untagged", u, o)
		}
	}
}

// TestMetricsOwnersWithoutAnActivator: a box with no activator vouches
// nothing.
func TestMetricsOwnersWithoutAnActivator(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if got := metricsOwners(reg, nil, nil); len(got) != 0 {
		t.Fatalf("vouched %+v with no activator", got)
	}
}

// TestSamplerDeltaNeedsBothTicksVouched is Astra's round 1 finding on the
// note: tick N reads tenant A's counter, A stops, B starts in the same
// cgroup with a larger counter, and both reads at tick N+1 agree on B. The
// CPU fraction at N+1 is a delta from A's counter, so it is not B's: the
// reading stays untagged. The tick after that is B's on both ends.
func TestSamplerDeltaNeedsBothTicksVouched(t *testing.T) {
	const unit = "carlos-exec@own.example.com"
	a := map[string]metrics.Vouch{unit: {Owner: metrics.Owner{Account: "rival", App: "shop"}, Entry: 1}}
	b := map[string]metrics.Vouch{unit: {Owner: metrics.Owner{Account: "bdn", App: "shop"}, Entry: 2}}
	f := 0.4
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	sm := &sampler{}
	tick := func(usec int64, owners map[string]metrics.Vouch, now time.Time) metrics.UnitSample {
		sm.tick(sampleProbes{
			procStat: func() *metrics.CPUCounters { return nil },
			loadavg:  func() (*float64, *float64, *float64) { return nil, nil, nil },
			memFrac:  func() *float64 { return &f },
			diskFrac: func() *float64 { return &f },
			units:    func() map[string]unitRaw { return map[string]unitRaw{unit: {cpuUsec: &usec}} },
			owners:   func() map[string]metrics.Vouch { return owners },
			now:      func() time.Time { return now },
		})
		return sm.buf[len(sm.buf)-1].Units[unit]
	}
	if u := tick(5_000_000, a, at); u.Owner == nil || u.Owner.Account != "rival" {
		t.Fatalf("tick N = %+v, want A's", u.Owner)
	}
	if u := tick(20_000_000, b, at.Add(time.Minute)); u.Owner != nil || u.CPUFrac == nil {
		t.Fatalf("tick N+1 = owner %+v cpu %v: a delta from A's counter was tagged as B's", u.Owner, u.CPUFrac)
	}
	if u := tick(23_000_000, b, at.Add(2*time.Minute)); u.Owner == nil || u.Owner.Account != "bdn" {
		t.Fatalf("tick N+2 = %+v, want B's", u.Owner)
	}
}
