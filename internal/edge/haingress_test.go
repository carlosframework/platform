package edge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestHAIngressWithoutLocalRow(t *testing.T) {
	for _, evidence := range []string{"holder", "absent", "released", "expired", "no peer", "no key", "stale", "off", "low peer", "read error", "out of view"} {
		t.Run(evidence, func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			prefix := activator.HibernatePrefix("", edge.HAForwardHost)
			switch evidence {
			case "holder", "out of view":
				ref := "betty"
				if evidence == "out of view" {
					ref = "unknown"
				}
				body, _ := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: ref, IID: "i-b"}, 7, true)})
				fx.PutLock(prefix, body)
			case "expired":
				body, _ := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(-time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "betty", IID: "i-b"}, 7, true)})
				fx.PutLock(prefix, body)
			case "released":
				body, err := hafresh.MarkerBody(9, hafresh.Marker{V: 1, Box: "betty", IID: "i-b", Clean: true})
				if err != nil {
					t.Fatal(err)
				}
				fx.PutLock(prefix, body)
			case "read error":
				fx.FailNext("GET", 400)
			}
			cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
			svc := activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)
			t.Cleanup(func() { svc.Shutdown(context.Background()) })
			x := edge.NewHAForwardScene(t, svc)
			x.IngressPools(t, evidence)
			store := release.NewDirStore(t.TempDir())
			rec := provision.Record{Schema: 1, Host: edge.HAForwardHost, Slug: "ha", App: "shop", Account: release.OpsAccount, Channel: "stable", Region: "", Pool: "ha", HA: true}
			if err := provision.PutManifest(t.Context(), store, rec.Account, rec.App, provision.Manifest{Schema: 1, App: rec.App, Domain: "forward.test"}); err != nil {
				t.Fatal(err)
			}
			if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
				t.Fatal(err)
			}
			v := provision.NewRecordView(store, release.NewChangeWatch(store))
			if err := v.Rebuild(t.Context()); err != nil {
				t.Fatal(err)
			}
			routes, err := v.Snapshot().HAIngressRoutes("")
			if err != nil {
				t.Fatal(err)
			}
			lookup := func(host string) (registry.Route, bool) { rt, ok := routes[host]; return rt, ok }
			good := evidence == "holder" || evidence == "absent" || evidence == "released" || evidence == "expired" || evidence == "low peer"
			for _, mode := range []string{"stale legacy", "stale", "missing"} {
				x.Ingress(t, lookup, mode)
				if evidence == "read error" {
					fx.FailNext("GET", 400)
				}
				w := x.IngressRequest(t, http.MethodPost, edge.HAForwardHost, "/", "once", false)
				if good {
					if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "betty|") {
						t.Fatalf("%s: %d %q", mode, w.Code, w.Body.String())
					}
				} else if w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get("X-Carlos-Holder") != "none" {
					t.Fatalf("%s: %d %v %s", mode, w.Code, w.Header(), w.Body.String())
				}
			}
			a, b := x.IngressCounts()
			if a != 0 {
				t.Fatalf("ingress delivered %d requests", a)
			}
			if good && b != 3 {
				t.Fatalf("POST deliveries=%d", b)
			}
			for _, request := range fx.Requests() {
				if strings.HasPrefix(request, "PUT ") {
					t.Fatalf("ingress acquired: %s", request)
				}
			}
			before := len(fx.Requests())
			w := x.IngressRequest(t, http.MethodGet, "attacker.invalid", "/", "", false)
			if len(fx.Requests()) != before || w.Code == 200 {
				t.Fatalf("unknown host read lock or served: %d", w.Code)
			}
			w = x.IngressRequest(t, http.MethodPost, edge.HAForwardHost, "/", "once", true)
			if w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get("X-Carlos-Holder") != "none" || len(fx.Requests()) != before {
				t.Fatalf("hop: %d %v", w.Code, w.Header())
			}
		})
	}
}

type ingressAcquire struct {
	*activator.Service
	bucket, prefix string
	proofs         hafresh.Proofs
	held           *lease.Held
	acquires       int
}

func (a *ingressAcquire) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, next http.Handler) bool {
	if a.held == nil {
		a.acquires++
		var err error
		a.held, err = lease.AcquireHA(r.Context(), a.bucket, a.prefix, "eu-west-1", hafresh.Marker{}, a.proofs)
		if err != nil {
			edge.HAUnavailableResponse(w, r)
			return true
		}
	}
	return false
}

func TestHAIngressReceiverOwnAcquire(t *testing.T) {
	for _, kind := range []string{"absent", "released", "expired self", "expired foreign proven", "expired foreign unproven"} {
		t.Run(kind, func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			prefix := activator.HibernatePrefix("", edge.HAForwardHost)
			owner := hafresh.Self{Ref: "betty", IID: "i-b", Account: "111122223333", Region: "eu-west-1"}
			previous := lease.CurrentSelf()
			lease.SetSelf(owner)
			t.Cleanup(func() { lease.SetSelf(previous) })
			if err := lease.SetObligationDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			if kind == "released" {
				body, _ := hafresh.MarkerBody(9, hafresh.Marker{V: 1, Box: "betty", IID: "i-b", Clean: true})
				fx.PutLock(prefix, body)
			}
			if strings.HasPrefix(kind, "expired") {
				old := owner
				if strings.Contains(kind, "foreign") {
					old.Ref = "gone"
					old.IID = "i-gone"
				}
				body, _ := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(-time.Hour), Owner: hafresh.OwnerFor(old, 7, true)})
				fx.PutLock(prefix, body)
			}
			cfg := activator.Config{Bucket: fx.Bucket, Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
			a := activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)
			t.Cleanup(func() { a.Shutdown(context.Background()) })
			x := edge.NewHAForwardScene(t, a)
			x.IngressPools(t, "")
			rt := registry.Route{Host: edge.HAForwardHost, Account: release.OpsAccount, App: "shop", Pool: "ha", HA: true, Hibernate: true}
			x.Ingress(t, func(host string) (registry.Route, bool) { return rt, host == rt.Host }, "missing")
			bc := activator.Config{Bucket: fx.Bucket, Self: func() hafresh.Self { return owner }}
			b := &ingressAcquire{Service: activator.New(bc, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{Pools: []string{"ha"}}).ServedPools, Cfg: bc}, nil), bucket: fx.Bucket, prefix: prefix, proofs: hafresh.Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { return true, nil }, OwnerTerminated: func(string) (bool, error) { return kind == "expired foreign proven", nil }}}
			t.Cleanup(func() {
				b.Service.Shutdown(context.Background())
				if b.held != nil {
					_ = b.held.Release(context.Background())
				}
			})
			x.SetIngressReceiver(t, b)
			w := x.IngressRequest(t, http.MethodPost, rt.Host, "/", "one", false)
			want := 200
			if kind == "expired foreign unproven" {
				want = 503
			}
			if w.Code != want || b.acquires != 1 {
				t.Fatalf("receiver: status=%d acquires=%d body=%s", w.Code, b.acquires, w.Body.String())
			}
			ac, bcalls := x.IngressCounts()
			if ac != 0 || (want == 200 && bcalls != 1) || (want == 503 && bcalls != 0) {
				t.Fatalf("tenant calls=%d/%d", ac, bcalls)
			}
			if want == 200 {
				view, err := lease.ReadLock(t.Context(), fx.Bucket, prefix, "eu-west-1")
				if err != nil {
					t.Fatal(err)
				}
				o, ok := hafresh.ParseOwner(view.Lock.Owner)
				if !ok || o.Ref != "betty" {
					t.Fatalf("wrong acquirer: %+v", view)
				}
			}
		})
	}
}

// The visitor's country through the HA ingress (geoanswer.go, #962): the
// ingress, which holds no row, sends the geo path to the holder over a
// signed hop carrying its own lookup, and the holder answers from it
// without looking the visitor up or reaching either app.
func TestHAIngressGeoAnswerIsTheIngresss(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	prefix := activator.HibernatePrefix("", edge.HAForwardHost)
	body, _ := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "betty", IID: "i-b"}, 7, true)})
	fx.PutLock(prefix, body)
	cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
	svc := activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	x := edge.NewHAForwardScene(t, svc)
	x.IngressPools(t, "holder")
	store := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Host: edge.HAForwardHost, Slug: "ha", App: "shop", Account: release.OpsAccount, Channel: "stable", Region: "", Pool: "ha", HA: true}
	if err := provision.PutManifest(t.Context(), store, rec.Account, rec.App, provision.Manifest{Schema: 1, App: rec.App, Domain: "forward.test"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
		t.Fatal(err)
	}
	v := provision.NewRecordView(store, release.NewChangeWatch(store))
	if err := v.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	routes, err := v.Snapshot().HAIngressRoutes("")
	if err != nil {
		t.Fatal(err)
	}
	x.Ingress(t, func(host string) (registry.Route, bool) { rt, ok := routes[host]; return rt, ok }, "missing")
	lookups := x.SpyGeo("SE")
	code, got, cc := x.IngressGeo(t, edge.HAForwardHost, "81.2.69.142")
	if code != 200 || got != `{"country":"SE","source":"TestDB-SE"}` || cc != "no-store, private" {
		t.Fatalf("HA ingress geo = %d %q Cache-Control %q", code, got, cc)
	}
	if ingress, holder := lookups(); ingress != 1 || holder != 0 {
		t.Fatalf("lookups ingress=%d holder=%d, want 1 and 0", ingress, holder)
	}
	if a, b := x.IngressCounts(); a != 0 || b != 0 {
		t.Fatalf("app deliveries ingress=%d holder=%d, want none", a, b)
	}
}
