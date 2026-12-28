package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func claimActivationFixture(t *testing.T, s *Server) {
	t.Helper()
	s.demoClaimTestEnabled = false
	s.cfg.Demo.ClaimEnabled = true
	s.consoleMail = &fakeConsoleMail{ready: true}
	s.km = NewKeymail("https://mail.example.com", s.cfg.Origin)
	s.cfg.AppsDomain = "apps.example.com"
	s.cfg.SeedData = release.NewDirStore(t.TempDir())
	locksFromSeedData(s)
	s.cfg.HibernateBucket = "data-test"
	s.cfg.HibernatePrefix = "instances"
	s.recordView = provision.NewRecordView(s.cfg.Releases, release.NewChangeWatch(s.cfg.Releases))
	if _, err := s.cfg.Releases.Put(t.Context(), release.ChangeIndexKey, []byte(`{"schema":1,"entries":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	claimSeedReadyFixture(t, s, 2, true, "v1.0.0")
	s.demoJobs.peers["box"].ready.ClaimCapability = democlaim.Capability
	s.demoJobs.peers["box"].ready.MovedCapability = democlaim.MovedCapability
}

func TestDemoClaimReadiness(t *testing.T) {
	for _, missing := range []string{"", "mail", "keymail", "mailAndKeymail", "keymailHost", "worker", "seed", "moved", "policy", "delivery", "data", "placement"} {
		t.Run(missing, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			switch missing {
			case "mail":
				s.consoleMail = nil
			case "keymail":
				s.km = nil
			case "mailAndKeymail":
				s.consoleMail = nil
				s.km = nil
			case "keymailHost":
				s.km = NewKeymail("", s.cfg.Origin)
			case "worker":
				s.demoJobs.peers["box"].ready.ClaimCapability = ""
			case "seed":
				claimSeedReadyFixture(t, s, 1, true, "v1.0.0")
			case "moved":
				s.demoJobs.peers["box"].ready.MovedCapability = ""
			case "policy":
				s.cfg.Bucket = "unavailable"
				s.cfg.PolicyLease = nil
			case "delivery":
				s.recordView = nil
			case "data":
				s.cfg.SeedData = nil
			case "placement":
				s.cfg.HostClaim = true
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := s.demoClaimReady(ctx)
			ready := missing == "" || missing == "mail"
			if (err == nil) != ready {
				t.Fatalf("readiness %q: %v", missing, err)
			}
			if s.demoClaimEnabled() != ready {
				t.Fatal("enabled ignores readiness")
			}
		})
	}
}

func TestDemoClaimReadinessCache(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	counted := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	if err := s.demoClaimReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	gets, lists := counted.gets.Load(), counted.lists.Load()
	km := s.km
	s.km = nil
	for range 3 {
		if err := s.demoClaimReady(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if counted.gets.Load() != gets || counted.lists.Load() != lists {
		t.Fatal("cache caused extra reads")
	}
	if ttl := time.Until(s.demoClaimAdmission.expiresAt); ttl < 40*time.Second || ttl > 45*time.Second {
		t.Fatal("cache TTL", ttl)
	}
	s.demoClaimAdmission.expiresAt = time.Now().Add(-time.Second)
	if s.demoClaimReady(t.Context()) == nil {
		t.Fatal("stale success")
	}
	s.km = km
	if s.demoClaimReady(t.Context()) == nil {
		t.Fatal("failure not cached")
	}
	s.cfg.Demo.ClaimEnabled = false
	if s.demoClaimEnabled() {
		t.Fatal("cached success overrides switch")
	}
}

func TestDemoClaimRecoveryRoutes(t *testing.T) {
	s, _, _ := claimTestServer(t)
	s.cfg.Demo.Enabled = false
	s.cfg.Demo.ClaimEnabled = false
	s.demoClaimTestEnabled = false
	// Register on a fresh mux, as after a console restart with admission off.
	s.mux = http.NewServeMux()
	s.claimEntries = claimInventory{}
	s.registerDecls(func(d routeDecl) bool { return d.Gate == gateDemo })
	for _, route := range []struct{ method, path string }{{"GET", "/api/demo/claims/status"}, {"GET", "/demo/claim"}, {"GET", "/demo/claim/status"}, {"POST", "/api/box/demo-claims/AAAAAAAAAAAAAAAAAAAAAA/pickup"}, {"POST", "/api/box/demo-claims/AAAAAAAAAAAAAAAAAAAAAA/snapshot"}, {"POST", "/api/box/demo-claims/AAAAAAAAAAAAAAAAAAAAAA/ack"}, {"POST", "/api/box/demo-retirements/ack"}, {"GET", demoBuildStreamPath}} {
		r := httptest.NewRequest(route.method, route.path, nil)
		if _, p := s.mux.Handler(r); p == "" {
			t.Fatalf("missing recovery route %s", route.path)
		}
	}
}

func TestDemoClaimReadinessAvailabilityResponse(t *testing.T) {
	for _, ready := range []bool{false, true} {
		t.Run(map[bool]string{false: "notReady", true: "ready"}[ready], func(t *testing.T) {
			s, _ := demoJobServer(t)
			claimActivationFixture(t, s)
			s.consoleMail = nil
			if !ready {
				s.km = nil
			}
			r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(demoHTTPSource(t)))
			r.RemoteAddr = "192.0.2.1:1"
			r.Header.Set("Content-Type", "application/gzip")
			w := newDemoRecorder()
			s.mux.ServeHTTP(w, r)
			var reply struct{ ClaimAvailable bool }
			if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
				t.Fatalf("publish: %d %s", w.Code, w.Body)
			}
			if reply.ClaimAvailable != ready {
				t.Fatal("claimAvailable ignores readiness")
			}
		})
	}
}

type claimDeadlineStore struct {
	release.Store
	t       *testing.T
	checked atomic.Bool // Get runs on several goroutines
}

func (s *claimDeadlineStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 10*time.Second || time.Until(deadline) < 9*time.Second || ctx.Err() != nil {
		s.t.Fatal("readiness did not receive its own ten-second context")
	}
	s.checked.Store(true)
	return s.Store.Get(ctx, key)
}
func TestDemoClaimReadinessDeadline(t *testing.T) {
	s, _, _ := claimTestServer(t)
	claimActivationFixture(t, s)
	store := &claimDeadlineStore{Store: s.cfg.Releases, t: t}
	s.cfg.Releases = store
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.demoClaimReady(ctx); err != nil {
		t.Fatal(err)
	}
	if !store.checked.Load() {
		t.Fatal("readiness did not check the deployment store")
	}
}

func TestDemoClaimReadinessWithPurgedStrays(t *testing.T) {
	for _, path := range demoStrayTestPaths {
		t.Run(path, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			app := "tmp-demo-plucky-coral-60"
			if _, err := s.store.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?)`, "plucky-coral-60."+s.cfg.Demo.Domain, "purged-demo", time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
			key := release.AppPrefix(s.cfg.Demo.Account, app) + path
			if _, err := s.cfg.Releases.Put(t.Context(), key, []byte("{}"), ""); err != nil {
				t.Fatal(err)
			}
			if err := s.demoAdmissionReady(t.Context()); err != nil {
				t.Fatalf("purged stray blocked demo admission: %v", err)
			}
			if err := s.demoClaimReady(t.Context()); err != nil {
				t.Fatalf("purged stray blocked claim readiness: %v", err)
			}
		})
	}
}

func TestDemoClaimReadinessSharedPool(t *testing.T) {
	for _, tc := range []struct {
		name, membership, fault string
		seedReady, movedReady   bool
	}{
		{"named edge without capabilities", "named", "capabilities", true, true},
		{"named edge old protocol", "named", "protocol", true, true},
		{"named edge old rollback", "named", "previous", true, true},
		{"named edge unaccepted floor", "named", "floor", true, true},
		{"named edge unready heartbeat", "named", "heartbeat", true, true},
		{"shared edge without capabilities", "shared", "capabilities", false, false},
		{"shared edge old protocol", "shared", "protocol", false, true},
		{"shared edge old rollback", "shared", "previous", false, true},
		{"shared edge unaccepted floor", "shared", "floor", false, true},
		{"shared edge unready heartbeat", "shared", "heartbeat", false, false},
		{"legacy edge without capabilities", "absent", "capabilities", false, false},
		{"legacy edge ready", "absent", "", true, true},
		{"shared edge ready", "shared", "", true, true},
		{"only named edges", "only-named", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			claimActivationFixture(t, s)
			ctx := t.Context()
			key := "control/edges/box-a.json"
			raw, tag, err := s.cfg.Releases.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			var f map[string]any
			if err = json.Unmarshal(raw, &f); err != nil {
				t.Fatal(err)
			}
			f["serves_shared_pool"] = tc.membership != "only-named"
			// Inbound acceptance does not decide whether an edge serves claims.
			f["accepts_inbound"] = false
			raw, err = json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.cfg.Releases.Put(ctx, key, raw, tag); err != nil {
				t.Fatal(err)
			}
			if tc.membership != "only-named" {
				f["box"] = "box-b"
				f["eip"] = "192.0.2.11"
				f["accepts_inbound"] = tc.membership == "named"
				if tc.membership == "absent" {
					delete(f, "serves_shared_pool")
				} else {
					f["serves_shared_pool"] = tc.membership == "shared"
				}
				switch tc.fault {
				case "capabilities":
					f["capabilities"] = []string{"lifetimes-1"}
				case "protocol":
					f["seeds_protocol"] = 1
				case "previous":
					f["prev_seeds_allowed_for"] = ""
				case "floor":
					f["seeds_floor_state"] = "refused"
					f["seeds_floor_generation"] = 1
				}
				raw, err = json.Marshal(f)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.cfg.Releases.Put(ctx, "control/edges/box-b.json", raw, ""); err != nil {
					t.Fatal(err)
				}
				b := status.CollectBox(nil, status.Probes{DemoClaimSeedReady: tc.fault != "heartbeat", DemoMovedReady: tc.fault != "heartbeat", Release: "v1.0.0", Platform: "linux-arm64", Layout: &status.LayoutReport{Mode: "nested"}}, time.Now())
				b.Label = "box-b"
				if tc.fault == "heartbeat" {
					b.Metrics.Platform = "linux-amd64"
					b.Metrics.Layout.Mode = "flat"
				}
				if err = status.WriteBox(ctx, s.cfg.Releases, b); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.demoClaimSeedReady(ctx, s.cfg.Region); (err == nil) != tc.seedReady {
				t.Fatalf("seed readiness = %v, want ready %v", err, tc.seedReady)
			}
			if err := s.demoClaimMovedReady(ctx); (err == nil) != tc.movedReady {
				t.Fatalf("moved readiness = %v, want ready %v", err, tc.movedReady)
			}
			if err := s.checkDemoClaimReady(ctx); (err == nil) != (tc.seedReady && tc.movedReady) {
				t.Fatalf("claim readiness = %v", err)
			}
			if tc.membership == "named" && (tc.fault == "protocol" || tc.fault == "previous" || tc.fault == "floor" || tc.fault == "heartbeat") {
				if s.seedRegionReady(ctx, s.cfg.Region, false) == nil {
					t.Fatal("ordinary seed operation skipped an unready named-pool box")
				}
			}
		})
	}
}
