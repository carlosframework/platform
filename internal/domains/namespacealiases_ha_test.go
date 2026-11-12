package domains_test

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestNamespaceHAIngress (account subdomains spec §4.4, brief rule 3): an HA
// instance is not a local route on any box, so its derived name rides the
// HA ingress projection instead of a registry row. The projection is built
// by provision.HAIngressRoutesFromRecords, the production builder, whose
// entries carry neither Provisioned nor Platform. A zeroed entry (a retired
// record: evidence refuses forwarding) keeps its derived name present but
// unavailable, and an exact claim on a derived name wins over it.
func TestNamespaceHAIngress(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	if _, created, err := domains.AttachAccountNamespace(ctx, s, "harbour", "apps.test", "bdq", "2026-11-11T00:00:00Z", "ops@example.com"); err != nil || !created {
		t.Fatalf("hold: %v %v", created, err)
	}
	if err := provision.PutManifest(ctx, s, "bdq", "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "bdq.apps.test"}); err != nil {
		t.Fatal(err)
	}
	rec := func(slug string) provision.Record {
		return provision.Record{Schema: 1, Host: slug + ".bdq.apps.test", Slug: slug, Account: "bdq", App: "shop", Channel: "stable", Pool: "ha", HA: true}
	}
	live, api, old := rec("live"), rec("api"), rec("old")
	old.Retired = true
	other := provision.Record{Schema: 1, Host: "live.bcd.apps.test", Slug: "live", Account: "bcd", App: "shop", Channel: "stable", Pool: "ha", HA: true}
	if err := provision.PutManifest(ctx, s, "bcd", "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "bcd.apps.test"}); err != nil {
		t.Fatal(err)
	}
	routes, err := provision.HAIngressRoutesFromRecords(ctx, s, []provision.Record{live, api, old, other}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt := routes[live.Host]; !rt.HA || rt.Host != live.Host || rt.Provisioned || rt.Platform {
		t.Fatalf("setup: live entry = %+v; want an HA entry with neither Provisioned nor Platform", rt)
	}
	if rt, ok := routes[old.Host]; !ok || rt != (registry.Route{}) {
		t.Fatalf("setup: retired entry = %+v %v; want a zeroed entry", rt, ok)
	}
	// bcd claimed api.harbour: the listing alone reserves it.
	body := []byte(`{"schema":1,"host":"api.harbour.apps.test","account":"bcd","app":"other","route":"x.bcd.apps.test"}`)
	if _, err := s.Put(ctx, domains.ClaimKey("api.harbour.apps.test"), body, ""); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rep := domains.AliasReport{AppsDomain: "apps.test", HAIngressRoutes: routes}
	if err := domains.ReconcileAliasesReport(ctx, s, reg, time.Now, map[string]bool{}, &domains.ClaimCache{}, &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Complete {
		t.Fatal("pass incomplete")
	}
	if got, ok := rep.AliasIngress["live.harbour.apps.test"]; !ok || got != routes[live.Host] {
		t.Errorf("live.harbour = %+v %v; want the live entry %+v", got, ok, routes[live.Host])
	}
	if got, ok := rep.AliasIngress["old.harbour.apps.test"]; !ok || got != (registry.Route{}) {
		t.Errorf("old.harbour = %+v %v; want present and unavailable", got, ok)
	}
	if got, ok := rep.AliasIngress["api.harbour.apps.test"]; ok {
		t.Errorf("api.harbour = %+v; an exact claim on the name wins", got)
	}
	for name := range rep.AliasIngress {
		switch name {
		case "live.harbour.apps.test", "old.harbour.apps.test":
		default:
			t.Errorf("unexpected HA alias %s", name)
		}
	}
	if aliases, err := reg.ListAliases(); err != nil || len(aliases) != 0 {
		t.Errorf("registry aliases = %+v, %v; HA names are never registry rows", aliases, err)
	}
}
