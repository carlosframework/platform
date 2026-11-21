package edge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type ingressForwarder struct{ *fwAct }

func (*ingressForwarder) LocalEligible(registry.Route) bool { return false }

func TestHAIngressNoHopReplay(t *testing.T) {
	act := &ingressForwarder{&fwAct{target: "betty"}}
	x := newFwScene(t, fwOpts{aAct: act})
	rt := registry.Route{Host: fwHost, Account: "abc", App: "shop", Pool: "ha", HA: true, Hibernate: true}
	x.a.edge.SetHAIngressLookup(func(host string) (registry.Route, bool) { return rt, host == fwHost })
	if err := x.a.reg.Delete(fwHost); err != nil {
		t.Fatal(err)
	}
	if err := x.a.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, "https://"+fwHost+"/", strings.NewReader("one delivery"))
	resp, err := x.a.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || x.aApp.n.Load() != 0 || x.bApp.n.Load() != 1 || act.asked.Load() != 1 || x.bAct.asked.Load() != 0 {
		t.Fatalf("status=%d delivered=%d/%d asked=%d/%d", resp.StatusCode, x.aApp.n.Load(), x.bApp.n.Load(), act.asked.Load(), x.bAct.asked.Load())
	}
	a, b := x.take(t, fwHost)
	if a.use.Requests != 0 || b.use.Requests != 1 || len(a.resp) != 0 || len(b.resp) != 1 {
		t.Fatalf("accounting owners: %+v / %+v", a, b)
	}
	req = httptest.NewRequest(http.MethodPost, "https://"+fwHost+"/", strings.NewReader("no replay"))
	req = req.WithContext(context.WithValue(req.Context(), hopVerifiedKey{}, true))
	w := httptest.NewRecorder()
	x.a.edge.ServeHTTP(w, req)
	if w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get(holderHeader) != "none" || act.asked.Load() != 1 || x.bApp.n.Load() != 1 {
		t.Fatalf("verified hop: %d %v", w.Code, w.Header())
	}
}

func TestHAIngressMetadataCannotGrantLocalAuthority(t *testing.T) {
	for _, kind := range []string{"failed refresh", "manifest error", "stale plus valid body"} {
		t.Run("eligible holder/"+kind, func(t *testing.T) {
			x := newFwScene(t, fwOpts{aAct: &fwAct{}})
			row, err := x.a.reg.Get(fwHost)
			if err != nil {
				t.Fatal(err)
			}
			row.Pool = "ha"
			if err := x.a.reg.Upsert(*row); err != nil {
				t.Fatal(err)
			}
			if err := x.a.edge.Reload(); err != nil {
				t.Fatal(err)
			}
			store := release.NewDirStore(t.TempDir())
			rec := provision.Record{Schema: 1, Host: fwHost, Slug: "ha", Account: row.Account, App: row.App, Channel: "stable", Pool: "ha", HA: true}
			if err := provision.PutManifest(t.Context(), store, rec.Account, rec.App, provision.Manifest{Schema: 1, App: rec.App, Domain: "forward.test"}); err != nil {
				t.Fatal(err)
			}
			records := []provision.Record{rec}
			switch kind {
			case "manifest error":
				key := provision.ManifestKey(rec.Account, rec.App)
				_, etag, err := store.Get(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.Put(t.Context(), key, []byte("invalid json"), etag); err != nil {
					t.Fatal(err)
				}
			case "stale plus valid body":
				retired := rec
				retired.Retired, retired.App = true, "old"
				records = append(records, retired)
			}
			routes, projectionErr := provision.HAIngressRoutesFromRecords(t.Context(), store, records, "")
			if kind == "failed refresh" || projectionErr != nil {
				routes = map[string]registry.Route{fwHost: {}}
			}
			x.a.edge.SetHAIngressLookup(func(h string) (registry.Route, bool) { rt, ok := routes[h]; return rt, ok })
			w := httptest.NewRecorder()
			x.a.edge.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/", nil))
			if w.Code != 200 || x.aApp.n.Load() != 1 || x.bApp.n.Load() != 0 {
				t.Fatalf("eligible holder: status=%d local=%d remote=%d body=%s", w.Code, x.aApp.n.Load(), x.bApp.n.Load(), w.Body.String())
			}
		})
	}
	for _, kind := range []string{"absent projection", "failed projection", "held row", "import row", "alias", "alias wrong account", "alias wrong lifetime", "held name", "regional", "foreign regional", "exact before catchall"} {
		t.Run(kind, func(t *testing.T) {
			act := &ingressForwarder{&fwAct{target: "betty"}}
			x := newFwScene(t, fwOpts{aAct: act})
			rt := registry.Route{Host: fwHost, Account: "abc", App: "shop", Pool: "ha", HA: true, Hibernate: true}
			routes := map[string]registry.Route{fwHost: rt}
			host := fwHost
			switch kind {
			case "exact before catchall":
				if err := x.a.reg.Delete(fwHost); err != nil {
					t.Fatal(err)
				}
				if err := x.a.reg.Upsert(registry.Route{Host: "*.forward.test", Account: "other", App: "other", Addr: x.aApp.srv.Listener.Addr().String(), Status: "ready"}); err != nil {
					t.Fatal(err)
				}
			case "absent projection":
				routes = nil
			case "failed projection":
				routes[fwHost] = registry.Route{}
			case "held row", "import row":
				row, _ := x.a.reg.Get(fwHost)
				if kind == "held row" {
					row.Status = "moving"
					row.HoldOp = "test-hold"
				} else {
					row.ImportGate = "importing"
					if err := x.a.reg.Delete(fwHost); err != nil {
						t.Fatal(err)
					}
				}
				if err := x.a.reg.Upsert(*row); err != nil {
					t.Fatal(err)
				}
			case "alias", "alias wrong account", "alias wrong lifetime", "held name":
				host = fwLegacyHost
				if err := x.a.reg.Delete(host); err != nil {
					t.Fatal(err)
				}
				if err := x.b.reg.Delete(host); err != nil {
					t.Fatal(err)
				}
				if err := x.b.reg.UpsertAlias(registry.RouteAlias{Alias: host, Host: fwHost, Account: rt.Account, App: rt.App}); err != nil {
					t.Fatal(err)
				}
				if err := x.b.edge.Reload(); err != nil {
					t.Fatal(err)
				}
				for _, ref := range []string{"annie", "carol"} {
					putJSON(t, x.seed, "control/edges/"+ref+".json", fmt.Sprintf(`{"v":1,"box":%q,"eip":"127.0.0.2","data_bucket":"bkt","secrets_key_fp":"fp","hosts":{}}`, ref))
				}
				acct := "abc"
				seq := 0
				role := "home"
				admitted := true
				if kind == "alias wrong account" {
					acct = "other"
				}
				if kind == "alias wrong lifetime" {
					seq = 7
				}
				if kind == "held name" {
					admitted = false
				}
				putJSON(t, x.seed, "control/edges/betty.json", fmt.Sprintf(`{"v":1,"box":"betty","eip":"127.0.0.3","data_bucket":"bkt","secrets_key_fp":"fp","box_role":"serve","admitted":%t,"drained":false,"hosts":{%q:{"role":%q,"alias":true,"account":%q,"app":"shop","target_host":%q,"incarnation":%d}}}`, admitted, host, role, acct, fwHost, seq))
				x.converge(t)
			case "regional", "foreign regional":
				host = fwLegacyHost
				routes[host] = rt
				if kind == "foreign regional" {
					routes[host] = registry.Route{}
				}
				if err := x.a.reg.Delete(host); err != nil {
					t.Fatal(err)
				}
				if err := x.a.reg.Delete(fwHost); err != nil {
					t.Fatal(err)
				}
				if err := x.a.reg.ReplaceRegionalSet(host, []registry.RegionalDomain{{Host: host, Account: rt.Account, App: rt.App}}); err != nil {
					t.Fatal(err)
				}
				// The receiver's ordinary alias proves the signed delivery target;
				// regional receive eligibility itself is checked below.
				if err := x.b.reg.Delete(host); err != nil {
					t.Fatal(err)
				}
				if err := x.b.reg.UpsertAlias(registry.RouteAlias{Alias: host, Host: fwHost, Account: rt.Account, App: rt.App}); err != nil {
					t.Fatal(err)
				}
				if err := x.b.edge.Reload(); err != nil {
					t.Fatal(err)
				}
			}
			x.a.edge.SetHAIngressLookup(func(host string) (registry.Route, bool) { rt, ok := routes[host]; return rt, ok })
			if err := x.a.edge.Reload(); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			x.a.edge.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil))
			want := 503
			if kind == "alias" || kind == "regional" || kind == "exact before catchall" {
				want = 200
			}
			if w.Code != want || x.aApp.n.Load() != 0 {
				t.Fatalf("%s: %d %s local=%d", kind, w.Code, w.Body.String(), x.aApp.n.Load())
			}
			if want == 503 && act.asked.Load() != 0 {
				t.Fatalf("refused evidence asked forwarder %d times", act.asked.Load())
			}
		})
	}
}

func TestHAIngressRegionalReceiver(t *testing.T) {
	for _, projection := range []string{"usable", "incomplete alias pass", "alias-pass error", "failed refresh", "unknown", "non-HA"} {
		for _, eligible := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/eligible=%v", projection, eligible), func(t *testing.T) {
				a := &ingressForwarder{&fwAct{target: "betty"}}
				x := newFwScene(t, fwOpts{aAct: a})
				host := fwLegacyHost
				rt := registry.Route{Host: fwHost, Account: "abc", App: "shop", HA: true, Pool: "ha"}
				lookup := func(h string) (registry.Route, bool) { return rt, h == host || h == rt.Host }
				for _, box := range []*backhaulEdge{x.a, x.b} {
					if err := box.reg.Delete(host); err != nil {
						t.Fatal(err)
					}
					if err := box.reg.Delete(fwHost); err != nil {
						t.Fatal(err)
					}
					box.edge.SetHAIngressLookup(lookup)
				}
				backend := rgSocketBackend(t, shortSockDir(t), "regional receiver")
				row := rt
				row.Socket = backend.sock
				row.Kind = "instance"
				row.Status = "ready"
				row.Hibernate = true
				row.Provisioned = true
				if err := x.b.reg.Upsert(row); err != nil {
					t.Fatal(err)
				}
				if !eligible {
					x.b.edge.act = &ingressForwarder{&fwAct{target: "annie"}}
				}
				for _, box := range []*backhaulEdge{x.a, x.b} {
					target := ""
					if box == x.b {
						target = rt.Host
					}
					if err := box.reg.ReplaceRegionalSet(host, []registry.RegionalDomain{{Host: host, Target: target, Account: rt.Account, App: rt.App}}); err != nil {
						t.Fatal(err)
					}
					if err := box.edge.Reload(); err != nil {
						t.Fatal(err)
					}
				}
				x.b.edge.SetHAIngressLookup(func(h string) (registry.Route, bool) {
					if h != host && h != rt.Host {
						return registry.Route{}, false
					}
					switch projection {
					case "incomplete alias pass", "alias-pass error":
						if h == host {
							return registry.Route{}, true
						}
					case "failed refresh":
						return registry.Route{}, true
					case "unknown":
						return registry.Route{}, false
					case "non-HA":
						other := rt
						other.HA = false
						return other, true
					}
					return rt, true
				})
				if eligible {
					w := httptest.NewRecorder()
					x.b.edge.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil))
					if w.Code != 200 || w.Body.String() != "regional receiver" {
						t.Fatalf("local regional holder: %d %s", w.Code, w.Body.String())
					}
					w = httptest.NewRecorder()
					x.b.edge.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+host+"/platform-held?ref=none", nil))
					if w.Code != 503 || w.Header().Get("Retry-After") != "1" || w.Header().Get(holderHeader) != "none" {
						t.Fatalf("activator refusal bypassed: %d %v", w.Code, w.Header())
					}
				}
				w := httptest.NewRecorder()
				x.a.edge.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "https://"+host+"/", strings.NewReader("once")))
				if eligible {
					if w.Code != 200 || w.Body.String() != "regional receiver" {
						t.Fatalf("regional receiver: %d %s", w.Code, w.Body.String())
					}
				} else if projection == "unknown" {
					if w.Code != 503 || w.Header().Get("Retry-After") != "2" {
						t.Fatalf("unknown regional receiver: %d %v", w.Code, w.Header())
					}
				} else if w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get(holderHeader) != "none" {
					t.Fatalf("ineligible receiver: %d %v", w.Code, w.Header())
				}
				if a.asked.Load() != 1 || x.bAct.asked.Load() != 0 {
					t.Fatal("regional request reforwarded")
				}
			})
		}
	}
}

func TestPoolGateCannotFallBackLocal(t *testing.T) {
	for _, kind := range []string{"forward", "static", "unit", "non-hibernating", "tunnel", "platform-alias", "managed"} {
		t.Run(kind, func(t *testing.T) {
			x := newFwScene(t, fwOpts{aAct: &ingressForwarder{&fwAct{}}})
			up := upstream{route: registry.Route{Host: fwHost, Kind: "instance"}, hibernating: true}
			switch kind {
			case "forward":
				up.route.Kind = registry.KindForward
			case "static":
				up.route.Kind, up.hibernating = "static", false
			case "unit":
				up.route.Backing, up.hibernating = "unit", false
			case "non-hibernating":
				up.hibernating = false
			case "tunnel":
				up.viaTunnel = true
			case "platform-alias":
				up.platformAlias = true
			}
			w := httptest.NewRecorder()
			handled := x.a.edge.routeHAIngress(w, httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/", nil), fwHost, fwHost, up, true)
			if handled != (kind == "managed") {
				t.Fatalf("handled=%v status=%d", handled, w.Code)
			}
			if kind == "managed" && w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d", w.Code)
			}
		})
	}
}

func TestHAIngressZeroProjectionPreservesUnmanagedUpstream(t *testing.T) {
	for _, kind := range []string{"forward", "static", "unit", "non-hibernating", "tunnel", "platform-alias", "managed"} {
		t.Run(kind, func(t *testing.T) {
			x := newFwScene(t, fwOpts{aAct: &ingressForwarder{&fwAct{}}})
			x.a.edge.SetHAIngressLookup(func(string) (registry.Route, bool) { return registry.Route{}, true })
			up := upstream{route: registry.Route{Host: fwHost, Kind: "instance", Hibernate: true, Provisioned: true}, hibernating: true}
			switch kind {
			case "forward":
				up.route.Kind = registry.KindForward
			case "static":
				up.route.Kind, up.hibernating = "static", false
			case "unit":
				up.route.Backing, up.route.Hibernate, up.hibernating = "unit", false, false
			case "non-hibernating":
				up.route.Hibernate, up.hibernating = false, false
			case "tunnel":
				up.viaTunnel = true
			case "platform-alias":
				up.platformAlias = true
			}
			w := httptest.NewRecorder()
			handled := x.a.edge.routeHAIngress(w, httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/", nil), fwHost, fwHost, up, true)
			if handled != (kind == "managed") {
				t.Fatalf("handled=%v status=%d", handled, w.Code)
			}
		})
	}
}
