package console

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

// The console's schema is about 370 idempotent statements over 36 files,
// and on an empty database each one is a schema change SQLite has to
// write and re-read. A CPU profile of ordinary console tests put Open's
// migrate at about 46% of their samples, and nearly every test opens a
// fresh store through newConsoleFixtureWith or openTestStore.
//
// So those two helpers open through openTestDB instead: once per test
// process, the real Open migrates an empty database into a template, and
// each fresh path then starts as a copy of it. openTestDB still calls the
// real Open on the copy, so everything Open sets per store (codeKey,
// codeEpoch, demoSpoolDir, the prune stamps) is set fresh, and the real
// migrate still runs. On a migrated database every statement in it is a
// no-op, which costs a few milliseconds instead of a hundred or more.
//
// The template keeps the schema and drops every row. A migration that seeds
// a row (a singleton's id, demo_settings' random ip_salt, demo_serving's
// changed_at, a backfill's done marker) therefore seeds it again in each
// test's own Open, so no random or time-based value is shared between
// stores. TestTestDBTemplateMatchesFreshOpen is the guard: a copy opened
// this way must be indistinguishable from a fresh Open, schema and rows.
//
// Only a path with nothing at it gets the template. A test that builds an
// old shape by hand and then opens it, or reopens a store, goes through
// the plain Open on what is there, as before. Tests of migration itself
// call Open directly and never come here.

// storeTemplate is the migrated, row-free database file, built once per
// process. It is read into memory and its directory removed, so nothing
// outlives the test binary.
var storeTemplate struct {
	once  sync.Once
	bytes []byte
	err   error
}

func testDBTemplate() ([]byte, error) {
	storeTemplate.once.Do(func() {
		storeTemplate.bytes, storeTemplate.err = buildTestDBTemplate()
	})
	return storeTemplate.bytes, storeTemplate.err
}

func buildTestDBTemplate() (_ []byte, err error) {
	dir, err := os.MkdirTemp("", "console-db-template-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if rerr := os.RemoveAll(dir); err == nil {
			err = rerr
		}
	}()
	src, err := Open(filepath.Join(dir, "src.db"))
	if err != nil {
		return nil, fmt.Errorf("console test template: migrating an empty database: %w", err)
	}
	defer src.Close()
	tables, err := userTables(src)
	if err != nil {
		return nil, err
	}
	for _, name := range tables {
		if _, err := src.rawPool.Exec(`DELETE FROM ` + quoteIdent(name)); err != nil {
			return nil, fmt.Errorf("console test template: emptying %s: %w", name, err)
		}
	}
	// VACUUM INTO writes a consistent, self-contained snapshot: no -wal
	// file beside it holds pages it needs.
	out := filepath.Join(dir, "template.db")
	if _, err := src.rawPool.Exec(`VACUUM INTO ?`, out); err != nil {
		return nil, fmt.Errorf("console test template: VACUUM INTO: %w", err)
	}
	// The snapshot is a rollback-journal database. Switching it to WAL
	// here, once, means each copy's Open finds it already WAL, as a
	// fresh Open leaves it, and skips the switch and its sync. Closing the
	// only connection checkpoints and removes the WAL file, so the
	// main file alone is the whole database; a WAL left behind fails here
	// rather than copying half a database.
	tpl, err := openRawSQLite(out)
	if err != nil {
		return nil, err
	}
	var mode string
	if err := tpl.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		tpl.Close()
		return nil, err
	}
	if err := tpl.Close(); err != nil {
		return nil, err
	}
	if mode != "wal" {
		return nil, fmt.Errorf("console test template: journal_mode is %q, want wal", mode)
	}
	if _, err := os.Stat(out + "-wal"); !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("console test template: %s-wal survived the close (%v)", out, err)
	}
	return os.ReadFile(out)
}

// openTestDB is Open for a test's fresh store: a path with nothing at it
// starts as a copy of the migrated template, and the real Open then runs
// on it. Anything already at path is opened as it is.
func openTestDB(path string) (*Store, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		tpl, terr := testDBTemplate()
		if terr != nil {
			return nil, terr
		}
		if dir := filepath.Dir(path); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
		// O_EXCL: never write over something that appeared since the
		// Lstat. 0644 is what SQLite creates a database with.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return nil, err
		}
		_, werr := f.Write(tpl)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return nil, werr
		}
	} else if err != nil {
		return nil, err
	}
	return Open(path)
}

// openRawSQLite opens path with the driver alone: no pragmas, no migrate.
func openRawSQLite(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// userTables lists s's tables, sqlite_sequence included (its counters
// are rows like any other), SQLite's other internal tables not.
func userTables(s *Store) ([]string, error) {
	rows, err := s.rawPool.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND (name NOT LIKE 'sqlite\_%' ESCAPE '\' OR name = 'sqlite_sequence') ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// dbDump is everything a test could read back from a store's database
// file: its schema (without root page numbers, which a VACUUM renumbers),
// its user_version and journal mode, and every table's rows.
type dbDump struct {
	schema []string
	pragma []string
	rows   map[string][][]string
}

func dumpStoreDB(t *testing.T, s *Store) dbDump {
	t.Helper()
	d := dbDump{rows: map[string][][]string{}}
	rows, err := s.rawPool.Query(`SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var typ, name, tbl, sql string
		if err := rows.Scan(&typ, &name, &tbl, &sql); err != nil {
			t.Fatal(err)
		}
		d.schema = append(d.schema, typ+"\t"+name+"\t"+tbl+"\t"+sql)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"user_version", "journal_mode", "page_size", "auto_vacuum", "encoding"} {
		var v string
		if err := s.rawPool.QueryRow(`PRAGMA ` + p).Scan(&v); err != nil {
			t.Fatal(err)
		}
		d.pragma = append(d.pragma, p+"="+v)
	}
	tables, err := userTables(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tables {
		r, err := s.rawPool.Query(`SELECT * FROM ` + quoteIdent(name))
		if err != nil {
			t.Fatal(err)
		}
		cols, err := r.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var all [][]string
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			row := make([]string, len(cols))
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					row[i] = cols[i] + "=x" + hex.EncodeToString(b)
				} else {
					row[i] = fmt.Sprintf("%s=%T:%v", cols[i], v, v)
				}
			}
			all = append(all, row)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		sort.Slice(all, func(i, j int) bool { return strings.Join(all[i], "\x00") < strings.Join(all[j], "\x00") })
		d.rows[name] = all
	}
	return d
}

// TestTestDBTemplateMatchesFreshOpen holds openTestDB to its promise: a
// store opened from the template is the store a fresh Open makes. Two
// fresh Opens show which values are per database (they differ between
// the two: a random salt, a time); every other value must match exactly,
// and a per-database value must be the copy's own, not one the template
// handed to every copy.
func TestTestDBTemplateMatchesFreshOpen(t *testing.T) {
	dir := t.TempDir()
	open := func(name string, viaTemplate bool) *Store {
		t.Helper()
		var s *Store
		var err error
		if viaTemplate {
			s, err = openTestDB(filepath.Join(dir, name, "console.db"))
		} else {
			s, err = Open(filepath.Join(dir, name, "console.db"))
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	freshA, freshB := open("a", false), open("b", false)
	copyA, copyB := open("c", true), open("d", true)
	fa, fb := dumpStoreDB(t, freshA), dumpStoreDB(t, freshB)
	ca, cb := dumpStoreDB(t, copyA), dumpStoreDB(t, copyB)

	perDB := map[string]bool{}
	for _, c := range []struct {
		name string
		d    dbDump
	}{{"copy c", ca}, {"copy d", cb}} {
		if !reflect.DeepEqual(fa.schema, c.d.schema) {
			t.Errorf("%s: schema differs from a fresh Open:\nfresh: %d objects\ncopy:  %d objects\n%s", c.name, len(fa.schema), len(c.d.schema), firstDiff(fa.schema, c.d.schema))
		}
		if !reflect.DeepEqual(fa.pragma, c.d.pragma) {
			t.Errorf("%s: pragmas differ: fresh %v, copy %v", c.name, fa.pragma, c.d.pragma)
		}
		if len(fa.rows) != len(c.d.rows) {
			t.Fatalf("%s: fresh Open has %d tables, the copy %d", c.name, len(fa.rows), len(c.d.rows))
		}
		for name, want := range fa.rows {
			got, ok := c.d.rows[name]
			if !ok {
				t.Errorf("%s: no table %s", c.name, name)
				continue
			}
			if reflect.DeepEqual(want, fb.rows[name]) {
				if !reflect.DeepEqual(want, got) {
					t.Errorf("%s: table %s: fresh Open has %v, the copy %v", c.name, name, want, got)
				}
				continue
			}
			// A per-database value: as many rows, and every column whose
			// values agree between the two fresh Opens agrees in the copy
			// too. Columns are compared as sorted lists of their values,
			// so rows need no key to line up.
			perDB[name] = true
			if len(got) != len(want) {
				t.Errorf("%s: table %s: fresh Open has %d rows, the copy %d", c.name, name, len(want), len(got))
				continue
			}
			for i := range want[0] {
				wa, wb, g := column(want, i), column(fb.rows[name], i), column(got, i)
				if reflect.DeepEqual(wa, wb) && !reflect.DeepEqual(wa, g) {
					t.Errorf("%s: table %s: fresh Open has %v, the copy %v", c.name, name, wa, g)
				}
			}
		}
	}
	// And each copy's per-database values are its own, not ones the
	// template handed to every copy.
	for name := range perDB {
		if reflect.DeepEqual(ca.rows[name], cb.rows[name]) {
			t.Errorf("table %s holds a per-database value, but two copies share it: %v", name, ca.rows[name])
		}
	}
	// demo_settings' salt and demo_serving's changed_at today. If this
	// finds none, the comparison above is no longer exercising its second
	// arm; it does not mean anything is wrong with the template.
	if len(perDB) == 0 {
		t.Log("no per-database values found between two fresh Opens")
	}
	// Per-store state Open sets outside the database is the copy's own.
	if copyA.codeEpoch == copyB.codeEpoch || string(copyA.codeKey) == string(copyB.codeKey) {
		t.Error("two template copies share a code epoch or key")
	}
	if want := filepath.Join(dir, "c", "console.db") + ".demo-builds"; copyA.demoSpoolDir != want {
		t.Errorf("demoSpoolDir = %q, want %q", copyA.demoSpoolDir, want)
	}
}

// An existing file at the path is opened as it is, never replaced by the
// template: a test that builds an old shape and opens it is testing the
// migration.
func TestTestDBOpensWhatIsThere(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	raw, err := openRawSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE marker (v TEXT); INSERT INTO marker VALUES ('kept')`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openTestDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var v string
	if err := s.rawPool.QueryRow(`SELECT v FROM marker`).Scan(&v); err != nil || v != "kept" {
		t.Fatalf("marker = %q, %v; want the existing database opened as it was", v, err)
	}
}

// column is the i'th value of every row, sorted.
func column(rows [][]string, i int) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r[i])
	}
	sort.Strings(out)
	return out
}

func firstDiff(a, b []string) string {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return fmt.Sprintf("first difference at %d:\nfresh: %s\ncopy:  %s", i, a[i], b[i])
		}
	}
	return "one is a prefix of the other"
}
