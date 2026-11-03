package registry

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The born-HA mark is sticky (region HA P1a): a full-row Upsert that knows
// nothing of it never clears it, SetHA sets it on an existing row only, and
// a fresh row takes the incoming value.
func TestHAMarkIsSticky(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	base := Route{Host: "shop.example.com", Kind: "instance", Status: "ready", App: "shop", Channel: "stable"}
	if err := reg.Upsert(base); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.HA {
		t.Fatalf("fresh row: %+v", got)
	}
	if err := reg.SetHA(base.Host); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || !got.HA {
		t.Fatalf("SetHA did not mark the row: %+v", got)
	}
	if err := reg.Upsert(base); err != nil { // HA false on the incoming row
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || !got.HA {
		t.Fatalf("a full-row Upsert cleared the HA mark: %+v", got)
	}
	born := Route{Host: "born.example.com", Kind: "instance", Status: "ready", App: "shop", Channel: "stable", HA: true}
	if err := reg.Upsert(born); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(born.Host); got == nil || !got.HA {
		t.Fatalf("a row minted HA: %+v", got)
	}
	if err := reg.SetHA("nope.example.com"); err == nil {
		t.Fatal("SetHA on an unknown host: want an error")
	}
}

// dropRouteColumns opens path read-write and drops cols from routes: the
// registry an older agent left, before its successor's migration ran.
func dropRouteColumns(t *testing.T, path string, cols ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, c := range cols {
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS ha_route_update`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`ALTER TABLE routes DROP COLUMN ` + c); err != nil {
			t.Fatalf("drop %s: %v", c, err)
		}
	}
}

// #433: at the upgrade to P1a root read routes.ha before the new agent's
// migration added it ("no such column: ha"), and egress slice naming
// failed. A read-only registry, root's, reads a column the table lacks as
// its migration default.
func TestReadOnlyRegistryReadsBeforeTheAgentMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := Route{Host: "shop.example.com", Kind: "instance", Status: "ready", App: "shop", Channel: "stable", EgressAllow: "203.0.113.7/32"}
	if err := w.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	w.Close()
	dropRouteColumns(t, path, "ha", "policy_expires_at")

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	rows, err := ro.List()
	if err != nil {
		t.Fatalf("List without the ha column: %v", err)
	}
	if len(rows) != 1 || rows[0].Host != rt.Host || rows[0].HA || rows[0].PolicyExpiresAt != "" || rows[0].EgressAllow != rt.EgressAllow {
		t.Fatalf("List = %+v", rows)
	}
	got, err := ro.Get(rt.Host)
	if err != nil {
		t.Fatalf("Get without the ha column: %v", err)
	}
	if got == nil || got.HA || got.App != "shop" || got.EgressAllow != rt.EgressAllow {
		t.Fatalf("Get = %+v", got)
	}
	if got, err := ro.Get("absent.example.com"); err != nil || got != nil {
		t.Fatalf("Get of an absent host = %+v, %v", got, err)
	}
}

// routeAddedColumns, the one migration definition, is exactly routeCols
// less the first CREATE's columns (review r1 P2, #433): a column read by
// routeCols that no definition adds, or a definition routeCols does not
// read, fails here. Each default is one a TEXT or INTEGER column can take.
func TestRouteAddedColumnsIsEveryMigrationAddedColumn(t *testing.T) {
	defined := map[string]bool{}
	for _, c := range routeAddedColumns {
		if defined[c.Name] {
			t.Errorf("%s is defined twice", c.Name)
		}
		defined[c.Name] = true
		if !(c.Type == "TEXT" && c.Default == "''") && !(c.Type == "INTEGER" && c.Default == "0") {
			t.Errorf("%s: %s DEFAULT %s", c.Name, c.Type, c.Default)
		}
	}
	read := map[string]bool{}
	for _, c := range migrationAddedRouteCols() {
		read[c] = true
		if !defined[c] {
			t.Errorf("routeCols reads %s, which no migration definition adds", c)
		}
	}
	for c := range defined {
		if !read[c] {
			t.Errorf("%s is defined but not in routeCols", c)
		}
	}
	for _, c := range []string{"ha", "claim_incarnation", "claim_stamp", "claim_owner", "claim_row_id"} {
		if !defined[c] {
			t.Errorf("%s missing", c)
		}
	}
}

// routesCreateColumns is the first CREATE TABLE routes's columns; every
// other routeCols column is added by a migration.
var routesCreateColumns = map[string]bool{
	"host": true, "kind": true, "socket": true, "status": true, "last_error": true,
	"db_path": true, "version": true, "prev_version": true, "created_at": true,
}

// migrationAddedRouteCols is routeCols less the first CREATE's columns,
// read from routeCols itself rather than from any migration list.
func migrationAddedRouteCols() []string {
	var out []string
	for _, c := range strings.Split(routeCols, ",") {
		if c = strings.TrimSpace(c); !routesCreateColumns[c] {
			out = append(out, c)
		}
	}
	return out
}

// Review r1 P2 (#433): root's read-only List and Get work on a registry
// that lacks ANY one migration-added routes column, each read as its
// migration default, the claim ownership columns included.
func TestReadOnlyRegistryReadsWithoutEachAddedColumn(t *testing.T) {
	for _, c := range routeAddedColumns {
		col := c.Name
		t.Run(col, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.db")
			w, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			// Only first-CREATE columns set: every added column holds its
			// default, which is what the stand-in must read back.
			rt := Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Socket: "/run/shop.sock"}
			if err := w.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			want, err := w.Get(rt.Host)
			if err != nil || want == nil {
				t.Fatalf("writer Get: %+v, %v", want, err)
			}
			w.Close()
			dropRouteColumns(t, path, col)
			ro, err := OpenReadOnly(path)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			rows, err := ro.List()
			if err != nil {
				t.Fatalf("List without %s: %v", col, err)
			}
			got, err := ro.Get(rt.Host)
			if err != nil {
				t.Fatalf("Get without %s: %v", col, err)
			}
			if len(rows) != 1 || !reflect.DeepEqual(rows[0], *want) || got == nil || !reflect.DeepEqual(*got, *want) {
				t.Fatalf("without %s: List %+v, Get %+v, want %+v", col, rows, got, want)
			}
		})
	}
}
