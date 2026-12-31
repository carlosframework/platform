package domains

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const guardSeed = "sd_aaaaaaaaaaaaaaaaaaaaaaaaaa"

// startImport swaps host's route for an import of shop in account acct.
func startImport(t *testing.T, reg *registry.Registry, host, acct string) registry.Route {
	t.Helper()
	original, err := reg.Get(host)
	if err != nil || original == nil {
		t.Fatalf("get %s: %v %v", host, original, err)
	}
	next := registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/instances/a/app.sock",
		DBPath: "/data/instances/a/a.db", App: "shop", Account: acct, Status: "ready", Channel: "stable",
		Hibernate: true, Provisioned: true, ImportGate: "abc123",
		SeedSource: `{"id":"` + guardSeed + `","kind":"import","state":"swapped"}`}
	if err := reg.SwapForImport(registry.ImportJournal{Host: host, SeedID: guardSeed, Original: *original,
		RecordKey: "apps/" + acct + "/shop/instances/" + host + ".json", At: 1}, next); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	return *got
}

// shopHost is a hostname of shop's that names the scene's account, so the pass
// gives a route there that account.
func (sc *planScene) shopHost(name string) string {
	return name + ".shop." + sc.sqid + ".oncarlos.test"
}

func service(host, acct string) registry.Route {
	return registry.Route{Host: host, Kind: "service", Addr: "127.0.0.1:8401", App: "shop", Account: acct,
		Status: "ready", Channel: "stable", CreatedAt: 1700000000}
}

func mustRow(t *testing.T, reg *registry.Registry, host string, want registry.Route) {
	t.Helper()
	got, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("%s changed:\n got %+v\nwant %+v", host, got, want)
	}
}

func mustNoRow(t *testing.T, reg *registry.Registry, host string) {
	t.Helper()
	if rt, err := reg.Get(host); err != nil || rt != nil {
		t.Fatalf("%s = %+v %v, want no route", host, rt, err)
	}
}

// #2117: the hostnames name the account that holds shop, and the routes, the
// import's too, have the operator's. The pass gives every other such route that account
// and leaves the import's as it is, in the plan too. When the import is
// over the route is stamped like any other.
func TestReconcileLeavesAnImportsAccount(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	a, b := sc.shopHost("a"), sc.shopHost("b")
	sc.upsert(t, service(a, "bab"), service(b, "bab"))
	row := startImport(t, sc.reg, a, "bab")
	sc.read(t)
	for _, m := range sc.plan(t) {
		if m == "set-account "+a+" "+sc.sqid {
			t.Fatal("the plan would change the import's account")
		}
	}
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	mustRow(t, sc.reg, a, row)
	if rt, _ := sc.reg.Get(b); rt == nil || rt.Account != sc.sqid {
		t.Fatalf("the app's other route = %+v, want account %s", rt, sc.sqid)
	}
	mustNoRow(t, sc.reg, "shop.bab.oncarlos.test") // no name for the account it can't vouch for
	if err := sc.reg.CommitImport(a, guardSeed); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	if rt, _ := sc.reg.Get(a); rt == nil || rt.Account != sc.sqid {
		t.Fatalf("after the import: %+v, want account %s", rt, sc.sqid)
	}
}

// lateImport starts an import just after the pass has read the journal.
type lateImport struct {
	*registry.Registry
	start func()
}

func (l *lateImport) ImportJournalHosts() ([]string, error) {
	hosts, err := l.Registry.ImportJournalHosts()
	if l.start != nil {
		l.start()
		l.start = nil
	}
	return hosts, err
}

func (sc *planScene) apps(t *testing.T, reg appRegistry) {
	t.Helper()
	if err := sc.pass(t, reg); err != nil {
		t.Fatal(err)
	}
}

func (sc *planScene) pass(t *testing.T, reg appRegistry) error {
	t.Helper()
	sc.read(t)
	return reconcileApps(context.Background(), sc.s, reg, sc.cfg, sc.keys, sc.known, sc.routes,
		func(context.Context, release.Store, string, string, time.Time) error { return nil })
}

// An import that starts after the reading is met by the write itself: its
// account stays, no mint replaces its route, and a canary route isn't taken
// for a retired one on the strength of an account the pass couldn't stamp. The
// pass's list is out of date then, so it stops there.
func TestReconcileMeetsAnImportThatStartsMidPass(t *testing.T) {
	t.Run("stamp", func(t *testing.T) {
		sc := newPlanScene(t, planCfg(nil))
		planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
		host := sc.shopHost("a")
		sc.upsert(t, service(host, "bab"))
		var row registry.Route
		mustStop(t, sc.pass(t, &lateImport{sc.reg, func() { row = startImport(t, sc.reg, host, "bab") }}), host)
		mustRow(t, sc.reg, host, row)
		mustNoRow(t, sc.reg, "shop.bab.oncarlos.test")
	})
	// A canary's pointer is gone, and by the time the pass comes to remove its
	// route the hostname is another route's: a service, or an import that has
	// since replaced one.
	for name, importing := range map[string]bool{"retired canary, now a service": false, "retired canary, now an import": true} {
		t.Run(name, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			host := "old.shop." + sc.sqid + ".oncarlos.test"
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
			sc.upsert(t, registry.Route{Host: host, Kind: "static", App: "shop", Account: sc.sqid,
				Status: "ready", Channel: "canary/old", Platform: true, Canary: true, CreatedAt: 1700000000})
			var row registry.Route
			mustStop(t, sc.pass(t, &lateImport{sc.reg, func() {
				if err := sc.reg.Delete(host); err != nil {
					t.Fatal(err)
				}
				sc.upsert(t, service(host, sc.sqid))
				if importing {
					row = startImport(t, sc.reg, host, sc.sqid)
				} else if rt, err := sc.reg.Get(host); err != nil || rt == nil {
					t.Fatalf("%+v %v", rt, err)
				} else {
					row = *rt
				}
			}}), host)
			mustRow(t, sc.reg, host, row)
		})
	}
	for _, c := range []struct{ name, host, pointer string }{
		{"apex", "shop.%s.oncarlos.test", "stable"},
		{"canary", "beta.shop.%s.oncarlos.test", "canary/beta"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			host := c.host[:len(c.host)-len("%s.oncarlos.test")] + sc.sqid + ".oncarlos.test"
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/"+c.pointer+".json", "{}")
			sc.upsert(t, registry.Route{Host: "www.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid,
				Status: "ready", Channel: "stable"})
			var row registry.Route
			mustStop(t, sc.pass(t, &lateImport{sc.reg, func() {
				// The host had no route when the pass listed them.
				sc.upsert(t, service(host, sc.sqid))
				row = startImport(t, sc.reg, host, sc.sqid)
			}}), host)
			mustRow(t, sc.reg, host, row)
		})
	}
}

// With the import's own route gone, no mint takes its name.
func TestReconcileMintsNothingAtAnImportsHost(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	apex := "shop." + sc.sqid + ".oncarlos.test"
	canary := "beta.shop." + sc.sqid + ".oncarlos.test"
	for _, host := range []string{apex, canary} {
		t.Run(host, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
			sc.upsert(t, service(host, sc.sqid), registry.Route{Host: "www.shop.example.com", Kind: "static",
				App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable"})
			startImport(t, sc.reg, host, sc.sqid)
			if err := sc.reg.Delete(host); err != nil {
				t.Fatal(err)
			}
			sc.read(t)
			for _, m := range sc.plan(t) {
				if m == "add "+host {
					t.Fatal("the plan would mint at the import's host")
				}
			}
			if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
				t.Fatal(err)
			}
			mustNoRow(t, sc.reg, host)
			other := apex
			if host == apex {
				other = canary
			}
			if rt, _ := sc.reg.Get(other); rt == nil {
				t.Fatalf("%s was not minted", other)
			}
		})
	}
}

// Passing over the import's route can leave a static one to copy from, and
// the canary pointer then has a host to mint. Somebody's own route is there:
// it stays as it is, in the plan too.
func TestReconcileMintsNoCanaryOverARoute(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	canary := "beta.shop." + sc.sqid + ".oncarlos.test"
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
	own := registry.Route{Host: canary, Kind: "instance", App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable",
		Socket: "/run/carlos/instances/b/app.sock", DBPath: "/data/instances/b/b.db"}
	sc.upsert(t, service("a.shop.example.com", sc.sqid), own, registry.Route{Host: "b.shop.example.com", Kind: "static",
		App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable"})
	startImport(t, sc.reg, "a.shop.example.com", sc.sqid)
	before, err := sc.reg.Get(canary)
	if err != nil {
		t.Fatal(err)
	}
	sc.read(t)
	for _, m := range sc.plan(t) {
		if m == "add "+canary {
			t.Fatal("the plan would replace the route")
		}
	}
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	mustRow(t, sc.reg, canary, *before)
}

// noJournal is a registry whose import journal can't be read.
type noJournal struct{ *registry.Registry }

func (noJournal) ImportJournalHosts() ([]string, error) { return nil, errors.New("disk I/O error") }

// mixedApp is shop with an import, a route in the wrong account, a static
// route to copy from, a canary pointer with no host and a canary route whose
// account the pass would correct.
func mixedApp(t *testing.T) *planScene {
	t.Helper()
	sc := newPlanScene(t, planCfg(nil))
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	sc.reg = reg
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
	sc.upsert(t, service("a.shop.example.com", "bab"), service(sc.shopHost("b"), "bab"),
		registry.Route{Host: "www.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable"},
		registry.Route{Host: "beta.shop.bab.oncarlos.test", Kind: "static", App: "shop", Account: "bab",
			Status: "ready", Channel: "canary/beta", Platform: true, Canary: true})
	startImport(t, reg, "a.shop.example.com", "cac")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE import_journal SET original = '{'`); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ImportJournals(); err == nil {
		t.Fatal("fixture: the journal's rows read")
	}
	return sc
}

// While the journal can't be read, any host could be an import's: no route
// changes account, none is created, and none is taken for a retired canary.
func TestReconcileChangesNothingWhenTheJournalCannotBeRead(t *testing.T) {
	sc := mixedApp(t)
	before, err := sc.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	mustStop(t, sc.pass(t, noJournal{sc.reg}), "the import journal")
	after, err := sc.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("routes changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// Nor is a trashed app's route removed: the journal could hold any of them.
// The table itself is as it was, so only the pass's own reading fails, and
// nothing else stops the delete of the route no import holds.
func TestReconcileTrashRemovesNothingWhenTheJournalCannotBeRead(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	sc.upsert(t, service("a.shop.example.com", sc.sqid), service("b.shop.example.com", sc.sqid))
	startImport(t, sc.reg, "a.shop.example.com", sc.sqid)
	sc.trash(t, "shop", time.Unix(planNow, 0).Add(-time.Hour))
	before, err := sc.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	mustStop(t, sc.pass(t, noJournal{sc.reg}), "the import journal")
	if after, err := sc.reg.List(); err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("routes changed (%v):\nbefore %+v\nafter  %+v", err, before, after)
	}
	sc.apps(t, sc.reg)
	mustNoRow(t, sc.reg, "b.shop.example.com")
	if rt, _ := sc.reg.Get("a.shop.example.com"); rt == nil {
		t.Fatal("the import's route went")
	}
}

// A journal row whose original no longer parses holds its own host and no
// other: the pass goes on for the rest of the box.
func TestReconcileGoesOnBesideAnUnreadableJournalRow(t *testing.T) {
	sc := mixedApp(t)
	row, err := sc.reg.Get("a.shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	sc.read(t)
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	mustRow(t, sc.reg, "a.shop.example.com", *row)
	if rt, _ := sc.reg.Get(sc.shopHost("b")); rt == nil || rt.Account != sc.sqid {
		t.Errorf("the app's other route = %+v, want account %s", rt, sc.sqid)
	}
	if rt, _ := sc.reg.Get("shop." + sc.sqid + ".oncarlos.test"); rt == nil {
		t.Error("no platform domain was minted")
	}
}

// An undone import has put a canary's own route back, and its journal is
// still there. The route names an account the pass may not correct yet, so
// it isn't read as a canary whose pointer is gone.
func TestReconcileKeepsACanaryWhoseAccountItCouldNotStamp(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	host := "beta.shop.bab.oncarlos.test"
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
	sc.upsert(t, registry.Route{Host: host, Kind: "static", App: "shop", Account: "bab",
		Status: "ready", Channel: "canary/beta", Platform: true, Canary: true, CreatedAt: 1700000000})
	original, err := sc.reg.Get(host)
	if err != nil || original == nil {
		t.Fatalf("get %s: %v %v", host, original, err)
	}
	startImport(t, sc.reg, host, "cac")
	if err := sc.reg.CloseImportGate(host, guardSeed, 1); err != nil {
		t.Fatal(err)
	}
	if err := sc.reg.RestoreImportRoute(host, guardSeed); err != nil {
		t.Fatal(err)
	}
	sc.read(t)
	for _, m := range sc.plan(t) {
		if m == "delete-if-unchanged "+host {
			t.Fatal("the plan would remove the route")
		}
	}
	if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
	mustRow(t, sc.reg, host, *original)
}

// A canary's route that an operator or a script put on another channel is the
// platform's to put back, as `carlos route` tells them. The old row isn't
// also read as a canary whose pointer is gone.
func TestReconcilePutsItsOwnCanaryBack(t *testing.T) {
	for _, channel := range []string{"stable", "canary/gone"} {
		t.Run(channel, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			host := "beta.shop." + sc.sqid + ".oncarlos.test"
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
			sc.upsert(t, registry.Route{Host: "www.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid,
				Status: "ready", Channel: "stable"},
				registry.Route{Host: host, Kind: "static", App: "shop", Account: sc.sqid, Status: "ready",
					Channel: channel, Platform: true, Canary: true})
			sc.read(t)
			for _, m := range sc.plan(t) {
				if m == "delete-if-unchanged "+host {
					t.Error("the plan would remove the route it rebuilds")
				}
			}
			sc.apps(t, sc.reg)
			if rt, _ := sc.reg.Get(host); rt == nil || rt.Channel != "canary/beta" || !rt.Platform || !rt.Canary {
				t.Fatalf("= %+v, want the platform's canary on canary/beta", rt)
			}
		})
	}
}

// Another account's canary at the hostname isn't this account's to put back, and
// it stops no pass: that account has no such channel, so its row goes, and the
// next pass adds the address.
func TestReconcileLeavesAnotherAccountsCanaryToItsOwnStep(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	putAccount(t, sc.s, otherID)
	host := "beta.shop." + sc.sqid + ".oncarlos.test"
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
	sc.upsert(t, registry.Route{Host: "www.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable"},
		registry.Route{Host: host, Kind: "static", App: "shop", Account: otherAcct, Status: "ready", Channel: "canary/beta", Platform: true, Canary: true})
	sc.apps(t, sc.reg)
	mustNoRow(t, sc.reg, host)
	sc.apps(t, sc.reg)
	if rt := mustGet(t, sc.reg, host); rt.Account != sc.sqid || rt.Channel != "canary/beta" {
		t.Fatalf("= %+v, want this account's canary", rt)
	}
}

// A trashed app's route that changed after the pass listed it isn't removed
// yet. It is no reason to give the app a platform domain.
func TestReconcileMintsNothingForATrashedAppsRemainingRoute(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	own := registry.Route{Host: "www.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable"}
	sc.upsert(t, own)
	sc.trash(t, "shop", time.Unix(planNow, 0).Add(-time.Hour))
	mustStop(t, sc.pass(t, &lateImport{sc.reg, func() {
		changed := own
		changed.Channel = "canary/beta"
		sc.upsert(t, changed)
	}}), own.Host)
	if rt, _ := sc.reg.Get(own.Host); rt == nil {
		t.Fatal("fixture: the changed route went, so this proves nothing")
	}
	mustNoRow(t, sc.reg, "shop."+sc.sqid+".oncarlos.test")
}

// An app with a demo's route gets no platform domain, whoever holds the
// demo's host for now.
func TestReconcileMintsNothingBesideAnImportsDemo(t *testing.T) {
	k := appKey{"bab", "shop"}
	ready := service("b.shop.example.com", "bab")
	demo := service("a.shop.example.com", "bab")
	demo.DemoID = "dm_1"
	if !demo.IsDemo() {
		t.Fatal("fixture: not a demo's route")
	}
	if got := firstReadyUpstream([]registry.Route{demo, ready}, []registry.Route{ready}, k); got != nil {
		t.Fatalf("= %+v, want nothing to copy", got)
	}
	if got := firstReadyUpstream([]registry.Route{ready}, []registry.Route{ready}, k); got == nil || got.Host != ready.Host {
		t.Fatalf("with no demo = %+v, want %s", got, ready.Host)
	}
}

// importing is a registry whose journal holds hosts.
type importing struct {
	*registry.Registry
	hosts []string
}

func (r importing) ImportJournalHosts() ([]string, error) { return r.hosts, nil }

// The same through the pass, for the app's own address and for a canary's:
// the demo counts although an import holds its host, and without one both
// are minted, from the app's other route.
func TestReconcileSeesADemoAnImportHolds(t *testing.T) {
	for _, demo := range []bool{true, false} {
		t.Run(map[bool]string{true: "demo", false: "no demo"}[demo], func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/canary/beta.json", "{}")
			held := registry.Route{Host: "a.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable", Region: "lab"}
			if demo {
				held.DemoID, held.DemoHost, held.DemoLifetime, held.DemoExpiresAt = "dm_1", held.Host, "lt_1", planNow+3600
			}
			sc.upsert(t, held, registry.Route{Host: "b.shop.example.com", Kind: "static", App: "shop", Account: sc.sqid, Status: "ready", Channel: "stable"})
			if rt, _ := sc.reg.Get(held.Host); rt == nil || rt.IsDemo() != demo {
				t.Fatalf("fixture: %+v, want a demo's route: %v", rt, demo)
			}
			sc.apps(t, importing{sc.reg, []string{held.Host}})
			for _, host := range []string{"shop." + sc.sqid + ".oncarlos.test", "beta.shop." + sc.sqid + ".oncarlos.test"} {
				if rt, _ := sc.reg.Get(host); (rt == nil) != demo {
					t.Errorf("%s = %+v, want a route only without the demo", host, rt)
				}
				if rt, _ := sc.reg.Get(host); rt != nil && rt.Region == held.Region {
					t.Errorf("%s was copied from the route an import holds: %+v", host, rt)
				}
			}
		})
	}
}

// An import that starts during a pass, at the very route the pass is about to
// write, holds up that pass alone: the next one reads it in the journal, goes
// round it and does the rest. One starting at any other route holds up none.
// So passes in a row stop only if each has such an import of its own.
func TestAnImportThatStartsMidPassHoldsUpOnePass(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	a, b, c, settled := sc.shopHost("a"), sc.shopHost("b"), sc.shopHost("c"), "d.shop.example.com"
	sc.upsert(t, service(a, "bab"), service(b, "bab"), service(c, "bab"), service(settled, sc.sqid))
	starts := func(host string) *lateImport {
		return &lateImport{sc.reg, func() { startImport(t, sc.reg, host, "bab") }}
	}
	mustStopChanged(t, sc.pass(t, starts(a)), a)
	mustStopChanged(t, sc.pass(t, starts(b)), b)
	sc.apps(t, starts(settled))
	for host, want := range map[string]string{a: "bab", b: "bab", c: sc.sqid} {
		if rt := mustGet(t, sc.reg, host); rt.Account != want {
			t.Errorf("%s is in %s, want %s", host, rt.Account, want)
		}
	}
	mustGet(t, sc.reg, "shop."+sc.sqid+".oncarlos.test")
	sc.apps(t, sc.reg)
}

// mustStopChanged is mustStop with the reason a page gives an operator: another
// writer got there first.
func mustStopChanged(t *testing.T, err error, at string) {
	t.Helper()
	mustStop(t, err, at)
	var stop *Stopped
	if errors.As(err, &stop) && stop.Why != rowChanged {
		t.Errorf("it stopped at %s because %q, want %q", at, stop.Why, rowChanged)
	}
}

// An import that starts during a pass and is rolled back before the pass gets
// to the mint has put the listed route back just as it was, and still holds
// its hostname. Nothing is copied from it until the import lets go.
func TestAMintWaitsForAnImportOnItsSource(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
	host, minted := sc.shopHost("a"), "shop."+sc.sqid+".oncarlos.test"
	sc.upsert(t, service(host, sc.sqid))
	was := *mustGet(t, sc.reg, host)
	mustStopChanged(t, sc.pass(t, &lateImport{sc.reg, func() {
		startImport(t, sc.reg, host, sc.sqid)
		if err := errors.Join(sc.reg.CloseImportGate(host, guardSeed, 1), sc.reg.RestoreImportRoute(host, guardSeed)); err != nil {
			t.Fatal(err)
		}
	}}), minted)
	if rt := mustGet(t, sc.reg, host); *rt != was {
		t.Fatalf("fixture: %+v was %+v, so this proves nothing", *rt, was)
	}
	sc.apps(t, sc.reg)
	mustNoRow(t, sc.reg, minted)
	if err := sc.reg.DeleteImportJournal(host, guardSeed); err != nil {
		t.Fatal(err)
	}
	sc.apps(t, sc.reg)
	mustGet(t, sc.reg, minted)
}

// An import that ends during a pass, finished or undone, is still in what that
// pass read of the journal. The next pass treats its route like any other.
func TestAnImportThatEndsMidPassIsOrdinaryInTheNext(t *testing.T) {
	for name, undone := range map[string]bool{"finished": false, "undone": true} {
		t.Run(name, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			planPut(t, sc.s, "apps/"+sc.sqid+"/shop/channels/stable.json", "{}")
			host := sc.shopHost("a")
			sc.upsert(t, service(host, "bab"))
			startImport(t, sc.reg, host, "bab")
			sc.apps(t, &lateImport{sc.reg, func() {
				var err error
				if undone {
					err = errors.Join(sc.reg.CloseImportGate(host, guardSeed, 1), sc.reg.RestoreImportRoute(host, guardSeed), sc.reg.DeleteImportJournal(host, guardSeed))
				} else {
					err = sc.reg.CommitImport(host, guardSeed)
				}
				if err != nil {
					t.Fatal(err)
				}
			}})
			if rt := mustGet(t, sc.reg, host); rt.Account != "bab" {
				t.Fatalf("the pass that saw the import wrote %+v", rt)
			}
			sc.apps(t, sc.reg)
			if rt := mustGet(t, sc.reg, host); rt.Account != sc.sqid {
				t.Fatalf("the next pass left it in %s", rt.Account)
			}
			mustGet(t, sc.reg, "shop."+sc.sqid+".oncarlos.test")
		})
	}
}
