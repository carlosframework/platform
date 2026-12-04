package domains_test

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

// #1516: an instance catch-all name is born unstamped, and before this
// nothing looked at it until the domains loop's next five-minute tick.
// StampHealthHosts is the early stamp: the named aliases only, by
// StampHealth's own rules.

func TestStampHealthHostsStampsOnlyTheNamedAliases(t *testing.T) {
	reg := regWithAlias(t, "new.patrix.site")
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "other.example.com", Host: "app.acct.oncarlos.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	var calls []string
	cfg := freshCfg(pointingAt, pointingAt, &calls)
	retained := false
	cfg.FreshRetain = func([]string) { retained = true }

	settled, changed, err := domains.StampHealthHosts(context.Background(), reg, cfg, []string{"New.Patrix.Site."})
	if err != nil {
		t.Fatal(err)
	}
	if got := aliasStatus(t, reg, "new.patrix.site"); got != "pointing" {
		t.Fatalf("named alias dns_status = %q, want pointing", got)
	}
	if got := aliasRow(t, reg, "other.example.com"); got.DNSStatus != "" || got.DNSCheckedAt != 0 {
		t.Fatalf("an alias not named was stamped: %+v", got)
	}
	if got := mustGet(t, reg, "app.acct.oncarlos.test"); got.DNSCheckedAt != 0 {
		t.Fatalf("a route was stamped: %+v", got)
	}
	if len(calls) != 1 || calls[0] != "new.patrix.site" {
		t.Fatalf("fresh lookups = %v, want [new.patrix.site]", calls)
	}
	// Retaining only the named names would drop the resolver's memory of
	// every other name the box carries.
	if retained {
		t.Fatal("a host-scoped stamp handed its names to FreshRetain")
	}
	if !changed {
		t.Fatal("the verdict moved from none to pointing, but changed is false")
	}
	if len(settled) != 0 {
		t.Fatalf("settled = %v with no certificate yet, want none", settled)
	}

	// Nothing moves on a second look: not changed, still not settled.
	settled, changed, err = domains.StampHealthHosts(context.Background(), reg, cfg, []string{"new.patrix.site"})
	if err != nil {
		t.Fatal(err)
	}
	if changed || len(settled) != 0 {
		t.Fatalf("second look: settled %v changed %v, want none and false", settled, changed)
	}
}

func TestStampHealthHostsSettlesOnACertificate(t *testing.T) {
	reg := regWithAlias(t, "new.patrix.site")
	var calls []string
	cfg := freshCfg(pointingAt, pointingAt, &calls)
	cfg.AcmeDir = t.TempDir()
	writeCertBundle(t, cfg.AcmeDir, "new.patrix.site", time.Unix(5000, 0).Add(90*24*time.Hour))

	settled, changed, err := domains.StampHealthHosts(context.Background(), reg, cfg, []string{"new.patrix.site", "gone.patrix.site"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("changed is false")
	}
	want := map[string]bool{"new.patrix.site": true, "gone.patrix.site": true}
	if len(settled) != 2 || !want[settled[0]] || !want[settled[1]] {
		t.Fatalf("settled = %v, want the pointing name with a certificate and the name with no row", settled)
	}
}

// A name whose record is missing is stamped "" with its check time, so the
// console tells the customer, and it stays watched.
func TestStampHealthHostsRecordMissing(t *testing.T) {
	reg := regWithAlias(t, "new.patrix.site")
	var calls []string
	cfg := freshCfg(nxdomain, nxdomain, &calls)
	settled, changed, err := domains.StampHealthHosts(context.Background(), reg, cfg, []string{"new.patrix.site"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("never checked to checked is a change the console must hear")
	}
	if got := aliasRow(t, reg, "new.patrix.site"); got.DNSStatus != "" || got.DNSCheckedAt == 0 {
		t.Fatalf("row = %+v, want an authoritative \"\" with its check time", got)
	}
	if len(settled) != 0 {
		t.Fatalf("settled = %v, want none", settled)
	}
}

func TestStampHealthHostsInertWithoutNames(t *testing.T) {
	reg := regWithAlias(t, "new.patrix.site")
	var calls []string
	settled, changed, err := domains.StampHealthHosts(context.Background(), reg, freshCfg(pointingAt, pointingAt, &calls), nil)
	if err != nil || changed || settled != nil || len(calls) != 0 {
		t.Fatalf("no names: settled %v changed %v err %v lookups %v", settled, changed, err, calls)
	}
}
