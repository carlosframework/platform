package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

func claimGateEdge(t *testing.T, s *Server, edit func(map[string]any)) {
	t.Helper()
	key := "control/edges/box-a.json"
	raw, tag, err := s.cfg.Releases.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	edit(f)
	raw, err = json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.cfg.Releases.Put(t.Context(), key, raw, tag); err != nil {
		t.Fatal(err)
	}
}

func claimGateBox(t *testing.T, s *Server, edit func(*status.Box)) {
	t.Helper()
	boxes, err := status.LoadBoxes(t.Context(), s.cfg.Releases)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Label != "box-a" {
			continue
		}
		edit(&b)
		if err := status.WriteBox(t.Context(), s.cfg.Releases, b); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("missing fixture box")
}

var errClaimGateStore = errors.New("private store error must not appear in readiness diagnostics")

type claimGateStore struct {
	release.Store
	failGet, failList string
	failListAt        int32
	lists             atomic.Int32
}

func (s *claimGateStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.failGet {
		return nil, "", errClaimGateStore
	}
	return s.Store.Get(ctx, key)
}
func (s *claimGateStore) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == s.failList {
		n := s.lists.Add(1)
		if s.failListAt == 0 || n == s.failListAt {
			return nil, errClaimGateStore
		}
	}
	return s.Store.List(ctx, prefix)
}

func TestDemoClaimReadinessGateNames(t *testing.T) {
	cases := []struct {
		name, gate string
		change     func(*testing.T, *Server)
	}{
		{"keymail", "keymail", func(t *testing.T, s *Server) { s.km = nil }},
		{"keymail-host", "keymail", func(t *testing.T, s *Server) { s.km = NewKeymail("", s.cfg.Origin) }},
		{"apps-domain", "apps-domain", func(t *testing.T, s *Server) { s.cfg.AppsDomain = "" }},
		{"signing-key", "signing-key", func(t *testing.T, s *Server) { s.cfg.Key = nil }},
		{"release-pub", "release-pub", func(t *testing.T, s *Server) { s.cfg.ReleasePub = nil }},
		{"releases", "releases", func(t *testing.T, s *Server) { s.cfg.Releases = nil }},
		{"seed-data", "seed-data", func(t *testing.T, s *Server) { s.cfg.SeedData = nil }},
		{"leftover-check", "leftover-check", func(t *testing.T, s *Server) { s.cfg.HibernateBucket = "" }},
		{"seed-stream", "seed-stream", func(t *testing.T, s *Server) { s.cfg.SeedData = &demoCountingStore{Store: s.cfg.SeedData} }},
		{"record-watch", "record-watch", func(t *testing.T, s *Server) { s.recordView = nil }},
		{"change-index", "change-index", func(t *testing.T, s *Server) {
			s.cfg.Releases = &claimGateStore{Store: s.cfg.Releases, failGet: release.ChangeIndexKey}
		}},
		{"worker-peer", "worker-peer", func(t *testing.T, s *Server) { s.demoJobs.peers["box"].ready.ClaimCapability = "" }},
		{"publish", "publish", func(t *testing.T, s *Server) { s.cfg.Bucket = "private-bucket"; s.cfg.PolicyLease = nil }},
		{"ha-region", "ha-region", func(t *testing.T, s *Server) { s.cfg.HomeRegion = "home"; s.cfg.HARegions = []string{"home"} }},
		{"seed-region", "seed-region", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.Layout.Mode = "flat" })
		}},
		{"seed-floor", "seed-floor", func(t *testing.T, s *Server) {
			if err := s.cfg.Releases.Delete(t.Context(), seeds.FloorKey); err != nil {
				t.Fatal(err)
			}
		}},
		{"seed-floor-old", "seed-floor", func(t *testing.T, s *Server) {
			_, tag, _ := s.cfg.Releases.Get(t.Context(), seeds.FloorKey)
			if _, err := s.cfg.Releases.Put(t.Context(), seeds.FloorKey, []byte(`{"min":1,"min_release":"v1.0.0"}`), tag); err != nil {
				t.Fatal(err)
			}
		}},
		{"edges-evidence", "edges-evidence", func(t *testing.T, s *Server) {
			s.cfg.Releases = &claimGateStore{Store: s.cfg.Releases, failList: "control/edges/"}
		}},
		{"edge-capability", "edge-capability:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["capabilities"] = []string{democlaim.MovedCapability} })
		}},
		{"edge-protocol", "edge-protocol:box-a", func(t *testing.T, s *Server) { claimGateEdge(t, s, func(f map[string]any) { f["seeds_protocol"] = 1 }) }},
		{"edge-floor", "edge-floor:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["seeds_floor_min_release"] = "v0.9.0" })
		}},
		{"edge-prev", "edge-prev:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["prev_seeds_allowed_for"] = "" })
		}},
		{"edge-floor-state", "edge-floor-state:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["seeds_floor_state"] = "refused"; f["seeds_floor_generation"] = 1 })
		}},
		{"no-shared-edges", "no-shared-edges", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["serves_shared_pool"] = false })
		}},
		{"box-status", "box-status:box-a", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.Capabilities = []string{democlaim.MovedCapability} })
		}},
		{"box-status-read", "box-status", func(t *testing.T, s *Server) {
			s.cfg.Releases = &claimGateStore{Store: s.cfg.Releases, failList: "status/boxes/"}
		}},
		{"box-platform", "box-platform:box-a", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.Platform = "linux-amd64" })
		}},
		{"moved-box", "moved-box:box-a", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.Capabilities = []string{seeds.DemoClaimCapability} })
		}},
		{"moved-edge", "moved-edge:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["capabilities"] = []string{seeds.DemoClaimCapability} })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			tc.change(t, s)
			gates, err := s.demoClaimReadinessGates(t.Context())
			if err == nil || err.Error() != demoClaimUnavailable {
				t.Fatalf("caller error = %v", err)
			}
			if !slices.Contains(gates, tc.gate) {
				t.Fatalf("missing %q in %q", tc.gate, gates.names())
			}
		})
	}
}

func TestDemoClaimReadinessAllFailuresAndTransitions(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	km, key := s.km, s.cfg.Key
	s.km, s.cfg.Key = nil, nil
	claimSeedReadyFixture(t, s, 1, false, "")
	claimGateBox(t, s, func(b *status.Box) { b.Metrics.Platform = "linux-amd64" })
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	check := func(ready bool) {
		t.Helper()
		err := s.demoClaimReady(t.Context())
		if ready && err != nil || !ready && (err == nil || err.Error() != demoClaimUnavailable) {
			t.Fatalf("readiness = %v", err)
		}
	}
	check(false)
	want := "console: demo claim readiness: refusing: box-platform:box-a,box-status:box-a,edge-capability:box-a,edge-prev:box-a,edge-protocol:box-a,keymail,moved-box:box-a,moved-edge:box-a,seed-floor-protocol,seed-region,signing-key"
	if !strings.Contains(output.String(), want+"\n") {
		t.Fatalf("missing complete sorted failures: %s", &output)
	}
	first := output.String()
	check(false)
	s.demoClaimAdmission.expiresAt = time.Time{}
	check(false)
	if output.String() != first {
		t.Fatalf("repeat logged again: %s", &output)
	}
	s.km = km
	s.demoClaimAdmission.expiresAt = time.Time{}
	check(false)
	if strings.Count(output.String(), "console: demo claim readiness: refusing:") != 2 {
		t.Fatalf("changed set did not log: %s", &output)
	}
	s.cfg.Key = key
	claimSeedReadyFixture(t, s, 2, true, "v1.0.0")
	s.demoClaimAdmission.expiresAt = time.Time{}
	check(true)
	s.demoClaimAdmission.expiresAt = time.Time{}
	check(true)
	if strings.Count(output.String(), "console: demo claim readiness: ready") != 1 {
		t.Fatalf("recovery: %s", &output)
	}
	s.km = nil
	s.demoClaimAdmission.expiresAt = time.Time{}
	check(false)
	if !strings.HasSuffix(output.String(), "console: demo claim readiness: refusing: keymail\n") {
		t.Fatalf("regression: %s", &output)
	}
}

func TestDemoClaimReadinessOffNoReadsOrLogs(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	s.cfg.Demo.ClaimEnabled = false
	store := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = store
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	for range 3 {
		if err := s.demoClaimReady(t.Context()); err == nil || err.Error() != demoClaimUnavailable {
			t.Fatalf("off error: %v", err)
		}
	}
	if store.gets.Load() != 0 || store.lists.Load() != 0 || output.Len() != 0 {
		t.Fatalf("off read/log: %d/%d %s", store.gets.Load(), store.lists.Load(), &output)
	}
}

func TestDemoClaimReadinessNilStoresKeepIndependentGates(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	s.cfg.Releases, s.cfg.SeedData, s.km = nil, nil, nil
	s.demoJobs.peers["box"].ready.ClaimCapability = ""
	gates, err := s.demoClaimReadinessGates(t.Context())
	if err == nil || gates.names() != "keymail,releases,seed-data,worker-peer" {
		t.Fatalf("nil stores: %q %v", gates.names(), err)
	}
}

func TestDemoClaimReadinessCapabilitiesCompatibility(t *testing.T) {
	for _, fault := range []string{"", "source", "seed", "moved", "moved-store"} {
		t.Run(fault, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			op := claimOp{SourceBox: s.demoJobs.peers["box"].box(), Target: claimTarget{Region: s.cfg.Region}}
			ctx := withReqMemo(t.Context())
			switch fault {
			case "source":
				op.SourceBox = "missing"
			case "seed":
				claimGateEdge(t, s, func(f map[string]any) { f["seeds_protocol"] = 1 })
			case "moved":
				claimGateEdge(t, s, func(f map[string]any) { f["capabilities"] = []string{seeds.DemoClaimCapability} })
			case "moved-store":
				s.cfg.Releases = &claimGateStore{Store: s.cfg.Releases, failList: "status/boxes/", failListAt: 4}
			}
			err := s.demoClaimCapabilitiesReady(ctx, op)
			switch fault {
			case "":
				if err != nil {
					t.Fatal(err)
				}
			case "moved-store":
				if !errors.Is(err, errClaimGateStore) {
					t.Fatalf("lost moved storage error: %v", err)
				}
			default:
				if err == nil || err.Error() != demoClaimUnavailable {
					t.Fatalf("changed refusal: %v", err)
				}
			}
		})
	}
}

func TestDemoClaimReadinessRequestBudget(t *testing.T) {
	for _, memo := range []bool{false, true} {
		for _, failing := range []bool{false, true} {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			if failing {
				s.km = nil
				s.cfg.Key = nil
				claimGateEdge(t, s, func(f map[string]any) { f["capabilities"] = []string{seeds.DemoClaimCapability} })
			}
			counted := &demoCountingStore{Store: s.cfg.Releases}
			s.cfg.Releases = counted
			ctx := t.Context()
			if memo {
				ctx = withReqMemo(ctx)
			}
			err := s.demoClaimReady(ctx)
			if (err != nil) != failing {
				t.Fatalf("readiness: %v", err)
			}
			// Measured against the original complete pass, with one edge and one box.
			var gets, lists int32 = 12, 9
			if memo {
				gets, lists = 8, 5
			}
			if counted.gets.Load() != gets || counted.lists.Load() != lists {
				t.Fatalf("memo=%v failing=%v: GET/LIST=%d/%d, want %d/%d", memo, failing, counted.gets.Load(), counted.lists.Load(), gets, lists)
			}
			for range 3 {
				_ = s.demoClaimReady(t.Context())
			}
			if counted.gets.Load() != gets || counted.lists.Load() != lists || counted.puts.Load() != 0 {
				t.Fatal("cache read or readiness write")
			}
			t.Logf("memo=%v failing=%v: %d GET, %d LIST; cache hits: zero", memo, failing, gets, lists)
		}
	}
}

func TestDemoClaimReadinessMultipleBoxes(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	claimGateEdge(t, s, func(f map[string]any) { f["prev_seeds_allowed_for"] = "" })
	raw, _, err := s.cfg.Releases.Get(t.Context(), "control/edges/box-a.json")
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f["box"] = "dennis-stenciling"
	f["eip"] = "192.0.2.11"
	raw, err = json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.cfg.Releases.Put(t.Context(), "control/edges/dennis-stenciling.json", raw, ""); err != nil {
		t.Fatal(err)
	}
	boxes, err := status.LoadBoxes(t.Context(), s.cfg.Releases)
	if err != nil {
		t.Fatal(err)
	}
	b := boxes[0]
	b.Label = "dennis-stenciling"
	if err = status.WriteBox(t.Context(), s.cfg.Releases, b); err != nil {
		t.Fatal(err)
	}
	gates, err := s.demoClaimReadinessGates(t.Context())
	want := "edge-prev:box-a,edge-prev:dennis-stenciling,seed-region"
	if err == nil || gates.names() != want || gates.names() != want {
		t.Fatalf("multiple boxes: %q %v", gates.names(), err)
	}
}

func TestDemoClaimSeedGatePrerequisites(t *testing.T) {
	for _, which := range []string{"host-claim", "claim-gated", "seed-region"} {
		t.Run(which, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			region := s.cfg.Region
			switch which {
			case "host-claim":
				s.cfg.HostClaim = true
			case "claim-gated":
				s.store.gate = &claimGate{}
				defer func() { s.store.gate = nil }()
			case "seed-region":
				region = "other"
			}
			gates := s.demoClaimSeedGates(t.Context(), region)
			if !slices.Contains(gates, which) {
				t.Fatalf("missing %q: %q", which, gates.names())
			}
			if err := s.demoClaimSeedReady(t.Context(), region); err == nil || err.Error() != demoClaimUnavailable {
				t.Fatalf("seed refusal: %v", err)
			}
		})
	}
}
