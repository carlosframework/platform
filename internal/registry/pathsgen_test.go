package registry

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func mustFingerprint(t *testing.T, reg *Registry) string {
	t.Helper()
	fp, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func mustExec(t *testing.T, reg *Registry, q string, args ...any) {
	t.Helper()
	if _, err := reg.sql.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func seedPaths(t *testing.T, reg *Registry) {
	t.Helper()
	for _, p := range []RoutePath{
		{Host: "shop.example.com", Prefix: "a", Target: "one.example.com", Account: "shop", App: "front"},
		{Host: "shop.example.com", Prefix: "b", Target: "one.example.com", Account: "shop", App: "front"},
	} {
		if err := reg.UpsertPath(p); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFingerprintSeesAPathUpdateByAnyWriter: Fingerprint no longer reads the
// rows, so it must see an UPDATE that no registry method made, with the row
// count unchanged. The trigger in the database file is what makes it.
func TestFingerprintSeesAPathUpdateByAnyWriter(t *testing.T) {
	reg := openTestRegistry(t)
	seedPaths(t, reg)
	for _, col := range []string{"target", "account", "app"} {
		before := mustFingerprint(t, reg)
		mustExec(t, reg, `UPDATE route_paths SET `+col+` = 'changed-'||`+col+` WHERE prefix = 'a'`)
		if after := mustFingerprint(t, reg); after == before {
			t.Fatalf("fingerprint unchanged across a raw UPDATE of %s", col)
		}
	}
}

// TestFingerprintSeesAPathDeleteByAnyWriter: a raw DELETE moves it, and so
// does a delete and re-insert that leaves the row count where it was (the
// count is a belt; the generation is what has to move).
func TestFingerprintSeesAPathDeleteByAnyWriter(t *testing.T) {
	reg := openTestRegistry(t)
	seedPaths(t, reg)
	before := mustFingerprint(t, reg)
	mustExec(t, reg, `DELETE FROM route_paths WHERE prefix = 'a'`)
	mid := mustFingerprint(t, reg)
	if mid == before {
		t.Fatal("fingerprint unchanged across a raw DELETE")
	}
	mustExec(t, reg, `INSERT INTO route_paths (host, prefix, target, account, app) VALUES ('shop.example.com', 'c', 'two.example.com', 'shop', 'front')`)
	if after := mustFingerprint(t, reg); after == before || after == mid {
		t.Fatal("fingerprint repeated an earlier digest after a delete and insert that kept the row count")
	}
}

// TestFingerprintEmptyPathsUnchanged: a registry with no path rows and a
// generation of 0 digests as an empty table always has. The pinned digests
// in ratelimit_fingerprint_test.go hold the exact bytes; this one holds the
// rule that a section with nothing in it adds nothing.
func TestFingerprintEmptyPathsUnchanged(t *testing.T) {
	reg := openTestRegistry(t)
	withCounter := mustFingerprint(t, reg)
	mustExec(t, reg, `DROP TRIGGER route_paths_gen_insert`)
	if legacy := mustFingerprint(t, reg); legacy != withCounter {
		t.Fatalf("empty route_paths digests differently with and without the counter: %q vs %q", withCounter, legacy)
	}
}

// TestFingerprintWithoutTriggersHashesRows: a registry whose triggers are
// missing (a read-only reader ahead of the migration) falls back to hashing
// the rows, so a change is still seen.
func TestFingerprintWithoutTriggersHashesRows(t *testing.T) {
	reg := openTestRegistry(t)
	seedPaths(t, reg)
	for _, name := range []string{"route_paths_gen_insert", "route_paths_gen_update", "route_paths_gen_delete"} {
		mustExec(t, reg, `DROP TRIGGER `+name)
	}
	before := mustFingerprint(t, reg)
	mustExec(t, reg, `UPDATE route_paths SET target = 'two.example.com' WHERE prefix = 'a'`)
	if after := mustFingerprint(t, reg); after == before {
		t.Fatal("fingerprint unchanged across an UPDATE with the triggers missing")
	}
}

// TestPathsGenerationMovesOnEveryWrite: each insert, update and delete moves
// the generation; reads do not.
func TestPathsGenerationMovesOnEveryWrite(t *testing.T) {
	reg := openTestRegistry(t)
	gen := func() int64 {
		t.Helper()
		g, err := reg.PathsGeneration()
		if err != nil {
			t.Fatal(err)
		}
		return g.N
	}
	g0 := gen()
	p := RoutePath{Host: "shop.example.com", Prefix: "a", Target: "one.example.com", Account: "shop", App: "front"}
	if err := reg.UpsertPath(p); err != nil {
		t.Fatal(err)
	}
	g1 := gen()
	p.Target = "two.example.com"
	if err := reg.UpsertPath(p); err != nil {
		t.Fatal(err)
	}
	g2 := gen()
	if _, err := reg.ListPaths(); err != nil {
		t.Fatal(err)
	}
	if gen() != g2 {
		t.Fatal("a read moved the generation")
	}
	if err := reg.DeletePath(p.Host, p.Prefix); err != nil {
		t.Fatal(err)
	}
	g3 := gen()
	if !(g0 < g1 && g1 < g2 && g2 < g3) {
		t.Fatalf("generations %d, %d, %d, %d: want strictly increasing across insert, update, delete", g0, g1, g2, g3)
	}
}

// TestApplyPathsIsOneTransaction: the writes land together, and before and
// after are the generation either side of them.
func TestApplyPathsIsOneTransaction(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote"
		}
		t.Run(name, func(t *testing.T) {
			var reg *Registry
			if remote {
				reg, _ = remoteTestRegistry(t)
			} else {
				reg = openTestRegistry(t)
			}
			seedPaths(t, reg)
			g0, err := reg.PathsGeneration()
			if err != nil {
				t.Fatal(err)
			}
			before, after, err := reg.ApplyPaths(
				[]RoutePath{
					{Host: "shop.example.com", Prefix: "a", Target: "two.example.com", Account: "shop", App: "front"},
					{Host: "shop.example.com", Prefix: "c", Target: "two.example.com", Account: "shop", App: "front"},
				},
				[][2]string{{"shop.example.com", "b"}, {"shop.example.com", "gone"}},
			)
			if err != nil {
				t.Fatal(err)
			}
			if before != g0 || after.Epoch != g0.Epoch || after.N != g0.N+3 {
				t.Fatalf("ApplyPaths generations %+v -> %+v, want %+v -> N+3 (two upserts, one row deleted)", before, after, g0)
			}
			if g, _ := reg.PathsGeneration(); g != after {
				t.Fatalf("generation after commit %+v, ApplyPaths said %+v", g, after)
			}
			rows, err := reg.ListPaths()
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, p := range rows {
				got[p.Prefix] = p.Target
			}
			if len(got) != 2 || got["a"] != "two.example.com" || got["c"] != "two.example.com" {
				t.Fatalf("route_paths after ApplyPaths = %v, want a and c -> two.example.com, b gone", got)
			}
		})
	}
}

// TestApplyPathsAllOrNothing: a failing write leaves the table and its
// generation as they were.
func TestApplyPathsAllOrNothing(t *testing.T) {
	reg := openTestRegistry(t)
	seedPaths(t, reg)
	g0, _ := reg.PathsGeneration()
	fp0 := mustFingerprint(t, reg)
	// A trigger that refuses one row, standing in for any failed write.
	mustExec(t, reg, `CREATE TRIGGER refuse_bad BEFORE INSERT ON route_paths WHEN NEW.prefix = 'bad'
BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	_, _, err := reg.ApplyPaths([]RoutePath{
		{Host: "shop.example.com", Prefix: "a", Target: "two.example.com", Account: "shop", App: "front"},
		{Host: "shop.example.com", Prefix: "bad", Target: "two.example.com", Account: "shop", App: "front"},
	}, [][2]string{{"shop.example.com", "b"}})
	if err == nil {
		t.Fatal("ApplyPaths succeeded over a refused row")
	}
	if g, _ := reg.PathsGeneration(); g != g0 {
		t.Fatalf("generation moved from %+v to %+v on a failed ApplyPaths", g0, g)
	}
	if fp := mustFingerprint(t, reg); fp != fp0 {
		t.Fatal("fingerprint moved on a failed ApplyPaths")
	}
}

// TestApplyPathsAcrossChunks: more rows than one statement writes, both
// ways, land whole, and the generation counts every row.
func TestApplyPathsAcrossChunks(t *testing.T) {
	reg := openTestRegistry(t)
	n := 2*applyPathsChunk + 1
	var ups []RoutePath
	var dels [][2]string
	for i := range n {
		prefix := fmt.Sprintf("p%05d", i)
		ups = append(ups, RoutePath{Host: "shop.example.com", Prefix: prefix, Target: "one.example.com", Account: "shop", App: "front"})
		dels = append(dels, [2]string{"shop.example.com", prefix})
	}
	before, after, err := reg.ApplyPaths(ups, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows, _ := reg.ListPaths(); len(rows) != n || after.N-before.N != int64(n) {
		t.Fatalf("after upserting %d rows: %d rows, generation moved %d", n, len(rows), after.N-before.N)
	}
	keep := dels[n-1]
	before, after, err = reg.ApplyPaths(nil, dels[:n-1])
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := reg.ListPaths()
	if len(rows) != 1 || rows[0].Prefix != keep[1] || after.N-before.N != int64(n-1) {
		t.Fatalf("after deleting %d rows: %v, generation moved %d", n-1, rows, after.N-before.N)
	}
}

// TestPathsGenerationErrorsWithoutTriggers: with any of the three triggers
// missing the counter no longer moves on every write, so the generation is
// not something a reader may key a reuse on. PathsGeneration says so with an
// error, and every caller treats an error as "read the rows".
func TestPathsGenerationErrorsWithoutTriggers(t *testing.T) {
	for _, name := range []string{"route_paths_gen_insert", "route_paths_gen_update", "route_paths_gen_delete"} {
		t.Run(name, func(t *testing.T) {
			reg := openTestRegistry(t)
			seedPaths(t, reg)
			if _, err := reg.PathsGeneration(); err != nil {
				t.Fatalf("with every trigger: %v", err)
			}
			mustExec(t, reg, `DROP TRIGGER `+name)
			if _, err := reg.PathsGeneration(); !errors.Is(err, ErrPathsGenerationUnavailable) {
				t.Fatalf("without %s: err = %v, want ErrPathsGenerationUnavailable", name, err)
			}
		})
	}
}

// TestPathsGenerationIsPerFile: two registry files whose counters are equal
// never answer the same generation, so a reuse keyed on it cannot carry one
// file's rows over to another (a restored or replaced file, a reconnect by
// path). The same file reopened answers the same epoch.
func TestPathsGenerationIsPerFile(t *testing.T) {
	a, b := openTestRegistry(t), openTestRegistry(t)
	seedPaths(t, a)
	seedPaths(t, b)
	ga, err := a.PathsGeneration()
	if err != nil {
		t.Fatal(err)
	}
	gb, err := b.PathsGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if ga.N != gb.N {
		t.Fatalf("fixture: counters %d and %d, want equal", ga.N, gb.N)
	}
	if ga.Epoch == "" || gb.Epoch == "" || ga == gb {
		t.Fatalf("generations %+v and %+v: want distinct non-empty epochs", ga, gb)
	}
	if mustFingerprint(t, a) == mustFingerprint(t, b) {
		t.Error("two files with equal counters and rows digest the same: Fingerprint does not hash the epoch")
	}
	path := a.Path()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	if g, err := again.PathsGeneration(); err != nil || g != ga {
		t.Fatalf("reopened: %+v, %v; want %+v", g, err, ga)
	}
}

// TestPathsGenerationEpochMigrates: a counter table from before the epoch
// gains one on the next read-write open.
func TestPathsGenerationEpochMigrates(t *testing.T) {
	reg := openTestRegistry(t)
	seedPaths(t, reg)
	mustExec(t, reg, `ALTER TABLE route_paths_gen DROP COLUMN epoch`)
	if _, err := reg.PathsGeneration(); err == nil {
		t.Fatal("a counter table with no epoch answered a generation")
	}
	path := reg.Path()
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	g, err := again.PathsGeneration()
	if err != nil || g.Epoch == "" || g.N != 2 {
		t.Fatalf("after migration: %+v, %v; want an epoch and the counter kept at 2", g, err)
	}
}
