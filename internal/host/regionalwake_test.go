package host

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/release"
)

// TestRegionalNameWakesItsSleepingTarget (#447, plan review focus 1),
// production-wired as TestPlatformAliasWakesItsSleepingInstance is: a real
// edge over a real activator and registry, the regional row derived by the
// agent's own alias pass. A request for the regional name to a box whose
// bound target is hibernating wakes the target through the target's own
// wake path (one start, keyed on the target's host) and is served, and the
// app sees the name the browser asked for.
func TestRegionalNameWakesItsSleepingTarget(t *testing.T) {
	const (
		target = "shop-ie.example.net"
		apex   = "shop.example.com"
	)
	reg, inst, svc, _ := wakeFixture(t, target, time.Hour, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "awake")
	})
	if err := reg.SetProvisioned(target, true); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	// wakeFixture's instance is account bab, app app.
	claim := domains.Claim{
		Schema: 2, Host: apex, Account: "bab", App: "app", Route: target,
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []domains.Placement{{Region: "", Host: target}, {Region: "uk", Host: "shop-uk.example.net"}},
	}
	if changed, err := domains.SetClaimPlacements(ctx, s, claim, nil, ""); err != nil || !changed {
		t.Fatalf("SetClaimPlacements: changed=%v err=%v", changed, err)
	}
	if err := aliasPassReporting(ctx, s, reg, nil, newAssetAuthority(nil), ""); err != nil {
		t.Fatalf("alias pass: %v", err)
	}
	rows, err := reg.ListRegional()
	if err != nil || len(rows) != 1 || rows[0].Host != apex || rows[0].Target != target {
		t.Fatalf("regional rows = %+v (%v), want %s bound to %s", rows, err, apex, target)
	}

	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(e)
	defer server.Close()
	get := func(host string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodGet, server.URL+"/", nil)
		r.Host = host
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if inst.running() || svc.Owns(target) || inst.startCount() != 0 {
		t.Fatal("the target is supposed to start asleep")
	}
	if code, body := get(apex); code != http.StatusOK || body != "awake" {
		t.Fatalf("regional name: %d %q, want 200 awake", code, body)
	}
	if !svc.Owns(target) || inst.startCount() != 1 {
		t.Fatalf("after the regional name: owns %v, starts %d, want the target's own wake", svc.Owns(target), inst.startCount())
	}
	// The target's own host shares that one wake.
	if code, body := get(target); code != http.StatusOK || body != "awake" || inst.startCount() != 1 {
		t.Fatalf("target: %d %q, starts %d", code, body, inst.startCount())
	}
	if served := inst.served(); len(served) == 0 || served[0].Host != apex {
		t.Errorf("first request reached the app with Host %v, want %s", served, apex)
	}
}
