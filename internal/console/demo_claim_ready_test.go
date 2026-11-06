package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func claimActivationFixture(t *testing.T, s *Server) {
	t.Helper()
	s.demoClaimTestEnabled = false
	s.cfg.Demo.ClaimEnabled = true
	s.consoleMail = &fakeConsoleMail{ready: true}
	s.km = NewKeymail("https://mail.example.com", s.cfg.Origin)
	s.cfg.AppsDomain = "apps.example.com"
	s.cfg.SeedData = release.NewDirStore(t.TempDir())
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
	s.registerDemoRoutes()
	for _, route := range []struct{ method, path string }{{"GET", "/api/demo/claims/status"}, {"GET", "/demo/claim"}, {"POST", "/api/box/demo-claims/AAAAAAAAAAAAAAAAAAAAAA/pickup"}, {"POST", "/api/box/demo-claims/AAAAAAAAAAAAAAAAAAAAAA/snapshot"}, {"POST", "/api/box/demo-claims/AAAAAAAAAAAAAAAAAAAAAA/ack"}, {"POST", "/api/box/demo-retirements/ack"}, {"GET", demoBuildStreamPath}} {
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
	checked bool
}

func (s *claimDeadlineStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 10*time.Second || time.Until(deadline) < 9*time.Second || ctx.Err() != nil {
		s.t.Fatal("readiness did not receive its own ten-second context")
	}
	s.checked = true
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
	if !store.checked {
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
