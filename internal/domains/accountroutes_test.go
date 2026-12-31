package domains

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3meter"
)

const otherID = 555000111222

var otherAcct = Sqid(otherID)

func manifestKey(sqid string) string { return "accounts/" + sqid + "/account.json" }

func putAccount(t *testing.T, s release.Store, id int64) string {
	t.Helper()
	sq := Sqid(id)
	planPut(t, s, manifestKey(sq), fmt.Sprintf(`{"id":%d,"sqid":%q,"name":"Other","created_at":"2026-08-02T09:00:00Z"}`, id, sq))
	return sq
}

// routesOf is app's routes in acct, one of each kind the pass can meet: the
// customer's own domain, the platform's, a provisioned instance and a canary.
func routesOf(app, acct string) []registry.Route {
	base := registry.Route{Kind: "static", App: app, Account: acct, Status: "ready", Channel: "stable", CreatedAt: 1700000000}
	custom, apex, inst, canary := base, base, base, base
	custom.Host = app + "." + acct + ".example.com"
	apex.Host, apex.Platform = app+"."+acct+".oncarlos.test", true
	inst.Host, inst.Kind, inst.Provisioned, inst.Socket = "one."+app+"."+acct+".oncarlos.test", "instance", true, "/run/carlos/one.sock"
	canary.Host, canary.Platform, canary.Canary, canary.Channel = "beta."+app+"."+acct+".oncarlos.test", true, true, "canary/beta"
	return []registry.Route{custom, apex, inst, canary}
}

func mustReconcile(t *testing.T, s release.Store, sc *planScene) {
	t.Helper()
	if err := Reconcile(context.Background(), s, sc.reg, sc.cfg); err != nil {
		t.Fatal(err)
	}
}

func rows(t *testing.T, reg *registry.Registry, app, acct string) []registry.Route {
	t.Helper()
	var out []registry.Route
	for _, rt := range routesOf(app, acct) {
		got, err := reg.Get(rt.Host)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil {
			t.Fatalf("%s is gone", rt.Host)
		}
		out = append(out, *got)
	}
	return out
}

// badRead is a store that fails, or spoils, the reads of one key.
type badRead struct {
	release.Store
	key  string
	body string // answered when set, else an error
	left int
}

func (b *badRead) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key != b.key || b.left == 0 {
		return b.Store.Get(ctx, key)
	}
	b.left--
	if b.body != "" {
		return []byte(b.body), "etag", nil
	}
	return nil, "", errors.New("503 slow down")
}

// A pass that can't read or believe one account's manifest changes no route,
// for that account or any other. The next good pass makes every change a pass
// that never failed would have made.
func TestAPassWithoutEveryAccountChangesNoRoute(t *testing.T) {
	bad := map[string]string{
		"not read":        "",
		"not JSON":        "{not json",
		"empty":           "{}",
		"another account": fmt.Sprintf(`{"id":%d,"sqid":%q}`, int64(793481920157), Sqid(793481920157)),
		"another id":      fmt.Sprintf(`{"id":42,"sqid":%q}`, otherAcct),
	}
	build := func(t *testing.T, trashed bool) *planScene {
		sc := newPlanScene(t, planCfg(planReleasePub(t)))
		sc.addEligible(t)
		sc.addConvergeable(t)
		sc.addJournaled(t)
		putAccount(t, sc.s, otherID)
		// The app both accounts have.
		for _, acct := range []string{sc.sqid, otherAcct} {
			planPut(t, sc.s, "apps/"+acct+"/derby/channels/stable.json", "{}")
		}
		planPut(t, sc.s, "apps/"+otherAcct+"/derby/channels/canary/beta.json", "{}")
		sc.upsert(t, routesOf("derby", otherAcct)...)
		if trashed {
			sc.trash(t, "derby", time.Unix(planNow, 0).Add(-time.Hour))
		}
		return sc
	}
	for name, body := range bad {
		for _, trashed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the other's trashed %v", name, trashed), func(t *testing.T) {
				sc, twin := build(t, trashed), build(t, trashed)
				before, puts, deletes := regSnapshot(t, sc.reg), sc.s.puts.Load(), sc.s.deletes.Load()
				var out bytes.Buffer
				log.SetOutput(&out)
				t.Cleanup(func() { log.SetOutput(os.Stderr) })
				s := &badRead{Store: sc.s, key: manifestKey(otherAcct), body: body, left: 1}
				mustStop(t, Reconcile(context.Background(), s, sc.reg, sc.cfg), manifestKey(otherAcct))
				if s.left != 0 {
					t.Fatal("fixture: the manifest was not read")
				}
				if after := regSnapshot(t, sc.reg); after != before {
					t.Fatalf("routes changed:\nbefore %s\nafter  %s", before, after)
				}
				if p, d := sc.s.puts.Load()-puts, sc.s.deletes.Load()-deletes; p != 0 || d != 0 {
					t.Fatalf("the bucket was written: %d puts, %d deletes", p, d)
				}
				if id, _, _ := sc.reg.AccountBySqid(sc.sqid); id == 0 {
					t.Error("the account that did read was not materialized")
				}
				if got := strings.Count(out.String(), "ACCOUNT MANIFEST NOT READ: "+manifestKey(otherAcct)+"."); got != 1 {
					t.Errorf("%d lines name the manifest, want 1:\n%s", got, out.String())
				}
				held := rows(t, sc.reg, "derby", otherAcct)
				mustReconcile(t, s, sc)
				mustReconcile(t, twin.s, twin)
				for _, x := range []*planScene{sc, twin} {
					if keys, err := x.s.List(context.Background(), "apps/"+x.sqid+"/derp/purge-request.json"); err != nil || len(keys) != 1 {
						t.Fatalf("the good pass asked for no purge: %v %v", keys, err)
					}
				}
				if a, b := routeSummary(t, sc.reg), routeSummary(t, twin.reg); a != b {
					t.Fatalf("after the next pass:\n got %s\nwant %s", a, b)
				}
				if after := regSnapshot(t, sc.reg); after == before {
					t.Fatal("fixture: the good pass had nothing to do")
				}
				if got := rows(t, sc.reg, "derby", otherAcct); !reflect.DeepEqual(got, held) {
					t.Fatalf("the account's own routes changed:\n got %+v\nwant %+v", got, held)
				}
			})
		}
	}
}

// The same with the pass's app index armed, which materializes the accounts
// on its own path.
func TestAnIndexedPassWithoutEveryAccountChangesNoRoute(t *testing.T) {
	w := newIxWorld(t)
	w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
	w.put(t, appKey2(ixAcctB, "blog")+"channels/stable.json", false)
	w.upsert(t, routesOf("blog", ixAcctB)[0], registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	before := routeSummary(t, w.ix.reg)
	lists := w.ix.s.appsLists()
	if err := os.WriteFile(w.ix.s.root+"/"+manifestKey(ixAcctB), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustStop(t, Reconcile(context.Background(), w.ix.s, w.ix.reg, w.ix.cfg), manifestKey(ixAcctB))
	if after := routeSummary(t, w.ix.reg); after != before {
		t.Fatalf("routes changed:\nbefore %s\nafter  %s", before, after)
	}
	if n := w.ix.s.appsLists() - lists; n != 1 {
		t.Fatalf("%d apps listings, want the index's own build and no more", n)
	}
	if err := os.WriteFile(w.ix.s.root+"/"+manifestKey(ixAcctB), []byte(fmt.Sprintf(`{"id":%d,"sqid":%q}`, int64(793481920158), ixAcctB)), 0o644); err != nil {
		t.Fatal(err)
	}
	w.pass(t) // and equal to the flat twin, which never failed
	if rt := w.ix.route(t, "blog."+ixAcctB+".oncarlos.test"); rt == nil || rt.Account != ixAcctB {
		t.Fatalf("nothing was minted once every account was read: %+v", rt)
	}
}

// A customer's route stays its account's. That the account holds nothing under the app's name, and one
// other account does, is no reason to move it.
func TestACustomersRouteKeepsItsAccount(t *testing.T) {
	ctx := context.Background()
	pub := ed25519.PublicKey(planReleasePub(t))
	for name, setup := range map[string]func(t *testing.T, sc *planScene){
		// Trashed and purged between two passes: neither sees the marker.
		"purged before a pass saw the trash": func(t *testing.T, sc *planScene) {
			planPut(t, sc.s, "apps/"+otherAcct+"/derby/channels/stable.json", "{}")
			at := time.Unix(planNow, 0)
			if err := release.TrashApp(ctx, sc.s, otherAcct, "derby", "owner@example.com", at); err != nil {
				t.Fatal(err)
			}
			if err := release.PurgeApp(ctx, sc.s, pub, otherAcct, "derby", at); err != nil {
				t.Fatal(err)
			}
		},
		"the account is deleted": func(t *testing.T, sc *planScene) {
			planPut(t, sc.s, "apps/"+otherAcct+"/derby/channels/stable.json", "{}")
			if err := TombstoneAccount(ctx, sc.s, otherAcct, time.Unix(planNow, 0)); err != nil {
				t.Fatal(err)
			}
		},
		"nothing shipped yet": func(*testing.T, *planScene) {},
	} {
		for _, trashed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the other's trashed %v", name, trashed), func(t *testing.T) {
				sc := newPlanScene(t, planCfg(pub))
				putAccount(t, sc.s, otherID)
				planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
				sc.upsert(t, routesOf("derby", otherAcct)[:3]...)
				setup(t, sc)
				if trashed {
					sc.trash(t, "derby", time.Unix(planNow, 0).Add(-time.Hour))
				}
				before := regSnapshot(t, sc.reg)
				for range 2 {
					mustReconcile(t, sc.s, sc)
				}
				if after := regSnapshot(t, sc.reg); after != before {
					t.Fatalf("routes changed:\nbefore %s\nafter  %s", before, after)
				}
			})
		}
	}
}

// An account and its app that appear after the pass listed the accounts, or
// after it listed the apps, keep their routes, canary included.
func TestRoutesNewerThanTheListingAreKept(t *testing.T) {
	for name, stale := range map[string]string{"the account": "accounts/", "the app": "apps/" + otherAcct + "/"} {
		for _, trashed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the other's trashed %v", name, trashed), func(t *testing.T) {
				sc := newPlanScene(t, planCfg(nil))
				putAccount(t, sc.s, otherID)
				planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
				planPut(t, sc.s, "apps/"+otherAcct+"/derby/channels/canary/beta.json", "{}")
				list := routesOf("derby", otherAcct)
				if stale != "accounts/" {
					list = list[:3] // a canary's pointer is older than its route: the pass itself mints one from the other
				}
				sc.upsert(t, list...)
				if trashed {
					sc.trash(t, "derby", time.Unix(planNow, 0).Add(-time.Hour))
				}
				before := regSnapshot(t, sc.reg)
				mustReconcile(t, oldList{sc.s, stale}, sc)
				if after := regSnapshot(t, sc.reg); after != before {
					t.Fatalf("routes changed:\nbefore %s\nafter  %s", before, after)
				}
			})
		}
	}
}

// oldList is a listing from before the other account, or its app, existed.
type oldList struct {
	release.Store
	prefix string
}

func (o oldList) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := o.Store.List(ctx, prefix)
	var out []string
	for _, k := range keys {
		if !(strings.HasPrefix(k, o.prefix) && strings.Contains(k, otherAcct)) {
			out = append(out, k)
		}
	}
	return out, err
}

// A retired account's canary has no pointer the pass can count, and goes as
// it always has: the pass knows that account, and that it is over.
func TestARetiredAccountsCanaryIsRemoved(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	putAccount(t, sc.s, otherID)
	list := routesOf("derby", otherAcct)
	sc.upsert(t, list...)
	if err := TombstoneAccount(context.Background(), sc.s, otherAcct, time.Unix(planNow, 0)); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, sc.s, sc)
	if rt, err := sc.reg.Get(list[3].Host); err != nil || rt != nil {
		t.Fatalf("the canary survived: %+v %v", rt, err)
	}
	if rt, err := sc.reg.Get(list[0].Host); err != nil || rt == nil {
		t.Fatalf("the custom domain went: %+v %v", rt, err)
	}
}

// A route keeps an account the pass doesn't know, or that is over, and gets
// no platform address there. A name from before accounts had sqids can look
// like one ("kass"): it is an account nobody has.
func TestNoAddressInAnAccountThatIsNotLive(t *testing.T) {
	for name, tc := range map[string]struct {
		acct    string
		retired bool
	}{"unknown": {otherAcct, false}, "retired": {otherAcct, true}, "a name": {"kass", false}} {
		t.Run(name, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			if tc.retired {
				putAccount(t, sc.s, otherID)
				if err := TombstoneAccount(context.Background(), sc.s, otherAcct, time.Unix(planNow, 0)); err != nil {
					t.Fatal(err)
				}
			}
			planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
			custom := routesOf("derby", tc.acct)[0]
			sc.upsert(t, custom)
			before := regSnapshot(t, sc.reg)
			var out bytes.Buffer
			log.SetOutput(&out)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			mustReconcile(t, sc.s, sc)
			if after := regSnapshot(t, sc.reg); after != before {
				t.Fatalf("routes changed:\nbefore %s\nafter  %s", before, after)
			}
			// The log says so, unless there was such an account.
			want := 1
			if tc.retired {
				want = 0
			}
			if said := strings.Count(out.String(), "route "+custom.Host+" of app derby is in account "+tc.acct+", which wasn't in this pass's list of accounts"); said != want {
				t.Fatalf("the log says %d times that it is in an account that isn't there, want %d\n%s", said, want, out.String())
			}
			if name != "unknown" {
				return
			}
			// Live, it gets one: only the account was missing.
			body := fmt.Sprintf(`{"id":%d,"sqid":%q,"name":"Other","created_at":"2026-08-02T09:00:00Z"}`, int64(otherID), otherAcct)
			planPut(t, sc.s, manifestKey(otherAcct), body)
			mustReconcile(t, sc.s, sc)
			if rt, err := sc.reg.Get("derby." + otherAcct + ".oncarlos.test"); err != nil || rt == nil || rt.Account != otherAcct {
				t.Fatalf("a live account got no address: %+v %v", rt, err)
			}
		})
	}
}

// The operator's account is built in. A file that says it was deleted, which
// only a person could write, gives its routes to nobody.
func TestTheOperatorsAccountIsNeverOver(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, manifestKey(OpsSqid), fmt.Sprintf(`{"id":1,"sqid":%q,"name":"Ops","deleted_at":"2026-08-02T09:00:00Z"}`, OpsSqid))
	putAccount(t, sc.s, otherID)
	for _, acct := range []string{OpsSqid, otherAcct} {
		planPut(t, sc.s, "apps/"+acct+"/derby/channels/stable.json", "{}")
	}
	custom := routesOf("derby", OpsSqid)[0]
	sc.upsert(t, custom)
	mustReconcile(t, sc.s, sc)
	if rt, err := sc.reg.Get(custom.Host); err != nil || rt == nil || rt.Account != OpsSqid {
		t.Fatalf("the operator's route went: %+v %v", rt, err)
	}
	if rt, err := sc.reg.Get("derby." + OpsSqid + ".oncarlos.test"); err != nil || rt == nil || rt.Account != OpsSqid {
		t.Fatalf("the operator's app got no address: %+v %v", rt, err)
	}
}

// The index is built, then the app changes while an account can't be read.
// Nothing is changed again after that, and the next good pass still acts on
// it: the failed pass did not use the change up.
func TestAFailedPassUsesUpNoChange(t *testing.T) {
	w := newIxWorld(t)
	for _, acct := range []string{ixAcctA, ixAcctB} {
		w.put(t, appKey2(acct, "blog")+"channels/stable.json", false)
	}
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	w.pass(t)
	w.pass(t) // the index is warm, and there is nothing left to do
	w.put(t, appKey2(ixAcctA, "blog")+"channels/canary/beta.json", false)
	w.ix.s.Requests.Reset()
	before := routeSummary(t, w.ix.reg)
	w.each(func(sc *ixScene) {
		// Spoiled on disk: a store wrapped to fail reads has no ListTop, and
		// the index would walk flat instead.
		file := sc.s.root + "/" + manifestKey(ixAcctB)
		good, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustStop(t, Reconcile(context.Background(), sc.s, sc.reg, sc.cfg), manifestKey(ixAcctB))
		if after := routeSummary(t, sc.reg); after != before {
			t.Fatalf("routes changed:\nbefore %s\nafter  %s", before, after)
		}
		if err := os.WriteFile(file, good, 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if n := w.ix.s.lists(s3meter.ClassAppsFlat); n != 0 {
		t.Fatalf("fixture: %d flat listings in the failed pass, so the index was not warm", n)
	}
	w.pass(t) // and equal to the flat twin, which keeps no index
	var canary bool
	routes, err := w.ix.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range routes {
		canary = canary || rt.Canary && rt.Account == ixAcctA
	}
	if !canary {
		t.Fatal("the canary that appeared during the failed pass was never minted")
	}
}

// Nor does what a retired account left in the bucket win it a route that is
// nobody's yet, even at its own address. A live account's address is its own.
func TestARetiredAccountIsGivenNoRoute(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	putAccount(t, sc.s, otherID)
	for _, acct := range []string{sc.sqid, otherAcct} {
		planPut(t, sc.s, "apps/"+acct+"/derby/channels/stable.json", "{}")
	}
	if err := TombstoneAccount(context.Background(), sc.s, otherAcct, time.Unix(planNow, 0)); err != nil {
		t.Fatal(err)
	}
	for acct, want := range map[string]string{otherAcct: "", sc.sqid: sc.sqid} {
		host := "www.derby." + acct + ".oncarlos.test"
		sc.upsert(t, registry.Route{Host: host, Kind: "static", App: "derby", Status: "ready", Channel: "stable"})
		mustReconcile(t, sc.s, sc)
		if rt, err := sc.reg.Get(host); err != nil || rt == nil || rt.Account != want {
			t.Fatalf("the route is %+v %v, want account %q", rt, err, want)
		}
	}
}

// A forward row is the forward phase's to write. One with no account is no
// change for this pass to make, so it doesn't cost a plan its "nothing to do".
func TestAForwardRowIsNoAccountToWrite(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
	if err := sc.reg.PutForward(registry.Route{Host: "derby.example.com", Kind: registry.KindForward, Slug: "derby", App: "derby",
		Region: registry.PlacementTarget("home"), Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	sc.read(t)
	if m := sc.plan(t); len(m) != 0 {
		t.Fatalf("the plan would write %q", m)
	}
}

// movedFirst is a registry where a migration writes the row just before the
// pass's own account write reaches it.
type movedFirst struct {
	*registry.Registry
	t    *testing.T
	acct string
}

func (m movedFirst) SetAccountIfUnchanged(ctx context.Context, listed registry.Route, acct string) (bool, error) {
	moveRoute(m.t, m.Registry, listed.Host, m.acct)
	return m.Registry.SetAccountIfUnchanged(ctx, listed, acct)
}

// A route that became a customer's after the pass listed it as nobody's
// stays the customer's, and the pass decides nothing more from that list.
func TestARouteMigratedMidPassKeepsItsAccount(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	putAccount(t, sc.s, otherID)
	sc.addConvergeable(t)
	sc.read(t)
	// What the move alone leaves.
	moveRoute(t, sc.reg, sc.blogHost(), otherAcct)
	moved := regSnapshot(t, sc.reg)
	moveRoute(t, sc.reg, sc.blogHost(), "")
	var purged []string
	mustStop(t, reconcileApps(context.Background(), sc.s, movedFirst{sc.reg, t, otherAcct}, sc.cfg, sc.keys, sc.known, sc.routes,
		func(_ context.Context, _ release.Store, acct, app string, _ time.Time) error {
			purged = append(purged, acct+"/"+app)
			return nil
		}), sc.blogHost())
	if rt, err := sc.reg.Get(sc.blogHost()); err != nil || rt == nil || rt.Account != otherAcct {
		t.Fatalf("the route is %+v %v, want account %s", rt, err, otherAcct)
	}
	if after := regSnapshot(t, sc.reg); after != moved || len(purged) != 0 {
		t.Fatalf("the pass went on, purged %v:\nwas %s\nnow %s", purged, moved, after)
	}
	// The next pass does the rest.
	mustReconcile(t, sc.s, sc)
	if rt, _ := sc.reg.Get("gone.example.com"); rt != nil {
		t.Fatalf("the trashed app's route survived the next pass: %+v", rt)
	}
}

// failingWrite is a registry where another writer gives the first unstamped
// route to an account, and the pass's own write to it then fails.
type failingWrite struct {
	*registry.Registry
	fail func(write func() (bool, error)) (bool, error)
}

func (f failingWrite) SetAccountIfUnchanged(ctx context.Context, listed registry.Route, acct string) (bool, error) {
	if listed.Host != "a.till.example.com" {
		return f.Registry.SetAccountIfUnchanged(ctx, listed, acct)
	}
	return f.fail(func() (bool, error) { return f.Registry.SetAccountIfUnchanged(ctx, listed, acct) })
}

// A pass whose account write fails can't tell whether the route is still the
// one it listed. It decides nothing more, and the next pass does the work.
func TestAPassStopsWhenItsAccountWriteFails(t *testing.T) {
	exec := func(t *testing.T, db interface {
		Exec(string, ...any) (sql.Result, error)
	}, q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const take = `UPDATE routes SET account = ? WHERE host = 'a.till.example.com'`
	for name, fail := range map[string]func(t *testing.T, db *sql.DB, cancel func(), write func() (bool, error)) (bool, error){
		"cancelled just before": func(t *testing.T, db *sql.DB, cancel func(), write func() (bool, error)) (bool, error) {
			exec(t, db, take, otherAcct)
			cancel()
			return write()
		},
		"cancelled while it waits for the other writer": func(t *testing.T, db *sql.DB, cancel func(), write func() (bool, error)) (bool, error) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			exec(t, tx, take, otherAcct)
			time.AfterFunc(50*time.Millisecond, cancel)
			ok, werr := write()
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			return ok, werr
		},
		"failed by the store": func(t *testing.T, db *sql.DB, _ func(), _ func() (bool, error)) (bool, error) {
			exec(t, db, take, otherAcct)
			return false, errors.New("disk I/O error")
		},
	} {
		t.Run(name, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			putAccount(t, sc.s, otherID)
			sc.addConvergeable(t)
			sc.addEligible(t)
			sc.upsert(t, registry.Route{Host: "a.till.example.com", Kind: "service", App: "till", Status: "ready", Addr: "127.0.0.1:8500"})
			sc.read(t)
			moveRoute(t, sc.reg, "a.till.example.com", otherAcct)
			moved := regSnapshot(t, sc.reg)
			moveRoute(t, sc.reg, "a.till.example.com", "")
			db, err := sql.Open("sqlite", sc.reg.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failed := 0
			reg := failingWrite{sc.reg, func(write func() (bool, error)) (bool, error) {
				ok, err := fail(t, db, cancel, write)
				if err != nil {
					failed++
				}
				return ok, err
			}}
			mustStop(t, reconcileApps(ctx, sc.s, reg, sc.cfg, sc.keys, sc.known, sc.routes,
				func(_ context.Context, _ release.Store, acct, app string, _ time.Time) error {
					t.Errorf("the pass went on and asked for the purge of %s/%s", acct, app)
					return nil
				}), "a.till.example.com")
			if failed != 1 {
				t.Fatalf("fixture: the write failed %d times, want once", failed)
			}
			if after := regSnapshot(t, sc.reg); after != moved {
				t.Fatalf("the pass went on:\nwas %s\nnow %s", moved, after)
			}
			mustReconcile(t, sc.s, sc)
			for host, want := range map[string]string{
				"a.till.example.com": otherAcct, sc.blogHost(): sc.sqid,
				"till." + otherAcct + ".oncarlos.test": otherAcct, "blog." + sc.sqid + ".oncarlos.test": sc.sqid,
				"till." + OpsSqid + ".oncarlos.test": "none", "gone.example.com": "none", "old.blog." + sc.sqid + ".oncarlos.test": "none",
			} {
				got := "none"
				if rt, err := sc.reg.Get(host); err != nil {
					t.Fatal(err)
				} else if rt != nil {
					got = rt.Account
				}
				if got != want {
					t.Errorf("after the next pass %s is in account %q, want %q", host, got, want)
				}
			}
		})
	}
}

// Which routes count as a customer's.
func TestCustomerRoute(t *testing.T) {
	for acct, want := range map[string]bool{
		otherAcct: true, OpsSqid: false, "": false,
		"ops": false, "paul": false, "paul@example.com": false, // names, from before accounts had sqids
	} {
		if got := CustomerRoute(registry.Route{Account: acct}); got != want {
			t.Errorf("%q = %v, want %v", acct, got, want)
		}
	}
}

// A pass says once that a route is in an account it doesn't know, whichever way
// it goes: flat; over the index with nothing to do; and over the index with a
// change planned, which runs the steps a second time over the bucket.
func TestAPassNamesARouteOutsideItsAccountsOnce(t *testing.T) {
	w := newIxWorld(t)
	stray := registry.Route{Host: "derby.example.com", Kind: "static", App: "derby", Account: otherAcct, Status: "ready", Channel: "stable"}
	w.upsert(t, stray)
	pass := func(what string, sc *ixScene) string {
		t.Helper()
		var out bytes.Buffer
		log.SetOutput(&out)
		defer log.SetOutput(os.Stderr)
		if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(out.String(), "route "+stray.Host+" of app derby is in account "+otherAcct+","); n != 1 {
			t.Fatalf("%s: said %d times, want once\n%s", what, n, out.String())
		}
		return out.String()
	}
	pass("flat", w.flat)
	if out := pass("index, nothing to do", w.ix); strings.Contains(out, "reconciling from the bucket") {
		t.Fatalf("fixture: the pass went to the bucket:\n%s", out)
	}
	w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
	w.upsert(t, registry.Route{Host: "blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"})
	if out := pass("index, a change planned", w.ix); !strings.Contains(out, "reconciling from the bucket") {
		t.Fatalf("fixture: the pass had nothing to do:\n%s", out)
	}
}

// moveRoute puts a host's route in an account, from the row as it is now.
func moveRoute(t *testing.T, reg *registry.Registry, host, acct string) {
	t.Helper()
	rt, err := reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("route %s: %+v, %v", host, rt, err)
	}
	if ok, err := reg.SetAccountIfUnchanged(context.Background(), *rt, acct); err != nil || !ok {
		t.Fatalf("move %s to %q: %v, %v", host, acct, ok, err)
	}
}
