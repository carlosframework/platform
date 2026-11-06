package host

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func TestAdmissionBootingKeepsLegacyRows(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	for _, host := range []string{"shop.example.com", "*.parent.example.com"} {
		if err := reg.Upsert(registry.Route{Host: host, Account: "acct", App: "shop", Kind: "service", Addr: "127.0.0.1:1", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "alias.example.net", Host: "shop.example.com", Account: "acct", App: "shop", DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	ident := edgesFile{Box: "box"}
	var legacy, booting []byte
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &legacy); err != nil {
		t.Fatal(err)
	}
	var fixture edgesFile
	if err := json.Unmarshal(legacy, &fixture); err != nil || len(fixture.Hosts) != 3 || !fixture.Hosts["alias.example.net"].Alias {
		t.Fatalf("fixture lacks routes and alias: %s (%v)", legacy, err)
	}
	a := newFixedAdmission(admissionEnv, admissionHealth())
	ident.RoleSource = a
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.1", &booting); err != nil {
		t.Fatal(err)
	}
	stripped := bytes.Replace(booting, []byte(`"box_role":"booting","admitted":false,"drained":false,`), nil, 1)
	if !bytes.Equal(legacy, stripped) {
		t.Errorf("booting changed legacy publication beyond admission fields:\nlegacy: %s\nbooting: %s", legacy, booting)
	}
	body, _, err := s.Get(ctx, edgesFileKey("box"))
	if err != nil {
		t.Fatal(err)
	}
	var published struct{ Hosts json.RawMessage }
	var before struct{ Hosts json.RawMessage }
	if err := json.Unmarshal(body, &published); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(legacy, &before); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(published.Hosts, before.Hosts) {
		t.Errorf("stored booting route/alias rows differ from legacy: %s", published.Hosts)
	}

	svc := activator.New(activator.Config{}, nil, nil)
	opt := wireAgentAdmission(a, svc, &activator.ExecBackend{ServedPools: testSharedPoolEvidence}, nil)
	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	opt(e)
	for _, host := range []string{"shop.example.com", "alias.example.net", "child.parent.example.com"} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("GET", "https://"+host+"/", nil))
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "10" || w.Header().Get("X-Carlos-Holder") != "" || w.Body.String() != "This service is starting. Try again later.\n" {
			t.Errorf("local booting response for %s: %d %v %q", host, w.Code, w.Header(), w.Body.String())
		}
	}

	peer := edgesTestRegistry(t)
	claim := domains.Claim{Schema: 1, Host: "parent.example.com", Account: "other", App: "other", Route: "other.example.net", Wildcard: true, Catchall: true}
	if err := peer.Upsert(registry.Route{Host: claim.Route, Account: claim.Account, App: claim.App, Kind: "service", Addr: "127.0.0.1:1", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	cb, err := json.Marshal(claim)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, domains.ClaimKey(claim.Host), cb, ""); err != nil {
		t.Fatal(err)
	}
	if err := domains.ReconcileAliases(ctx, s, peer, time.Now, nil, nil); err != nil {
		t.Fatal(err)
	}
	aliases, err := peer.ListAliases()
	if err != nil || len(aliases) != 2 {
		t.Fatalf("peer fixture lacks apex and catch-all: %v %v", aliases, err)
	}
	if err := status.WriteBox(ctx, s, status.Box{Label: "box", GeneratedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	routes, complete := edgesfile.DeploymentRoutesComplete(ctx, s, time.Now())
	if !complete || !routes["shop.example.com"] || !routes["*.parent.example.com"] || routes["alias.example.net"] {
		t.Errorf("booting route authority changed: %v complete=%t", routes, complete)
	}
	if err := domains.ReconcileAliases(ctx, s, peer, time.Now, routes, nil); err != nil {
		t.Fatal(err)
	}
	aliases, err = peer.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range aliases {
		if alias.Alias == "*.parent.example.com" {
			t.Error("peer retained another account's catch-all over the booting box's published route")
		}
	}
	peerEdge, err := edge.New(peer, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	peerEdge.ServeHTTP(w, httptest.NewRequest("GET", "https://child.parent.example.com/", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("peer took booting wildcard route: %d %q", w.Code, w.Body.String())
	}
}
