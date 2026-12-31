package edge

import (
	"context"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/registry"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Exercise the private transport adapters with an externally supplied real
// activator. No admission decision is implemented in this test bridge.
func AdmissionIngressWitness(t *testing.T, act Activator) {
	t.Helper()
	s := newDoorScene(t)
	s.e.act = act
	s.e.lbHealth = healthyState()
	key := []byte("01234567890123456789012345678901")
	hm := newHomeMap(s.store, "box")
	hm.keyCurrent = key
	s.e.homes.Store(hm)
	assert := func(w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != 503 || w.Header().Get("Retry-After") == "" || w.Header().Get(holderHeader) != "" || w.Body.String() != "This service is starting. Try again later.\n" {
			t.Fatalf("response %d %v %q", w.Code, w.Header(), w.Body.String())
		}
	}
	for _, method := range []string{"GET", "HEAD"} {
		w := fallbackGet(s.e, method, lbhealth.Path, "any")
		if w.Code != 503 || w.Header().Get("Retry-After") == "" {
			t.Fatal(w.Code, w.Header())
		}
		if method == "GET" && w.Body.String() != "Not ready to receive traffic.\n" {
			t.Fatal(w.Body.String())
		}
	}
	for _, mode := range []string{"direct", "verified-hop", "public-backhaul", "tunnel"} {
		t.Run(mode, func(t *testing.T) {
			r := httptest.NewRequest("POST", "https://"+doorOwnHost+"/", nil)
			if mode == "verified-hop" || mode == "public-backhaul" {
				r.Header.Set(hopHeader, "1")
				r.Header.Set(hopAuthHeader, signHop(key, doorOwnHost, time.Now()))
				if _, ok := s.e.acceptHop(r.Clone(r.Context()), doorOwnHost); !ok {
					t.Fatal("hop fixture did not verify")
				}
			}
			if mode == "tunnel" {
				old := fromTunnel
				fromTunnel = func(context.Context) bool { return true }
				defer func() { fromTunnel = old }()
			}
			w := httptest.NewRecorder()
			s.e.ServeHTTP(w, r)
			assert(w)
		})
	}
	assert(s.do(t, "POST", doorOwnHost, "/", s.key, nil, nil))
	if upstreamCalls(s.own) != 0 {
		t.Fatal("tenant upstream reached")
	}

}

func AdmissionFixedHTTPWitness(t *testing.T, act Activator) {
	t.Helper()
	s := newDoorScene(t)
	s.e.act = act
	// A platform row is minted from a route of its app and served beside it
	// (PlatformAliasFold), so each row marked Platform below has its owner.
	for _, host := range []string{doorOwnHost, doorSplitHost} {
		owner, _ := s.e.reg.Get(host)
		owner.Host = "owner." + host
		if err := s.e.reg.Upsert(*owner); err != nil {
			t.Fatal(err)
		}
	}
	for _, rt := range []registry.Route{{Host: doorOwnHost, Platform: true}, {Host: doorOwnHost, Unit: "console.service"}, {Host: doorOwnHost, Backing: registry.BackingUnit, Unit: "carlos-app@example.service"}} {
		original, _ := s.e.reg.Get(doorOwnHost)
		original.Platform, original.Unit, original.Backing = rt.Platform, rt.Unit, rt.Backing
		if err := s.e.reg.Upsert(*original); err != nil {
			t.Fatal(err)
		}
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.e.ServeHTTP(w, httptest.NewRequest("GET", "https://"+doorOwnHost+"/", nil))
		if w.Code != 200 {
			t.Fatalf("exempt %+v: %d %s", rt, w.Code, w.Body.String())
		}
	}
	front, _ := s.e.reg.Get(doorSplitHost)
	front.Platform = true
	if err := s.e.reg.Upsert(*front); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https://"+doorSplitHost+"/.carlos/gate", strings.NewReader("next=%2Fb%2F&password=x"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.e.ServeHTTP(w, r)
	if w.Code != 503 || w.Body.String() != "This service is starting. Try again later.\n" {
		t.Fatalf("login re-resolution bypassed admission: %d %s", w.Code, w.Body.String())
	}

}

func AdmissionShutdownWitness(t *testing.T, act Activator, closed func() bool) {
	t.Helper()
	s := newDoorScene(t)
	s.e.act = act
	s.e.lbHealth = healthyState()
	s.e.closeTenantAdmission()
	if !closed() {
		t.Fatal("edge shutdown did not close admission")
	}
}
