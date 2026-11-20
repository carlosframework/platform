package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

type claimHungIndexStore struct{ release.Store }

func (s claimHungIndexStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == release.ChangeIndexKey {
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	return s.Store.Get(ctx, key)
}

func TestDemoClaimReadinessDeadlineCause(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	s.cfg.Releases = claimHungIndexStore{s.cfg.Releases}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	gates, err := s.demoClaimReadinessGates(ctx)
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || err == nil || err.Error() != demoClaimUnavailable {
		t.Fatalf("changed deadline verdict: context=%v, verdict=%v", ctx.Err(), err)
	}
	if !slices.Contains(gates, "context") || !slices.Contains(gates, "change-index") {
		t.Fatalf("missing deadline cause: %s", gates.names())
	}
}

func claimGateFloor(t *testing.T, s *Server, min int, minRelease string) {
	t.Helper()
	_, tag, err := s.cfg.Releases.Get(t.Context(), seeds.FloorKey)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(seeds.Floor{Min: min, MinRelease: minRelease})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.cfg.Releases.Put(t.Context(), seeds.FloorKey, raw, tag); err != nil {
		t.Fatal(err)
	}
}

func TestDemoClaimReadinessSeedRefusalCauses(t *testing.T) {
	for _, tc := range []struct {
		name, gate string
		change     func(*testing.T, *Server)
	}{
		{"flat", "box-layout:box-a", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.Layout.Mode = "flat" })
		}},
		{"missing-layout", "box-layout:box-a", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.Layout = nil })
		}},
		{"claim-control", "box-claim-control:box-a", func(t *testing.T, s *Server) {
			claimGateBox(t, s, func(b *status.Box) { b.Metrics.HostClaimEnabled = true })
		}},
		{"moves-state", "edge-moves-floor:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["moves_floor_state"] = "accepted" })
		}},
		{"moves-generation", "edge-moves-floor:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["moves_floor_generation"] = 1 })
		}},
		{"moves-unarmed-seeds", "edge-moves-floor:box-a", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) {
				f["moves_floor_state"], f["seeds_floor_state"] = "accepted", "accepted"
			})
		}},
		{"floor-protocol", "seed-floor-protocol", func(t *testing.T, s *Server) {
			claimGateFloor(t, s, 3, "v1.0.0")
		}},
		{"floor-release-empty", "seed-floor-release", func(t *testing.T, s *Server) {
			claimGateFloor(t, s, 2, "")
		}},
		{"floor-release-malformed", "seed-floor-release", func(t *testing.T, s *Server) {
			claimGateFloor(t, s, 2, "invalid")
		}},
		{"no-region-edge", "seed-region-edges", func(t *testing.T, s *Server) {
			claimGateEdge(t, s, func(f map[string]any) { f["placement"] = "other" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			tc.change(t, s)
			if s.seedRegionReadyForEdges(t.Context(), s.cfg.Region, false, nil, demoClaimEdge) == nil {
				t.Fatal("fixture did not reach an existing seed refusal")
			}
			var output bytes.Buffer
			old := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(old)
			if err := s.demoClaimReady(t.Context()); err == nil || err.Error() != demoClaimUnavailable {
				t.Fatalf("changed refusal: %v", err)
			}
			names := strings.Split(s.demoClaimAdmission.failures, ",")
			if !slices.Contains(names, tc.gate) || !slices.Contains(names, "seed-region") {
				t.Fatalf("missing cause or umbrella: %v", names)
			}
			if !strings.Contains(output.String(), "console: demo claim readiness: refusing: "+s.demoClaimAdmission.failures+"\n") {
				t.Fatalf("missing diagnostic: %s", &output)
			}
		})
	}
}

func TestDemoClaimReadinessSeedCauseChanges(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	claimGateBox(t, s, func(b *status.Box) { b.Metrics.Layout.Mode = "flat" })
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	for _, want := range []string{"box-layout:box-a,seed-region", "box-claim-control:box-a,seed-region"} {
		for range 2 {
			s.demoClaimAdmission.expiresAt = time.Time{}
			if s.demoClaimReady(t.Context()) == nil {
				t.Fatal("admitted refusal")
			}
		}
		if !strings.HasSuffix(output.String(), "console: demo claim readiness: refusing: "+want+"\n") {
			t.Fatalf("missing changed cause: %s", &output)
		}
		claimGateBox(t, s, func(b *status.Box) {
			b.Metrics.Layout.Mode, b.Metrics.HostClaimEnabled = "nested", true
		})
	}
	if strings.Count(output.String(), "console: demo claim readiness: refusing:") != 2 {
		t.Fatalf("want two diagnostic lines: %s", &output)
	}
}

func TestDemoClaimSeedCauseChecksPreserveAcceptance(t *testing.T) {
	for _, mode := range []string{"higher-protocol", "moves-with-accepted-seeds", "other-region", "named-pool"} {
		t.Run(mode, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			switch mode {
			case "higher-protocol":
				claimGateFloor(t, s, 3, "v1.0.0")
				claimGateEdge(t, s, func(f map[string]any) { f["seeds_protocol"] = 3 })
			case "moves-with-accepted-seeds":
				claimGateEdge(t, s, func(f map[string]any) {
					f["moves_floor_state"], f["seeds_floor_state"], f["seeds_floor_generation"] = "refused", "accepted", 1
				})
			default:
				fx := &consoleFixture{srv: s, rel: s.cfg.Releases}
				seedReadyBox(t, fx, "box-b", "other", 2, "v1.0.0", "v1.0.0", "flat", true)
				// Keep all shared readers capable, including a flat box outside the destination region.
				boxes, err := status.LoadBoxes(t.Context(), s.cfg.Releases)
				if err != nil {
					t.Fatal(err)
				}
				for _, b := range boxes {
					if b.Label == "box-b" {
						b.Metrics.Capabilities = append(b.Metrics.Capabilities, seeds.DemoClaimCapability)
						if err := status.WriteBox(t.Context(), s.cfg.Releases, b); err != nil {
							t.Fatal(err)
						}
					}
				}
				key := "control/edges/box-b.json"
				raw, tag, err := s.cfg.Releases.Get(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				var f map[string]any
				if err := json.Unmarshal(raw, &f); err != nil {
					t.Fatal(err)
				}
				f["capabilities"] = []string{seeds.DemoClaimCapability}
				f["moves_floor_state"] = "accepted"
				if mode == "named-pool" {
					f["placement"], f["serves_shared_pool"] = s.cfg.Region, false
				}
				raw, err = json.Marshal(f)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.cfg.Releases.Put(t.Context(), key, raw, tag); err != nil {
					t.Fatal(err)
				}
			}
			if ref := s.seedRegionReadyForEdges(t.Context(), s.cfg.Region, false, nil, demoClaimEdge); ref != nil {
				t.Fatalf("existing refusal: %+v", ref)
			}
			if gates := s.demoClaimSeedGates(t.Context(), s.cfg.Region); len(gates) != 0 {
				t.Fatalf("new refusal: %s", gates.names())
			}
		})
	}
}

func TestDemoClaimSeedHostClaimNilStore(t *testing.T) {
	s := &Server{cfg: Config{HostClaim: true}}
	gates := s.demoClaimSeedGates(t.Context(), "")
	if !slices.Contains(gates, "host-claim") || gates.err() == nil {
		t.Fatalf("missing host-claim refusal: %s", gates.names())
	}
}

func TestDemoClaimReadinessEarlyRefusals(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	if err := s.demoClaimReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	counted := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	defer func() { s.store.gate = nil }()
	for _, want := range []string{"demo-enabled", "host-claim", "claim-gated", "claim-gated,demo-enabled,host-claim"} {
		s.cfg.Demo.Enabled = !strings.Contains(want, "demo-enabled")
		s.cfg.HostClaim = strings.Contains(want, "host-claim")
		s.store.gate = nil
		if strings.Contains(want, "claim-gated") {
			s.store.gate = &claimGate{}
		}
		output.Reset()
		for i := range 3 {
			if i == 2 {
				s.demoClaimAdmission.expiresAt = time.Time{}
			}
			if err := s.demoClaimReady(t.Context()); err == nil || err.Error() != demoClaimUnavailable {
				t.Fatalf("early refusal: %v", err)
			}
		}
		if strings.Count(output.String(), "console: demo claim readiness: refusing:") != 1 ||
			!strings.HasSuffix(output.String(), "refusing: "+want+"\n") {
			t.Fatalf("early diagnostic: %s", &output)
		}
	}
	if counted.requests() != 0 {
		t.Fatalf("early refusal read deployment: %d", counted.requests())
	}
	s.cfg.Demo.Enabled, s.cfg.HostClaim, s.store.gate = true, false, nil
	if err := s.demoClaimReady(t.Context()); err != nil {
		t.Fatalf("stale prerequisite refusal: %v", err)
	}
	if !strings.HasSuffix(output.String(), "console: demo claim readiness: ready\n") {
		t.Fatalf("missing recovery: %s", &output)
	}
}

func TestDemoClaimTransferCapabilityCauseOnce(t *testing.T) {
	for _, fault := range []string{"worker-peer", "box-layout:box-a,seed-region", "moved-edge:box-a"} {
		t.Run(fault, func(t *testing.T) {
			s, op, _ := claimTransferFixture(t)
			switch fault {
			case "worker-peer":
				s.demoJobs.peers["box"].ready.ClaimCapability = ""
			case "box-layout:box-a,seed-region":
				claimGateBox(t, s, func(b *status.Box) { b.Metrics.Layout.Mode = "flat" })
			case "moved-edge:box-a":
				claimGateEdge(t, s, func(f map[string]any) { f["capabilities"] = []string{seeds.DemoClaimCapability} })
			}
			var output bytes.Buffer
			old := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(old)
			claimAdvance(t, s, op)
			claimAdvance(t, s, op)
			p, err := s.claimProgress(t.Context(), op.ID)
			if err != nil || p.Reason != "capability" {
				t.Fatalf("abort reason: %+v %v", p, err)
			}
			if strings.Count(output.String(), "console: demo claim capability:") != 1 ||
				!strings.Contains(output.String(), "console: demo claim capability: refusing: "+fault+"\n") {
				t.Fatalf("abort diagnostic: %s", &output)
			}
			if strings.Contains(output.String(), op.ID) || strings.Contains(output.String(), op.Target.Host) {
				t.Fatalf("operation identity leaked: %s", &output)
			}
		})
	}
}

func TestDemoClaimTransferCapabilityCleanupRetry(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	s.demoJobs.peers["box"].ready.ClaimCapability = ""
	store := s.cfg.Releases
	s.cfg.Releases = &claimGateStore{Store: store, failGet: provision.RecordKey(op.Target.Sqid, op.Target.App, op.Target.Host)}
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	for range 2 {
		if err := s.advanceDemoClaim(t.Context(), op.ID); !errors.Is(err, errClaimGateStore) {
			t.Fatalf("expected cleanup failure: %v", err)
		}
		fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
		if err != nil || fresh.Phase != "aborting" {
			t.Fatalf("abort transition not persisted: %+v %v", fresh, err)
		}
	}
	s.cfg.Releases = store
	claimAdvance(t, s, op)
	if strings.Count(output.String(), "console: demo claim capability: refusing: worker-peer\n") != 1 {
		t.Fatalf("cleanup retry repeated diagnostic: %s", &output)
	}
}
