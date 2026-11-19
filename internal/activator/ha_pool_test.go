package activator

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPoolGateCannotFallBackLocal(t *testing.T) {
	for _, kind := range []string{"forward", "static", "unit", "non-hibernating", "tunnel"} {
		t.Run(kind, func(t *testing.T) {
			a := newTrackedService(t, Config{}, poolDeniedBackend{}, nil)
			rt := registry.Route{Host: "pass.example.com", Kind: kind, Pool: ""}
			if kind == "unit" || kind == "non-hibernating" || kind == "tunnel" {
				rt.Kind = "instance"
			}
			if kind == "unit" {
				rt.Backing = "unit"
			}
			if kind == "tunnel" {
				rt.Tunnel = "peer"
			}
			w := httptest.NewRecorder()
			handled := a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+rt.Host+"/", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("activator called upstream") }))
			if handled || w.Body.Len() != 0 {
				t.Fatalf("unmanaged route handled=%v status=%d body=%s", handled, w.Code, w.Body.String())
			}
		})
	}

	t.Run("placement", func(t *testing.T) {
		now := time.Now()
		for _, mode := range []string{"off", "nil", "unusable", "self only", "peer", "low peer"} {
			t.Run(mode, func(t *testing.T) {
				s := placementSnapshot(now)
				v := &hafresh.View{Absent: true}
				switch mode {
				case "off":
					s.Enabled = false
				case "nil":
					v = nil
				case "unusable":
					s.Usable = false
				case "self only":
					s.Serving = s.Serving[:1]
				case "low peer":
					s.Serving[1].MemFreeMiB = 0
				}
				d := DecidePlacement(registry.Route{Host: "shop.example.com", Pool: "ha"}, hafresh.Self{Ref: "a"}, v, s, false, PlacementPeerView{}, now)
				if mode == "peer" || mode == "low peer" {
					if d.Kind != Place || d.Ref != "b" {
						t.Fatalf("%+v", d)
					}
				} else if d.Kind != Refuse {
					t.Fatalf("ineligible local fallback: %+v", d)
				}
			})
		}
	})
	for _, awake := range []bool{false, true} {
		t.Run(map[bool]string{false: "cold", true: "awake"}[awake], func(t *testing.T) {
			var s *haSvc
			if awake {
				s, _ = haServiceEntry(t, "shop.example.com")
			} else {
				s = haService(t, "shop.example.com")
			}
			s.rt.HA = true
			s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
			before := lockGets(s.b, s.rt)
			w := httptest.NewRecorder()
			called := false
			s.a.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "https://"+s.rt.Host+"/", nil), s.rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
			if called || w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get("X-Carlos-Holder") != "none" {
				t.Fatalf("local call=%v status=%d headers=%v", called, w.Code, w.Header())
			}
			if lockGets(s.b, s.rt) != before {
				t.Fatal("denial read or acquired lock")
			}
			d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return boxchoice.WakeSnapshot{} })
			if !d.Unavailable {
				t.Fatalf("fallback: %+v", d)
			}
		})
	}
}

type poolDeniedBackend struct{ Backend }

func (poolDeniedBackend) poolEligible(registry.Route) bool { return false }

func TestPoolGateIndependentAdmissions(t *testing.T) {
	a := newTrackedService(t, Config{}, poolDeniedBackend{}, nil)
	rt := registry.Route{Host: "known.example.com", HA: true, Pool: "ha"}
	if d := a.ForwardTarget(t.Context(), rt, nil); !d.Unavailable {
		t.Fatalf("no reader: %+v", d)
	}
	if _, err := a.beginRequest(t.Context(), rt); err == nil {
		t.Fatal("begin admitted without reader")
	}
	if _, err := a.AdmitHeldLeg(t.Context(), rt); err == nil {
		t.Fatal("held leg admitted")
	}
	for _, state := range []actState{actAwake, actWaking, actStopping} {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
		s.a.entries[s.rt.Host] = &actEntry{host: s.rt.Host, route: s.rt, state: state, proc: &fakeProc{}, rep: &fakeRep{}}
		if _, err := s.a.beginRequest(t.Context(), s.rt); err == nil {
			t.Fatal("existing entry admitted")
		}
		if _, err := s.a.AdmitHeldLeg(t.Context(), s.rt); err == nil {
			t.Fatal("existing held leg admitted")
		}
		if s.a.HeldAdmissible(s.rt.Host) {
			t.Fatal("held entry advertised as admissible")
		}
		if _, ok := s.a.ForwardTargetFromMemory(s.rt, nil); ok {
			t.Fatal("memory miss used existing ineligible entry")
		}
		putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Hour)))
		if d := s.a.ForwardTarget(t.Context(), s.rt, nil); d.Ref != "b" {
			t.Fatalf("existing entry blocked holder forwarding: %+v", d)
		}
		if d, ok := s.a.ForwardTargetFromMemory(s.rt, nil); !ok || d.Ref != "b" {
			t.Fatalf("memory holder: %+v %v", d, ok)
		}
		delete(s.a.entries, s.rt.Host) // synthetic entries own no process or lease
	}
	// A placement generation lost. Not a subtest: haService changes a package
	// setting, which a subtest may not do while this test's Services run.
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
	d := s.a.ForwardTarget(t.Context(), s.rt, func() boxchoice.WakeSnapshot { s.a.holders.drop(s.rt.Host); return placementSnapshot(time.Now()) })
	if !d.Unavailable {
		t.Fatalf("placement generation lost: the lost observation fell through: %+v", d)
	}
}

func TestPoolGateExpiredOwnerNeedsEligibleReceiver(t *testing.T) {
	now := time.Now()
	s := placementSnapshot(now)
	for _, expired := range []bool{false, true} {
		expiry := now.Add(time.Hour)
		if expired {
			expiry = now.Add(-time.Hour)
		}
		v := &hafresh.View{Lock: hafresh.Lock{Owner: hafresh.OwnerFor(hafresh.Self{Ref: "gone", IID: "i-gone"}, 1, true), ExpiresAt: expiry}}
		d := DecidePlacement(registry.Route{Host: "shop.example.com", Pool: "ha"}, hafresh.Self{Ref: "a", IID: "i-a"}, v, s, false, PlacementPeerView{}, now)
		if expired {
			if d.Ref != "b" || d.Kind != Recovery {
				t.Fatalf("expired owner: %+v", d)
			}
		} else if d.Kind != Refuse {
			t.Fatalf("live owner: %+v", d)
		}
	}
}

func TestPoolGateRouteIdentityDrift(t *testing.T) {
	for _, field := range []string{"pool", "region", "incarnation", "serving-seq"} {
		t.Run(field, func(t *testing.T) {
			s, e := haServiceEntry(t, "shop.example.com")
			t.Cleanup(func() { s.stopForTest(e) })
			rt := s.rt
			switch field {
			case "pool":
				rt.Pool = "changed"
			case "region":
				rt.Region = "changed"
			case "incarnation":
				rt.Incarnation++
			case "serving-seq":
				rt.ServingSeq++
			}
			s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["","changed"]`) }
			if !s.a.LocalEligible(rt) {
				t.Fatal("fixture is not eligible")
			}
			_, beginErr := s.a.beginRequest(t.Context(), rt)
			_, heldErr := s.a.AdmitHeldLeg(t.Context(), rt)
			for _, err := range []error{beginErr, heldErr} {
				var refused *errLeaseRefused
				if !errors.As(err, &refused) || refused.reason != "ha_route_identity_changed" {
					t.Fatalf("identity drift reason: %v", err)
				}
			}
		})
	}
}

func TestPoolGatePreservesExplicitPlacement(t *testing.T) {
	for _, shape := range []string{"manual", "platform", "provisioned", "ha"} {
		t.Run(shape, func(t *testing.T) {
			a, b, _, reg := testActivator(t, time.Hour)
			defer reg.Close()
			defer a.Shutdown(context.Background())
			a.backend = poolDeniedBackend{Backend: b}
			rt := testRoute("manual.example.com")
			rt.Platform = shape == "platform"
			rt.Provisioned = shape == "provisioned"
			rt.HA = shape == "ha"
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			allowed := shape == "manual" || shape == "platform"
			for i := 0; i < 2; i++ {
				w := httptest.NewRecorder()
				called := false
				a.ServeHTTP(w, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
				if called != allowed {
					t.Fatalf("proxy=%v status=%d", called, w.Code)
				}
			}
			if allowed && !a.HeldAdmissible(rt.Host) {
				t.Fatal("explicit placement lost held admission")
			}
			b.mu.Lock()
			acquires := b.acquires
			b.mu.Unlock()
			if (acquires != 0) != allowed {
				t.Fatalf("acquires=%d", acquires)
			}
		})
	}
}

func TestPoolGateExplicitBackendAdmission(t *testing.T) {
	for _, managed := range []bool{false, true} {
		rt := registry.Route{Host: "manual.example.com", Provisioned: managed}
		stop := errors.New("config gate reached")
		b := &ExecBackend{ServedPools: func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["ha"]`) }, ConfigGate: func(context.Context, registry.Route) error { return stop }}
		_, err := b.Acquire(t.Context(), rt)
		if errors.Is(err, stop) == managed {
			t.Fatalf("managed=%v acquire=%v", managed, err)
		}
		if err := b.haSpawnGate(rt); (err == nil) == managed {
			t.Fatalf("managed=%v spawn=%v", managed, err)
		}
		fake := &fakeBackend{}
		split := &SplitBackend{Exec: b, Unit: fake}
		rt.Backing = registry.BackingUnit
		l, err := split.Acquire(t.Context(), rt)
		if (err == nil) == managed {
			t.Fatalf("managed=%v split acquire=%v", managed, err)
		}
		if l != nil {
			_ = l.Release(t.Context())
		}
		p, _, err := split.Start(t.Context(), rt)
		if (err == nil) == managed {
			t.Fatalf("managed=%v split start=%v", managed, err)
		}
		if p != nil {
			_ = p.Stop(t.Context())
		}
	}
}
