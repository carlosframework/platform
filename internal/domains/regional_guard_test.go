package domains

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The pair guard (#447, ruling 7). For every regional claim a box has read,
// its regional_domains rows exist as a whole set or not at all: a catch-all
// claim's apex and "*.<apex>" both or neither, any other claim's apex alone.
// Stated over a pass:
//
//   - a claim the pass read ends with exactly the rows it desires, or with
//     the rows it had before the pass (a set write that failed), and then
//     the pass is incomplete;
//   - a claim listed but not read keeps its rows as they were;
//   - a claim no longer listed ends with no row, or (a failed removal) the
//     rows it had, and then the pass is incomplete;
//   - whatever a claim holds is one whole set: a star never without its
//     apex, every row of the set with the same target, account, app and
//     region; and once the current claim's own set has landed, exactly
//     that claim's keys (the pair for a catch-all, the apex otherwise).
//
// It runs the real derivation over a real registry, with faults injected as
// triggers on the registry's own SQLite file, over seeded random sequences of
// claim sets (created, detached, recreated with other capabilities), target
// routes (qualifying, not ready, gone), unreadable claims and failing writes.
// CARLOS_REGIONAL_GUARD_SEED replays one seed; every failure prints it.

// guardClaims are the regional claims a run draws from. www.shop.example.com
// sits under shop.example.com's star: a separate claim whose rows must never
// be mixed up with the star row.
var guardClaims = []struct{ apex, uk string }{
	{"shop.example.com", "shop-uk.example.net"},
	{"www.shop.example.com", "www-uk.example.net"},
	{"shop.example.net", "net-uk.example.net"},
}

// guardStore is the deployment bucket with some claim reads failing this
// pass: a read error, or a not-found for a listed key.
type guardStore struct {
	*release.DirStore
	fail map[string]error
}

func (s guardStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err, ok := s.fail[key]; ok {
		return nil, "", err
	}
	return s.DirStore.Get(ctx, key)
}

type guardRows = map[string]registry.RegionalDomain // key -> row, created_at zeroed

func guardRowsByClaim(t *testing.T, reg *registry.Registry) map[string]guardRows {
	t.Helper()
	rows, err := reg.ListRegional()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]guardRows{}
	for _, d := range rows {
		d.CreatedAt = 0
		apex := d.Host
		if len(apex) > 2 && apex[:2] == "*." {
			apex = apex[2:]
		}
		if out[apex] == nil {
			out[apex] = guardRows{}
		}
		out[apex][d.Host] = d
	}
	return out
}

func guardEqual(a, b guardRows) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func TestRegionalRowsPairOrNothingUnderFaults(t *testing.T) {
	seed := time.Now().UnixNano()
	if v := os.Getenv("CARLOS_REGIONAL_GUARD_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("CARLOS_REGIONAL_GUARD_SEED=%q: %v", v, err)
		}
		seed = n
	}
	t.Logf("seed %d (replay with CARLOS_REGIONAL_GUARD_SEED=%d)", seed, seed)
	const runs, steps = 30, 10
	start := time.Now()
	var held, kept, removedHeld int
	for run := 0; run < runs; run++ {
		h, k, r := guardRun(t, seed, run, steps)
		held, kept, removedHeld = held+h, kept+k, removedHeld+r
		if t.Failed() {
			return
		}
	}
	t.Logf("%d runs x %d passes in %s: %d set writes failed and held the old rows, %d unread claims kept rows, %d failed removals held rows",
		runs, steps, time.Since(start).Round(time.Millisecond), held, kept, removedHeld)
	// The faults must actually bite, or the guard proves nothing. (A failed
	// removal is rarer, a few per run of the test; it is reported above,
	// not required, so the test cannot flake on it.)
	if held == 0 || kept == 0 {
		t.Fatalf("seed %d: a fault class never fired (held %d, kept %d)", seed, held, kept)
	}
}

func guardRun(t *testing.T, seed int64, run, steps int) (held, kept, removedHeld int) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed + int64(run)))
	fail := func(step int, format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d run %d step %d: %s (replay with CARLOS_REGIONAL_GUARD_SEED=%d)",
			seed, run, step, fmt.Sprintf(format, args...), seed)
	}
	dir := release.NewDirStore(t.TempDir())
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// One connection, unsynced: the trigger DDL is the fault injector's
	// own bookkeeping, and an fsync per trigger would dominate the run.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA synchronous=OFF"); err != nil {
		t.Fatal(err)
	}
	var triggers []string

	type state struct {
		claim *Claim // nil: not in the bucket
		rev   int    // the claim's revision: bumped on every create
		route int    // 0 gone, 1 qualifying, 2 not ready
	}
	st := make([]state, len(guardClaims))
	wroteRev := map[string]int{} // apex -> the revision whose whole set landed
	rev := 0

	for step := 0; step < steps; step++ {
		// The world moves.
		for i, g := range guardClaims {
			// Detach, and maybe recreate in the same step with fresh
			// capabilities (ruling 6: the only way they change).
			if st[i].claim != nil && rng.Intn(5) == 0 {
				deleteClaim(t, dir, g.apex)
				st[i].claim = nil
			}
			if st[i].claim == nil && rng.Intn(3) > 0 {
				rev++
				c := Claim{
					Schema: 2, Host: g.apex, Account: "bab", App: "shop", Route: "home-" + g.uk,
					CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
					Placements: []Placement{{Region: "", Host: "home-" + g.uk}, {Region: "uk", Host: g.uk}},
				}
				c.Wildcard = rng.Intn(2) == 0
				c.Catchall = c.Wildcard && rng.Intn(3) > 0
				putRegional(t, dir, c)
				st[i].claim, st[i].rev = &c, rev
			}
			if r := rng.Intn(3); r != st[i].route {
				st[i].route = r
				switch r {
				case 0:
					if err := reg.Delete(g.uk); err != nil {
						t.Fatal(err)
					}
				default:
					status := "ready"
					if r == 2 {
						status = "starting"
					}
					regionalInstance(t, reg, g.uk, "uk", func(rt *registry.Route) { rt.Status = status })
				}
			}
		}
		// Faults for this pass: clear the last pass's, then fail some
		// writes of some keys.
		for _, name := range triggers {
			if _, err := db.Exec("DROP TRIGGER " + name); err != nil {
				t.Fatal(err)
			}
		}
		triggers = triggers[:0]
		for n := rng.Intn(4); n > 0; n-- {
			g := guardClaims[rng.Intn(len(guardClaims))]
			key := g.apex
			if rng.Intn(2) == 0 {
				key = "*." + g.apex
			}
			event, row := [...]string{"INSERT", "UPDATE", "DELETE"}[rng.Intn(3)], "NEW"
			if event == "DELETE" {
				row = "OLD"
			}
			name := fmt.Sprintf("inject_guard_%d", len(triggers))
			q := fmt.Sprintf("CREATE TRIGGER %s BEFORE %s ON regional_domains WHEN %s.host = '%s' BEGIN SELECT RAISE(FAIL, 'injected'); END",
				name, event, row, key)
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			triggers = append(triggers, name)
		}
		unread := map[string]bool{}
		store := guardStore{DirStore: dir, fail: map[string]error{}}
		for i, g := range guardClaims {
			if st[i].claim == nil || rng.Intn(4) > 0 {
				continue
			}
			unread[g.apex] = true
			if rng.Intn(2) == 0 {
				store.fail[ClaimKey(g.apex)] = errors.New("synthetic 403")
			} else {
				store.fail[ClaimKey(g.apex)] = os.ErrNotExist
			}
		}

		before := guardRowsByClaim(t, reg)
		rep := AliasReport{Complete: true, Region: "uk"}
		if err := ReconcileAliasesReport(context.Background(), store, reg, aliasNow(), map[string]bool{}, nil, &rep); err != nil {
			fail(step, "pass: %v", err)
		}
		after := guardRowsByClaim(t, reg)

		for apex, rows := range after {
			star := "*." + apex
			if _, ok := rows[star]; ok {
				if _, ok := rows[apex]; !ok {
					fail(step, "%s holds its star without its apex: %+v", apex, rows)
				}
			}
			var first *registry.RegionalDomain
			for _, d := range rows {
				if d.Host != apex && d.Host != star {
					fail(step, "row %s grouped under %s", d.Host, apex)
				}
				if first == nil {
					d := d
					first = &d
				} else if d.Target != first.Target || d.Account != first.Account || d.App != first.App || d.Region != first.Region {
					fail(step, "%s's rows disagree: %+v", apex, rows)
				}
			}
			known := false
			for _, g := range guardClaims {
				known = known || g.apex == apex
			}
			if !known {
				fail(step, "rows for %s, which no claim ever named: %+v", apex, rows)
			}
		}

		for i, g := range guardClaims {
			b, a := before[g.apex], after[g.apex]
			c := st[i].claim
			switch {
			case c != nil && !unread[g.apex]: // read this pass
				target := ""
				if st[i].route == 1 {
					target = g.uk
				}
				want := guardRows{g.apex: {Host: g.apex, Target: target, Account: "bab", App: "shop", Region: "uk"}}
				if c.Wildcard && c.Catchall {
					want["*."+g.apex] = registry.RegionalDomain{Host: "*." + g.apex, Target: target, Account: "bab", App: "shop", Region: "uk"}
				}
				switch {
				case guardEqual(a, want):
					wroteRev[g.apex] = st[i].rev
				case guardEqual(a, b):
					held++
					if rep.Complete {
						fail(step, "%s read but its set did not land (%+v, want %+v) and the pass reported complete", g.apex, a, want)
					}
				default:
					fail(step, "%s read: rows %+v are neither the desired set %+v nor the rows before the pass %+v", g.apex, a, want, b)
				}
				if len(a) > 0 && wroteRev[g.apex] == st[i].rev {
					_, hasStar := a["*."+g.apex]
					if hasStar != (c.Wildcard && c.Catchall) || len(a) != len(want) {
						fail(step, "%s (catch-all %v) holds %+v: not its pair", g.apex, c.Wildcard && c.Catchall, a)
					}
				}
			case c != nil: // listed, not read
				if !guardEqual(a, b) {
					fail(step, "%s unread: rows moved %+v -> %+v", g.apex, b, a)
				}
				if len(b) > 0 {
					kept++
				}
				if len(b) > 0 && rep.Complete {
					fail(step, "%s unread with rows kept and the pass reported complete", g.apex)
				}
			default: // not listed
				switch {
				case len(a) == 0:
					delete(wroteRev, g.apex)
				case guardEqual(a, b):
					removedHeld++
					if rep.Complete {
						fail(step, "%s detached, rows %+v left and the pass reported complete", g.apex, a)
					}
				default:
					fail(step, "%s detached: rows %+v are neither none nor the rows before %+v", g.apex, a, b)
				}
			}
		}
	}
	return held, kept, removedHeld
}
