package edge

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestDepartureAgeOnSkippedFold(t *testing.T) {
	s := newChangeIndexStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	raw := []byte(`{"v":1,"box":"peer","region":"eu-west-1","placement":"","data_bucket":"data","secrets_key_fp":"fp","generation":"` + now.Format(time.RFC3339) + `","hosts":{}}`)
	etag, err := s.Put(context.Background(), "control/edges/peer.json", raw, "")
	if err != nil {
		t.Fatal(err)
	}
	m := newHomeMap(s, "self")
	watch := release.NewChangeWatch(s)
	m.watch = func() *release.ChangeWatch { return watch }
	calls := 0
	clock := now
	m.now = func() time.Time { return clock }
	ageCrossings := 0
	m.departureTick = func(ctx context.Context, v DepartureView) {
		calls++
		if len(v.Peers) == 1 && clock.Sub(v.Peers[0].PublishedAt) > 15*time.Minute {
			ageCrossings++
		}
		if len(v.Peers) != 1 || v.Peers[0].EdgesETag != etag || !v.Peers[0].PublishedAt.Equal(now) {
			t.Fatalf("observation %+v", v)
		}
	}
	_ = m.poll(context.Background())
	// The callback runs on the real poll even when its hosts refresh is skipped.
	s.reset()
	m.lastHosts = now
	m.hostsAge = time.Hour
	clock = now.Add(14 * time.Minute)
	_ = m.poll(context.Background())
	clock = now.Add(16 * time.Minute)
	_ = m.poll(context.Background())
	if got := s.count("Get", edgesPrefix) + s.count("List", edgesPrefix); got != 0 {
		t.Fatalf("skipped fold membership reads %d", got)
	}
	if ageCrossings != 1 {
		t.Fatalf("age crossing callbacks %d", ageCrossings)
	}
	if calls != 3 {
		t.Fatalf("callbacks %d", calls)
	}
}
func TestDepartureHomeScopeAndPools(t *testing.T) {
	for _, placement := range []string{"", `,"placement":""`, `,"placement":null`} {
		raw := []byte(`{"v":1,"box":"hapair-a1","region":"eu-west-1","data_bucket":"data","secrets_key_fp":"fp","generation":"2026-11-03T10:00:00Z","hosts":{}` + placement + `}`)
		f, err := parseEdgesFile("control/edges/hapair-a1.json", raw)
		if err != nil {
			t.Fatal(err)
		}
		f.etag = "exact"
		m := newHomeMap(nil, "hapair-a1")
		m.snap = &homeSnapshot{files: map[string]edgesFileView{"control/edges/hapair-a1.json": f}, read: true}
		v := m.departureView()
		if v.Self.PlacementNull != (placement == `,"placement":null`) || v.Self.Box.Scope.Placement != "" {
			b, _ := json.Marshal(v)
			t.Fatalf("scope %s", b)
		}
	}
}
