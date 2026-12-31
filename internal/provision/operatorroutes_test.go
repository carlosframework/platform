package provision

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

// The operator has an instance record of an app, and a customer ships one of
// the same name and one of another. Both names are assigned to the customer,
// which is for imports. This pass and the domains pass, run in turn, leave the
// record's route and the operator's own alone.
func TestARecordsRouteSettlesBesideACustomersApp(t *testing.T) {
	s := dirStore(t)
	sqid := writeAccountManifest(t, s, acctID, "Shop")
	if err := PutManifest(ctx, s, domains.OpsSqid, "shop", Manifest{Schema: 1, App: "shop", Domain: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	const inst, filed, only = "one.shop.example.com", "www.example.com", "derby.example.com"
	if err := CreateRecord(ctx, s, Record{Schema: 1, Host: inst, Slug: "one", App: "shop", Account: domains.OpsSqid,
		Region: "ie", Channel: "stable", CreatedAt: time.Unix(1753900000, 0)}); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"shop", "derby"} {
		if _, err := s.Put(ctx, "apps/"+sqid+"/"+app+"/channels/stable.json", []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`{"v":1,"names":{"shop":{"account":%[1]q,"app":"shop"},"derby":{"account":%[1]q,"app":"derby"}}}`, sqid)
	if _, err := s.Put(ctx, seeds.LegacyOwnersKey, []byte(body), ""); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t, registry.Route{Host: filed, Kind: "service", App: "shop", Account: domains.OpsSqid, Status: "ready", Addr: "127.0.0.1:9"},
		registry.Route{Host: only, Kind: "service", App: "derby", Account: domains.OpsSqid, Status: "ready", Addr: "127.0.0.1:9"})
	var first *registry.Route
	for turn := 1; turn <= 3; turn++ {
		reconcileOnce(t, s, reg, ReconcileConfig{Region: "ie", DataDir: "/data"})
		if err := domains.Reconcile(ctx, s, reg, domains.Config{AppsDomain: "oncarlos.test"}); err != nil {
			t.Fatal(err)
		}
		got, err := reg.Get(inst)
		if err != nil || got == nil || got.Account != domains.OpsSqid {
			t.Fatalf("turn %d: the record's route: %+v %v, want it in the record's account", turn, got, err)
		}
		if first == nil {
			first = got
		} else if !reflect.DeepEqual(got, first) {
			t.Fatalf("turn %d: the record's route changed: %+v, was %+v", turn, got, first)
		}
		for _, host := range []string{filed, only} {
			if got, err := reg.Get(host); err != nil || got == nil || got.Account != domains.OpsSqid {
				t.Fatalf("turn %d: the filed route: %+v %v, want the operator's", turn, got, err)
			}
		}
	}
}
