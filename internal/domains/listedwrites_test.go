package domains

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// otherWriter is a registry where somebody else writes just before one of the
// pass's own writes, or where one of them fails. Once a write hasn't landed,
// the only ones that may follow are the rest of the trash removals.
type otherWriter struct {
	*registry.Registry
	mode    string
	t       *testing.T
	stopped string // the write that didn't land
	host    string // and its hostname
}

func (z *otherWriter) landed(what string, ok bool, err error) (bool, error) {
	if !ok || err != nil {
		z.stopped = what
		z.host = what[strings.LastIndex(what, " ")+1:]
	}
	return ok, err
}

func (z *otherWriter) mayWrite(what string) {
	if z.stopped != "" {
		z.t.Errorf("the pass went on to %s after it couldn't %s", what, z.stopped)
	}
}

func (z *otherWriter) take(rt registry.Route) {
	rt.Account, rt.App, rt.Platform, rt.Canary = otherAcct, "theirs", false, false
	if err := z.Registry.Upsert(rt); err != nil {
		z.t.Fatal(err)
	}
}

func (z *otherWriter) DeleteIfUnchanged(rt registry.Route) (bool, error) {
	if rt.Canary {
		z.mayWrite("remove " + rt.Host)
	}
	switch {
	case z.mode == "trash: the delete fails" && rt.Host == "gone.example.com", z.mode == "retired canary: the delete fails" && rt.Canary:
		return z.landed("remove "+rt.Host, false, errors.New("disk I/O error"))
	case z.mode == "trash: the row is another account's" && rt.Host == "gone.example.com",
		z.mode == "retired canary: the row is another account's" && rt.Canary:
		z.take(rt)
	case z.mode == "retired canary: the row is an operator's own" && rt.Canary:
		own := rt // same app, same hostname, no longer the pass's
		own.Platform, own.Canary = false, false
		if err := z.Registry.Upsert(own); err != nil {
			z.t.Fatal(err)
		}
	}
	ok, err := z.Registry.DeleteIfUnchanged(rt)
	return z.landed("remove "+rt.Host, ok, err)
}

func (z *otherWriter) AddPlatformRoute(rt, source registry.Route) (bool, error) {
	z.mayWrite("add " + rt.Host)
	if z.mode == "mint: the write fails" && !rt.Canary || z.mode == "canary mint: the write fails" && rt.Canary {
		return z.landed("add "+rt.Host, false, errors.New("disk I/O error"))
	}
	if z.mode == "mint: the hostname is taken" && !rt.Canary || z.mode == "canary mint: the hostname is taken" && rt.Canary {
		n := rt
		n.Addr = "127.0.0.1:9999"
		z.take(n)
	}
	if z.mode == "mint: the source is another account's" && !rt.Canary {
		z.take(source)
	}
	ok, err := z.Registry.AddPlatformRoute(rt, source)
	return z.landed("add "+rt.Host, ok, err)
}

// importSeed is addJournaled's.
const importSeed = "sd_aaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestThePassWritesOnlyWhatItListed(t *testing.T) {
	for _, mode := range []string{"trash: the delete fails", "trash: the row is another account's",
		"trash: an import on it is journaled", "trash: a rolled back import is still journaled", "mint: the hostname is taken", "mint: the source is another account's",
		"mint: the write fails", "canary mint: the hostname is taken", "canary mint: the write fails", "retired canary: the delete fails",
		"retired canary: the row is another account's", "retired canary: the row is an operator's own"} {
		t.Run(mode, func(t *testing.T) {
			sc := newPlanScene(t, planCfg(nil))
			putAccount(t, sc.s, otherID)
			sc.addConvergeable(t)
			journaled := strings.HasSuffix(mode, " journaled")
			if journaled {
				sc.addJournaled(t)
			}
			if mode == "trash: a rolled back import is still journaled" {
				for _, err := range []error{sc.reg.CloseImportGate("a.shop.example.com", importSeed, 1), sc.reg.RestoreImportRoute("a.shop.example.com", importSeed)} {
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			// A second retired canary, so there's always something left to do.
			older := *mustGet(t, sc.reg, "old.blog."+sc.sqid+".oncarlos.test")
			older.Host, older.Channel = "older.blog."+sc.sqid+".oncarlos.test", "canary/older"
			if err := sc.reg.Upsert(older); err != nil {
				t.Fatal(err)
			}
			// A second trashed route after the first one, and an app due its purge.
			const last = "zgone.example.com"
			sc.upsert(t, registry.Route{Host: last, Kind: "service", App: "gone", Account: sc.sqid, Status: "ready", Addr: "127.0.0.1:8403"})
			sc.addEligible(t)
			sc.read(t)
			// While an import on it is journaled, the trashed app's row stays as it is.
			const held = "a.shop.example.com"
			var was registry.Route
			if journaled {
				was = *mustGet(t, sc.reg, held)
			}
			for pass := 1; pass <= 4; pass++ {
				if pass == 4 && journaled {
					end := sc.reg.CommitImport
					if mode == "trash: a rolled back import is still journaled" {
						end = sc.reg.DeleteImportJournal
					}
					if err := end(held, importSeed); err != nil {
						t.Fatal(err)
					}
				}
				var purged []string
				reg := &otherWriter{Registry: sc.reg, mode: mode, t: t}
				if pass > 1 {
					reg.mode = ""
					sc.read(t)
				}
				err := reconcileApps(context.Background(), sc.s, reg, sc.cfg, sc.keys, sc.known, sc.routes,
					func(_ context.Context, _ release.Store, _, app string, _ time.Time) error {
						purged = append(purged, app)
						return nil
					})
				if rt, _ := sc.reg.Get(last); rt != nil || !slices.Equal(purged, []string{"derp"}) {
					t.Errorf("pass %d: the pass left the last trashed route (%+v) or the purge (%q) undone", pass, rt, purged)
				}
				if rt, _ := sc.reg.Get(held); pass < 4 && journaled && (rt == nil || *rt != was) {
					t.Errorf("pass %d: the row of a journaled import was %+v and is %+v", pass, was, rt)
				} else if pass == 4 && rt != nil {
					t.Errorf("the trashed app's row outlived its import's journal: %+v", rt)
				}
				if reg.stopped != "" {
					mustStop(t, err, reg.host)
				} else if err != nil {
					t.Fatalf("pass %d: every write landed, and it returned %v", pass, err)
				}
				if stops := !journaled; pass == 1 && stops != (reg.stopped != "") {
					t.Errorf("the write that didn't land: %q; want one: %v", reg.stopped, stops)
				}
				for _, host := range []string{"gone." + sc.sqid + ".oncarlos.test", "shop." + sc.sqid + ".oncarlos.test"} {
					if rt, _ := sc.reg.Get(host); rt != nil {
						t.Errorf("pass %d: %s serves a trashed app from %s", pass, host, rt.Addr+rt.Socket)
					}
				}
				kept := map[string]string{"mint: the hostname is taken": "blog." + sc.sqid + ".oncarlos.test",
					"canary mint: the hostname is taken":           "beta.blog." + sc.sqid + ".oncarlos.test",
					"retired canary: the row is another account's": "old.blog." + sc.sqid + ".oncarlos.test",
					"retired canary: the row is an operator's own": "old.blog." + sc.sqid + ".oncarlos.test"}[mode]
				if kept != "" {
					if rt, _ := sc.reg.Get(kept); rt == nil || rt.Platform {
						t.Errorf("pass %d: the other writer's route at %s is lost: %+v", pass, kept, rt)
					}
				}
				if rt, _ := sc.reg.Get("blog." + sc.sqid + ".oncarlos.test"); mode == "mint: the source is another account's" && rt != nil {
					t.Errorf("pass %d: %s was copied from a route that is another account's", pass, rt.Host)
				}
				// Stopping leaves work, and a later pass does it.
				if pass == 3 && mode != "mint: the source is another account's" {
					if rt, _ := sc.reg.Get("beta.blog." + sc.sqid + ".oncarlos.test"); rt == nil {
						t.Errorf("the canary's address was never added")
					}
					if rt, _ := sc.reg.Get(older.Host); rt != nil && rt.Platform {
						t.Errorf("the retired canary's address is still there: %+v", rt)
					}
					if rt, _ := sc.reg.Get("gone.example.com"); rt != nil && rt.App == "gone" {
						t.Errorf("the trashed app's route is still there: %+v", rt)
					}
				}
			}
		})
	}
}

// mustStop fails unless err says the pass stopped at that hostname or key.
func mustStop(t *testing.T, err error, at string) {
	t.Helper()
	var stop *Stopped
	if !errors.As(err, &stop) || stop.At != at || stop.Why == "" {
		t.Fatalf("the pass returned %v, want a stop at %s", err, at)
	}
}

func mustGet(t *testing.T, reg *registry.Registry, host string) *registry.Route {
	t.Helper()
	rt, err := reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("route %s: %v, %v", host, rt, err)
	}
	return rt
}
