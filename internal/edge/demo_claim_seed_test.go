package edge

import (
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
	"net/http"
	"testing"
)

func TestDemoClaimSeedGate(t *testing.T) {
	srv, back := newGateBackend(t, "snapshot app", "public, max-age=60")
	reg := openReg(t)
	token, hash, _ := seeds.NewVerifyToken()
	id, _ := seeds.NewID()
	claim, _ := demobuild.NewJobID()
	rt := registry.Route{Host: gateHost, Kind: "instance", Addr: srv.Listener.Addr().String(), App: "shop", Account: "bbw", Status: "ready", ImportGate: hash, SeedSource: seeds.RowSeed{ID: id, Kind: seeds.KindDemoClaim, ClaimID: claim, State: seeds.StatePlaced}.Encode()}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, reg, gateAliasHost, gateHost)
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	targetSrv, _ := newGateBackend(t, "other app", "")
	if err := reg.Upsert(registry.Route{Host: "target.example.com", Kind: "service", Addr: targetSrv.Listener.Addr().String(), App: "shop", Account: "bbw", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	upsertPath(t, reg, gateHost, "other", "target.example.com")
	upsertPath(t, reg, "target.example.com", "claim", gateHost)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct{ host, path string }{{gateHost, "/other"}, {"target.example.com", "/claim"}} {
		if r := gateDo(e, http.MethodGet, p.host, p.path, token); r.Code != 503 {
			t.Fatalf("path escaped gate: %d", r.Code)
		}
	}

	for _, c := range []struct{ name, host, method, token string }{
		{"GETWithoutToken", gateHost, http.MethodGet, ""}, {"POST", gateHost, http.MethodPost, token}, {"alias", gateAliasHost, http.MethodGet, token},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := gateDo(e, c.method, c.host, "/up", c.token)
			if r.Code != 503 {
				t.Fatalf("code %d", r.Code)
			}
		})
	}
	if n, _ := back.seen(); n != 0 {
		t.Fatal("gate reached app")
	}
	for range 2 {
		if r := gateDo(e, http.MethodGet, gateHost, "/up", token); r.Code != 200 || r.Body.String() != "snapshot app" {
			t.Fatalf("verify: %d %s", r.Code, r.Body)
		}
	}
	if n, h := back.seen(); n != 2 || len(h) != 0 {
		t.Fatalf("cache or token leak: %d %v", n, h)
	}
}
