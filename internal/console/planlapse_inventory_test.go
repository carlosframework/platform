package console

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
)

func at(h int) time.Time { return planNow.Add(time.Duration(h) * time.Hour).UTC() }

func lapseApp_(t *testing.T, fx *consoleFixture, acct *Account, app string, created time.Time) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(acct.ID, app, "owner@example.com", created); err != nil {
		t.Fatal(err)
	}
}

func lapseInstanceRec(t *testing.T, fx *consoleFixture, acct *Account, app, host string, created time.Time) {
	t.Helper()
	b, err := json.Marshal(provision.Record{Schema: 1, Host: host, Slug: app, App: app, Account: acct.Sqid, Channel: "stable", CreatedAt: created})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(acct.Sqid, app, host), b, ""); err != nil {
		t.Fatal(err)
	}
}

func lapseSidecarRec(t *testing.T, fx *consoleFixture, acct *Account, app, name string, created time.Time) string {
	t.Helper()
	host := provision.SidecarHost(name, app, acct.Sqid)
	b, err := json.Marshal(provision.SidecarRecord{Schema: 1, Name: name, Host: host, App: app, Account: acct.Sqid, Channel: "stable", CreatedAt: created})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), provision.SidecarRecordKey(acct.Sqid, app, name), b, ""); err != nil {
		t.Fatal(err)
	}
	return host
}

func lapseClaim(t *testing.T, fx *consoleFixture, acct *Account, app, host string, catchall bool, created time.Time) {
	t.Helper()
	b, err := json.Marshal(domains.Claim{Schema: 1, Host: host, Account: acct.Sqid, App: app, Route: "r." + app,
		CreatedAt: created.Format(time.RFC3339), Wildcard: catchall, Catchall: catchall})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), domains.ClaimKey(host), b, ""); err != nil {
		t.Fatal(err)
	}
}

func th(kind, app, ref string, h int) lapseThing {
	return lapseThing{Kind: kind, App: app, Ref: ref, CreatedAt: at(h)}
}

func refsOf(things []lapseThing) []string {
	var out []string
	for _, x := range things {
		out = append(out, x.Ref)
	}
	slices.Sort(out)
	return out
}

func sampleThings() []lapseThing {
	return []lapseThing{
		th(lapseApp, "a", "a", 1), th(lapseInstance, "a", "a1.example.com", 2), th(lapseApp, "b", "b", 3),
		th(lapseInstance, "b", "b1.example.com", 4), th(lapseInstance, "a", "a2.example.com", 5),
	}
}

// sampleThings takes three places: a with two instances, b with one.
func TestChooseOffNewestFirst(t *testing.T) {
	got := refsOf(chooseOff(sampleThings(), 2))
	if want := []string{"a2.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("off = %v, want %v", got, want)
	}
}

// The keep page saves an instance with its app.
func TestChooseOffKeepWins(t *testing.T) {
	things := sampleThings()
	things[2].Keep, things[3].Keep = true, true // b, b1
	got := refsOf(chooseOff(things, 1))
	if want := []string{"a", "a1.example.com", "a2.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("off = %v, want %v", got, want)
	}
}

func TestChooseOffKeepWinsBetweenInstances(t *testing.T) {
	things := sampleThings()
	things[0].Keep, things[4].Keep = true, true // a, a2
	got := refsOf(chooseOff(things, 1))
	if want := []string{"a1.example.com", "b", "b1.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("off = %v, want %v (stays a, a2)", got, want)
	}
}

// An instance kept without its app (saved before the two went together)
// still keeps it.
func TestChooseOffKeepImpliesTheApp(t *testing.T) {
	things := sampleThings()
	things[4].Keep = true // a2
	got := refsOf(chooseOff(things, 2))
	if slices.Contains(got, "a") || slices.Contains(got, "a2.example.com") {
		t.Fatalf("off = %v, want a and a2 on", got)
	}
}

func TestChooseOffUnderTheCapIsNothing(t *testing.T) {
	if got := chooseOff(sampleThings(), 3); got != nil {
		t.Fatalf("at the cap: %v", got)
	}
	if got := chooseOff(sampleThings(), 9); got != nil {
		t.Fatalf("under the cap: %v", got)
	}
	if got := chooseOff(sampleThings(), 0); got != nil {
		t.Fatalf("no cap: %v", got)
	}
}

func TestSidecarsOffPerApp(t *testing.T) {
	sc := []lapseThing{
		th(lapseSidecar, "a", "w1", 1), th(lapseSidecar, "a", "w2", 2), th(lapseSidecar, "a", "w3", 3),
		th(lapseSidecar, "b", "v1", 4),
	}
	if got, want := refsOf(sidecarsOff(sc, 1)), []string{"w2", "w3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("off = %v, want %v", got, want)
	}
	sc[2].Keep = true
	if got, want := refsOf(sidecarsOff(sc, 1)), []string{"w1", "w2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keeping the newest: off = %v, want %v", got, want)
	}
	if got := sidecarsOff(sc, 0); got != nil {
		t.Fatalf("no cap: %v", got)
	}
}

func TestLapseHostsExpandsAppsAndCatchalls(t *testing.T) {
	inv := &lapseInventory{
		Things: append(sampleThings(), th(lapseInstance, "b", "B2.example.com", 6)),
		Sidecars: []lapseThing{
			th(lapseSidecar, "a", "w.a.bab.sidecar.internal", 1), th(lapseSidecar, "b", "w.b.bab.sidecar.internal", 1),
		},
		Domains: []lapseThing{
			{Kind: lapseDomain, App: "a", Ref: "shop.example.com", Catchall: true},
			{Kind: lapseDomain, App: "a", Ref: "plain.example.org"},
		},
	}
	off := []lapseThing{th(lapseApp, "b", "b", 3), th(lapseInstance, "a", "a2.example.com", 5), inv.Domains[0], inv.Domains[1],
		th(lapseInstance, "b", "b1.example.com", 4)}
	got := lapseHosts(off, inv)
	want := []string{"*.shop.example.com", "a2.example.com", "b1.example.com", "b2.example.com", "plain.example.org",
		"shop.example.com", "w.b.bab.sidecar.internal"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts = %v\nwant %v", got, want)
	}
}

func TestMeasureLeftovers(t *testing.T) {
	inv := &lapseInventory{
		Sidecars: []lapseThing{
			th(lapseSidecar, "a", "w1", 1), th(lapseSidecar, "a", "w2", 2), th(lapseSidecar, "a", "w3", 3),
			th(lapseSidecar, "b", "v1", 4), th(lapseSidecar, "b", "v2", 5),
		},
		Domains: []lapseThing{{Kind: lapseDomain, Ref: "shop.example.com"}, {Kind: lapseDomain, Ref: "x.example.org"}},
	}
	got := measureLeftovers(inv, &plans.Limits{SidecarsPerApp: 1})
	want := map[capID]capMeasure{capSidecars: {Used: 3, Limit: 1}, capCustomDomains: {Used: 2, Limit: 0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("measures = %v, want %v", got, want)
	}
	got = measureLeftovers(inv, &plans.Limits{CustomDomains: true})
	if len(got) != 0 {
		t.Fatalf("a plan limiting neither: %v", got)
	}
}

func TestLapseInventoryReadsTheAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	acct := planAccount(t, fx, 501)
	lapseApp_(t, fx, acct, "shop", at(1))
	lapseApp_(t, fx, acct, "blog", at(2))
	lapseApp_(t, fx, acct, "gone", at(3))
	if _, err := fx.st.db.Exec(`UPDATE apps SET deleted_at = ? WHERE app = 'gone'`, at(4).Unix()); err != nil {
		t.Fatal(err)
	}
	lapseInstanceRec(t, fx, acct, "shop", "shop-1.example.com", at(5))
	lapseInstanceRec(t, fx, acct, "blog", "blog-1.example.com", at(6))
	lapseInstanceRec(t, fx, acct, "gone", "gone-1.example.com", at(7))
	worker := lapseSidecarRec(t, fx, acct, "shop", "mailer", at(8))
	lapseClaim(t, fx, acct, "shop", "shop.example.com", true, at(9))
	lapseClaim(t, fx, acct, "shop", "shop."+acct.Sqid+".oncarlos.test", false, at(10))
	if err := fx.st.PutLapseItem(context.Background(), lapseItem{AccountID: acct.ID, App: "blog", Kind: lapseInstance,
		Ref: "blog-1.example.com", ThingCreated: at(6), Keep: true, UpdatedAt: planNow}); err != nil {
		t.Fatal(err)
	}
	// A keep row for an older incarnation of the same name does not keep.
	if err := fx.st.PutLapseItem(context.Background(), lapseItem{AccountID: acct.ID, App: "shop", Kind: lapseInstance,
		Ref: "shop-1.example.com", ThingCreated: at(-50), Keep: true, UpdatedAt: planNow}); err != nil {
		t.Fatal(err)
	}
	inv, err := fx.srv.lapseInventory(context.Background(), acct)
	if err != nil {
		t.Fatal(err)
	}
	wantThings := []lapseThing{
		th(lapseApp, "blog", "blog", 2), th(lapseInstance, "blog", "blog-1.example.com", 6),
		th(lapseApp, "shop", "shop", 1), th(lapseInstance, "shop", "shop-1.example.com", 5),
	}
	wantThings[1].Keep = true
	if !sameThings(inv.Things, wantThings) {
		t.Fatalf("things = %+v\nwant %+v", inv.Things, wantThings)
	}
	if want := []lapseThing{th(lapseSidecar, "shop", worker, 8)}; !sameThings(inv.Sidecars, want) {
		t.Fatalf("sidecars = %+v", inv.Sidecars)
	}
	wantDom := lapseThing{Kind: lapseDomain, App: "shop", Ref: "shop.example.com", CreatedAt: at(9), Catchall: true}
	if len(inv.Domains) != 1 || !sameThings(inv.Domains, []lapseThing{wantDom}) {
		t.Fatalf("domains = %+v", inv.Domains)
	}
}

func sameThings(got, want []lapseThing) bool {
	if len(got) != len(want) {
		return false
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			if g.Kind == w.Kind && g.App == w.App && g.Ref == w.Ref && g.CreatedAt.Equal(w.CreatedAt) && g.Keep == w.Keep && g.Catchall == w.Catchall {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestLapseInventoryUnreadableRecordIsAnError(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	lapseApp_(t, fx, acct, "shop", at(1))
	lapseInstanceRec(t, fx, acct, "shop", "shop-1.example.com", at(2))
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(acct.Sqid, "shop", "shop-2.example.com"), []byte(`{not json`), ""); err != nil {
		t.Fatal(err)
	}
	if inv, err := fx.srv.lapseInventory(context.Background(), acct); err == nil {
		t.Fatalf("an unreadable record gave an inventory: %+v", inv)
	}
}
