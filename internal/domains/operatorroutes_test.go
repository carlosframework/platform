package domains

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// captureLog is everything run logs.
func captureLog(t *testing.T, run func()) string {
	t.Helper()
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	run()
	return out.String()
}

// operatorRoutes is app's routes as an operator files them, one of each kind,
// in acct: "" or the operator's.
func operatorRoutes(app, acct string) []registry.Route {
	base := registry.Route{App: app, Account: acct, Status: "ready", CreatedAt: 1700000000}
	static, service, inst := base, base, base
	static.Host, static.Kind, static.Channel = "static."+app+".example.com", "static", "stable"
	service.Host, service.Kind, service.Addr = "service."+app+".example.com", "service", "127.0.0.1:9"
	inst.Host, inst.Kind, inst.Socket = "one."+app+".example.com", "instance", "/run/carlos/one.sock"
	return []registry.Route{static, service, inst}
}

// accountsOf is the account each route is in now, or "gone".
func accountsOf(t *testing.T, reg *registry.Registry, routes ...registry.Route) string {
	t.Helper()
	var out []string
	for _, rt := range routes {
		got, err := reg.Get(rt.Host)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil {
			out = append(out, "gone")
			continue
		}
		out = append(out, got.Account)
	}
	return strings.Join(out, ",")
}

// giveAway is what `carlos add --app <app> --account-id <acct> <host>` does to a route.
func giveAway(t *testing.T, reg *registry.Registry, acct string, routes ...registry.Route) {
	t.Helper()
	for _, rt := range routes {
		now, err := reg.Get(rt.Host)
		if err != nil || now == nil {
			t.Fatalf("%s: %+v %v", rt.Host, now, err)
		}
		if ok, err := reg.SetAccountIfUnchanged(context.Background(), *now, acct); err != nil || !ok {
			t.Fatalf("give %s to %s: %v %v", rt.Host, acct, ok, err)
		}
	}
}

// An operator's route and a customer's app of the same name are separate. The
// route stays as it is while the app is up and once it's in the trash, and the
// app gets no address from it.
func TestAnAppOfTheSameNameLeavesAnOperatorsRoute(t *testing.T) {
	for _, acct := range []string{"", OpsSqid} {
		for _, key := range []string{"channels/stable.json", "logs/2026-12-01/a.log"} {
			t.Run(acct+" "+key, func(t *testing.T) {
				sc := newPlanScene(t, planCfg(nil))
				filed := operatorRoutes("derby", acct)
				sc.upsert(t, filed...)
				planPut(t, sc.s, "apps/"+sc.sqid+"/derby/"+key, "{}")
				want := strings.Join([]string{acct, acct, acct}, ",")
				check := func(when string) {
					t.Helper()
					mustReconcile(t, sc.s, sc)
					if got := accountsOf(t, sc.reg, filed...); got != want {
						t.Fatalf("%s: accounts %s, want %s", when, got, want)
					}
					if rt, err := sc.reg.Get("derby." + sc.sqid + ".oncarlos.test"); err != nil || rt != nil {
						t.Fatalf("%s: the customer got an address: %+v %v", when, rt, err)
					}
				}
				check("shipped")
				sc.trash(t, "derby", time.Unix(planNow, 0).Add(-time.Hour))
				check("trashed")
			})
		}
	}
}

// Whose a route in no customer's account is, and which one is named as
// waiting for an operator.
func TestAnOperatorsRoute(t *testing.T) {
	const host = "derby.example.com"
	for _, c := range []struct {
		name          string
		host, account string   // the row
		holds         []string // accounts with files under the name; "me" is the customer
		want          string
		waits         bool
	}{
		{"one customer has the name", host, OpsSqid, []string{"me"}, OpsSqid, true},
		{"one customer has the name, unowned", host, "", []string{"me"}, "", true},
		{"two do", host, OpsSqid, []string{"me", "other"}, OpsSqid, true},
		{"the operator does too", host, OpsSqid, []string{OpsSqid, "me"}, OpsSqid, false},
		{"the operator does too, unowned", host, "", []string{OpsSqid, "me"}, "", true},
		{"only the operator does", host, "", []string{OpsSqid}, OpsSqid, false},
		{"nobody does", host, "", nil, OpsSqid, false},
		{"nobody does, the operator's", host, OpsSqid, nil, OpsSqid, false},
		{"an old name, only the operator", host, "ops", []string{OpsSqid}, OpsSqid, false},
		{"an old address, one customer", host, "them@example.com", []string{"me"}, "them@example.com", true},
		{"on the customer's address", "www.derby.ME.oncarlos.test", OpsSqid, []string{"me"}, "me", false},
		{"on the customer's address, unowned, both have the name", "www.derby.ME.oncarlos.test", "", []string{OpsSqid, "me"}, "me", false},
		{"on the customer's address, the operator's with files", "www.derby.ME.oncarlos.test", OpsSqid, []string{OpsSqid, "me"}, OpsSqid, false},
		{"on the customer's address, who hasn't the name", "www.derby.ME.oncarlos.test", OpsSqid, []string{"other"}, OpsSqid, true},
		{"on the operator's address", "www.derby.bab.oncarlos.test", OpsSqid, []string{"me"}, OpsSqid, true},
		{"a customer's", host, "me", []string{"other"}, "me", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			putAccount(t, sc.s, otherID)
			sq := func(n string) string {
				switch n {
				case "me":
					return sc.sqid
				case "other":
					return otherAcct
				}
				return n
			}
			rt := registry.Route{Host: strings.Replace(c.host, "ME", sc.sqid, 1), Kind: "service", App: "derby", Account: sq(c.account), Status: "pending", Addr: "127.0.0.1:9"}
			sc.upsert(t, rt)
			var held []string
			for _, n := range c.holds {
				planPut(t, sc.s, "apps/"+sq(n)+"/derby/channels/stable.json", "{}")
				held = append(held, sq(n))
			}
			for pass := 1; pass <= 2; pass++ {
				said := captureLog(t, func() { mustReconcile(t, sc.s, sc) })
				if got := accountsOf(t, sc.reg, rt); got != sq(c.want) {
					t.Fatalf("pass %d: account %q, want %q", pass, got, sq(c.want))
				}
				waits := strings.Contains(said, "route "+rt.Host+" of app derby is in no customer's account, and stays so.") &&
					strings.Contains(said, "run: carlos add --app derby --account-id <account> "+rt.Host+"\n")
				for _, a := range held {
					waits = waits && strings.Contains(said, a)
				}
				if waits != c.waits || !waits && strings.Contains(said, "route "+rt.Host) {
					t.Fatalf("pass %d: named as waiting %v, want %v:\n%s", pass, waits, c.waits, said)
				}
			}
		})
	}
}

// The lines come once a pass, though an indexed pass runs its steps twice, and
// a pass that ends early has them too.
func TestAWaitingRouteIsNamedOnceAPass(t *testing.T) {
	const line = "route a.example.com of app derby is in no customer's account"
	for _, indexed := range []bool{true, false} {
		sc := newIxScene(t, indexed)
		planPut(t, sc.s, "apps/"+ixAcctA+"/derby/logs/a.log", "{}")
		for _, rt := range []registry.Route{
			{Host: "a.example.com", Kind: "service", App: "derby", Account: OpsSqid, Status: "pending", Addr: "127.0.0.1:9"},
			{Host: "b.example.com", Kind: "service", App: "new", Status: "pending", Addr: "127.0.0.1:9"}, // a change
		} {
			if err := sc.reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		for pass := 1; pass <= 2; pass++ {
			said := captureLog(t, func() {
				if err := Reconcile(context.Background(), sc.s, sc.reg, sc.cfg); err != nil {
					t.Fatal(err)
				}
			})
			if n := strings.Count(said, line); n != 1 {
				t.Fatalf("indexed %v, pass %d: named %d times, want once:\n%s", indexed, pass, n, said)
			}
		}
	}
}

// What the pass made from a record, or a platform address, isn't offered to
// anybody.
func TestARecordsRouteIsOfferedToNobody(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
	rt := registry.Route{Host: "one.example.com", Kind: "instance", App: "derby", Account: OpsSqid, Status: "ready",
		Provisioned: true, Socket: "/run/carlos/one.sock", Channel: "stable"}
	sc.upsert(t, rt)
	said := captureLog(t, func() { mustReconcile(t, sc.s, sc) })
	if got := accountsOf(t, sc.reg, rt); got != OpsSqid || strings.Contains(said, "route "+rt.Host) {
		t.Fatalf("the record's route is in %s:\n%s", got, said)
	}
}

// An operator gives their route to a customer. The customer gets the route and
// an address. The address the operator had for the app stays the operator's,
// and the edge refuses it with no route of theirs behind it, so every pass says
// so and what to run, until somebody does. Then it stays gone.
func TestTheOperatorsOwnAddressAfterAGift(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	filed := operatorRoutes("derby", OpsSqid)[1:2] // a service, at a TCP address
	sc.upsert(t, filed...)
	mustReconcile(t, sc.s, sc)
	own, theirs := registry.Route{Host: "derby.bab.oncarlos.test"}, registry.Route{Host: "derby." + sc.sqid + ".oncarlos.test"}
	planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
	const left = "derby.bab.oncarlos.test is the operator's platform address for app derby, and the operator has no route of their own left for that app, so the address may no longer answer. " +
		"If the app's route was given to a customer, run: carlos remove derby.bab.oncarlos.test\n"
	pass := func(when, want string, named bool) {
		t.Helper()
		said := captureLog(t, func() { mustReconcile(t, sc.s, sc) })
		if got := accountsOf(t, sc.reg, filed[0], theirs, own); got != want {
			t.Fatalf("%s: accounts %s, want %s", when, got, want)
		}
		if strings.Contains(said, left) != named {
			t.Fatalf("%s: the address is named %v, want %v:\n%s", when, !named, named, said)
		}
	}
	pass("before", "bab,gone,bab", false)
	giveAway(t, sc.reg, sc.sqid, filed...)
	for range 2 {
		pass("given", sc.sqid+","+sc.sqid+",bab", true)
	}
	if rt, err := sc.reg.Get(own.Host); err != nil || rt.Addr != "127.0.0.1:9" {
		t.Fatalf("the operator's address: %+v %v", rt, err)
	}
	sc.trash(t, "derby", time.Unix(planNow, 0).Add(-time.Hour))
	pass("trashed by the customer", "gone,gone,bab", true)
	pass("trashed by the customer, again", "gone,gone,bab", true)
	if err := sc.reg.Delete(own.Host); err != nil { // carlos remove
		t.Fatal(err)
	}
	pass("removed", "gone,gone,gone", false)
	pass("removed, again", "gone,gone,gone", false)
}

// An address isn't offered for removal when its hostname names a customer, when
// it's a canary's, which goes with its channel, or when the operator still has a
// route of the app under their old name.
func TestAnAddressThatIsNotLeftOver(t *testing.T) {
	for _, holds := range []bool{false, true} {
		sc := newPlanScene(t, planCfg(nil))
		platform := func(app, acct string) registry.Route {
			return registry.Route{Host: app + "." + acct + ".oncarlos.test", Kind: "service", App: app, Account: OpsSqid, Status: "ready", Addr: "127.0.0.1:9", Platform: true}
		}
		canary := platform("cricket", OpsSqid)
		canary.Host, canary.Channel, canary.Canary = "new."+canary.Host, "canary/new", true
		sc.upsert(t, platform("derby", sc.sqid), platform("bowler", OpsSqid), canary,
			registry.Route{Host: "bowler.example.com", Kind: "service", App: "bowler", Account: "ops", Status: "ready", Addr: "127.0.0.1:9"})
		for _, app := range []string{"derby", "bowler", "cricket"} {
			planPut(t, sc.s, "apps/"+sc.sqid+"/"+app+"/channels/stable.json", "{}")
			if holds {
				planPut(t, sc.s, "apps/bab/"+app+"/channels/stable.json", "{}")
			}
		}
		said := captureLog(t, func() { mustReconcile(t, sc.s, sc) })
		if strings.Contains(said, "carlos remove") {
			t.Fatalf("the operator has files %v:\n%s", holds, said)
		}
	}
}

// The pass never asks for the list of assignments, which is for imports: one
// that names a customer moves nothing, and one that can't be read holds up
// nothing. The operator's live canary and their trash go as they always did.
func TestThePassReadsNoAssignments(t *testing.T) {
	for _, body := range []string{"", "{"} {
		sc := newPlanScene(t, planCfg(nil))
		if body == "" {
			body = `{"v":1,"names":{"derby":{"account":"` + sc.sqid + `","app":"derby"}}}`
		}
		filed := operatorRoutes("derby", OpsSqid)
		blog := operatorRoutes("blog", OpsSqid)[:1]
		gone := operatorRoutes("gone", OpsSqid)
		sc.upsert(t, append(append(append([]registry.Route{}, filed...), blog...), gone...)...)
		planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
		planPut(t, sc.s, "apps/bab/blog/channels/canary/new.json", "{}")
		planPut(t, sc.s, "apps/bab/gone/channels/stable.json", "{}")
		if err := release.TrashApp(context.Background(), sc.s, OpsSqid, "gone", "owner@example.com", time.Unix(planNow, 0).Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		bad := &badRead{Store: sc.s, key: seeds.LegacyOwnersKey, body: body, left: 1}
		for range 2 {
			mustReconcile(t, bad, sc)
			if bad.left != 1 {
				t.Fatal("the pass read the assignments")
			}
			if got := accountsOf(t, sc.reg, filed...); got != "bab,bab,bab" {
				t.Fatalf("the operator's routes: %s", got)
			}
			if got := accountsOf(t, sc.reg, blog[0], registry.Route{Host: "new.blog.bab.oncarlos.test"}); got != "bab,bab" {
				t.Fatalf("the operator's live canary: %s", got)
			}
			if got := accountsOf(t, sc.reg, gone...); got != "gone,gone,gone" {
				t.Fatalf("the operator's trash: %s", got)
			}
		}
	}
}

// An apps domain set with a dot at its end names the same accounts as one
// without. The operator's own address stays theirs, whoever ships the name,
// and a customer's is the customer's.
func TestADottedAppsDomainNamesTheSameAccounts(t *testing.T) {
	sc := newPlanScene(t, planCfg(nil))
	sc.cfg.AppsDomain = "oncarlos.test."
	own := registry.Route{Host: "derby.bab.oncarlos.test", Kind: "service", App: "derby", Account: OpsSqid, Status: "ready", Addr: "127.0.0.1:9", Platform: true}
	theirs := registry.Route{Host: "www.derby." + sc.sqid + ".oncarlos.test", Kind: "service", App: "derby", Account: OpsSqid, Status: "ready", Addr: "127.0.0.1:9"}
	filed := append(operatorRoutes("derby", OpsSqid), own, theirs)
	sc.upsert(t, filed...)
	planPut(t, sc.s, "apps/"+sc.sqid+"/derby/channels/stable.json", "{}")
	for range 2 {
		mustReconcile(t, sc.s, sc)
		if got := accountsOf(t, sc.reg, filed...); got != "bab,bab,bab,bab,"+sc.sqid {
			t.Fatalf("accounts %s", got)
		}
	}
}
