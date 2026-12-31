package domains

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// A damaged forward row can't be repaired by the pass, and may stay for good. So
// it doesn't hold up anybody else's work, and it isn't silent either: every pass
// logs it, and returns a stop for the caller to count. The indexed pass does the
// same as the flat one.
func TestADamagedForwardRowHoldsUpNothing(t *testing.T) {
	canaryOld := "old.zoo." + ixAcctA + ".oncarlos.test"
	for name, damage := range map[string]string{
		"it has an address": `UPDATE routes SET kind = 'forward', addr = '127.0.0.1:9' WHERE host = 'a.blog.example.com'`,
		"it has a socket":   `UPDATE routes SET kind = 'forward', addr = '', socket = '/run/x.sock' WHERE host = 'a.blog.example.com'`,
		"it is a canary's":  `UPDATE routes SET kind = 'forward', platform = 1, canary = 1, channel = 'canary/x', addr = '' WHERE host = 'a.blog.example.com'`,
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			log.SetOutput(&out)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			w := newIxWorld(t)
			w.pass(t)
			w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
			w.upsert(t, registry.Route{Host: "a.blog.example.com", Kind: "service", Addr: "127.0.0.1:9", App: "blog", Account: ixAcctA, Status: "ready"})
			w.each(func(sc *ixScene) {
				damageRow(t, sc.reg, damage)
			})
			both := func(when string) {
				t.Helper()
				w.each(func(sc *ixScene) {
					out.Reset()
					mustStop(t, Reconcile(context.Background(), sc.s, sc.reg, sc.cfg), "a.blog.example.com")
					if !strings.Contains(out.String(), "route a.blog.example.com is a damaged forward row") {
						t.Errorf("%s: the log doesn't name it:\n%s", when, out.String())
					}
					if rt, _ := sc.reg.Get("blog." + ixAcctA + ".oncarlos.test"); rt != nil {
						t.Errorf("%s: an address was copied from the damaged row: %+v", when, rt)
					}
					if rt := mustGet(t, sc.reg, "a.blog.example.com"); !rt.IsForward() {
						t.Errorf("%s: the damaged row was written: %+v", when, rt)
					}
				})
			}
			both("nothing else to do")
			w.put(t, appKey2(ixAcctA, "zoo")+"channels/stable.json", false)
			w.upsert(t, registry.Route{Host: "zoo.example.com", Kind: "static", App: "zoo", Account: ixAcctA, Status: "ready", Channel: "stable"},
				registry.Route{Host: canaryOld, Kind: "static", App: "zoo", Account: ixAcctA, Status: "ready", Channel: "canary/old", Platform: true, Canary: true})
			both("an app after it needs an address")
			w.each(func(sc *ixScene) {
				mustGet(t, sc.reg, "zoo."+ixAcctA+".oncarlos.test")
				if rt, _ := sc.reg.Get(canaryOld); rt != nil {
					t.Errorf("the retired canary after it is still there: %+v", rt)
				}
			})
		})
	}
}

// Its hostname is taken all the same. An address that would go there is passed
// over, and the pass goes on to the rest.
func TestADamagedForwardRowKeepsItsHostname(t *testing.T) {
	apex, canary := "blog."+ixAcctA+".oncarlos.test", "x.blog."+ixAcctA+".oncarlos.test"
	old := "old.blog." + ixAcctA + ".oncarlos.test"
	for at, other := range map[string]string{apex: canary, canary: apex} {
		t.Run(at, func(t *testing.T) {
			log.SetOutput(io.Discard)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			w := newIxWorld(t)
			w.pass(t)
			w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
			w.put(t, appKey2(ixAcctA, "blog")+"channels/canary/x.json", false)
			w.upsert(t, registry.Route{Host: "b.blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"},
				registry.Route{Host: at, Kind: "service", App: "blog", Account: ixAcctA, Status: "ready"},
				registry.Route{Host: old, Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "canary/old", Platform: true, Canary: true})
			w.each(func(sc *ixScene) {
				damageRow(t, sc.reg, `UPDATE routes SET kind = 'forward', addr = '127.0.0.1:9' WHERE host = '`+at+`'`)
				mustStop(t, Reconcile(context.Background(), sc.s, sc.reg, sc.cfg), at)
				mustGet(t, sc.reg, other)
				if rt := mustGet(t, sc.reg, at); !rt.IsForward() {
					t.Errorf("the damaged row was written: %+v", rt)
				}
				if rt, _ := sc.reg.Get(old); rt != nil {
					t.Errorf("the pass ended before it removed the retired canary: %+v", rt)
				}
			})
		})
	}
}

// A demo has one address, its own, and the pass knows a demo from its row. A
// damaged row is still that, so a second route of the app gets it no address.
func TestADemosDamagedForwardRowIsStillADemos(t *testing.T) {
	canaryOld := "old.zoo." + ixAcctA + ".oncarlos.test"
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w := newIxWorld(t)
	w.pass(t)
	w.put(t, appKey2(ixAcctA, "blog")+"channels/stable.json", false)
	w.put(t, appKey2(ixAcctA, "blog")+"channels/canary/x.json", false)
	w.upsert(t, registry.Route{Host: "a.blog.example.com", Kind: "service", App: "blog", Account: ixAcctA, Status: "ready"},
		registry.Route{Host: "b.blog.example.com", Kind: "static", App: "blog", Account: ixAcctA, Status: "ready", Channel: "stable"},
		registry.Route{Host: canaryOld, Kind: "static", App: "zoo", Account: ixAcctA, Status: "ready", Channel: "canary/old", Platform: true, Canary: true})
	w.each(func(sc *ixScene) {
		damageRow(t, sc.reg, `UPDATE routes SET kind = 'forward', demo_id = 'd1', addr = '127.0.0.1:9' WHERE host = 'a.blog.example.com'`)
		mustStop(t, Reconcile(context.Background(), sc.s, sc.reg, sc.cfg), "a.blog.example.com")
		for _, host := range []string{"blog." + ixAcctA + ".oncarlos.test", "x.blog." + ixAcctA + ".oncarlos.test"} {
			if rt := sc.route(t, host); rt != nil {
				t.Errorf("a demo app got the address %+v", rt)
			}
		}
		if rt := sc.route(t, canaryOld); rt != nil {
			t.Errorf("the pass ended before it removed another app's retired canary: %+v", rt)
		}
	})
}

func damageRow(t *testing.T, reg *registry.Registry, q string) {
	t.Helper()
	db, err := sql.Open("sqlite", reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), q); err != nil {
		t.Fatal(err)
	}
}
