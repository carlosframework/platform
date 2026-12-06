package registry

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"
)

const (
	edgeRulesA     = `{"schema":1,"headers":["X-Internal-*"],"paths":["/admin"]}`
	edgeRulesEmpty = `{"schema":1,"headers":[],"paths":[]}`
)

func TestEdgeRulesRoundTrip(t *testing.T) {
	reg := openTestRegistry(t)
	if rows, err := reg.ListEdgeRules(); err != nil || len(rows) != 0 {
		t.Fatalf("empty table = %+v, %v", rows, err)
	}
	one := EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesA)}
	two := EdgeRulesRow{Account: "acct2", App: "blog", Rules: []byte(edgeRulesEmpty), Unconfirmed: true}
	for _, row := range []EdgeRulesRow{two, one} {
		if err := reg.SetEdgeRules(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := reg.ListEdgeRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || !sameEdgeRulesRow(rows[0], one) || !sameEdgeRulesRow(rows[1], two) {
		t.Fatalf("rows = %+v, want [%+v %+v]", rows, one, two)
	}

	if err := reg.DeleteEdgeRules(context.Background(), "acct1", "shop"); err != nil {
		t.Fatal(err)
	}
	rows, err = reg.ListEdgeRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !sameEdgeRulesRow(rows[0], two) {
		t.Fatalf("rows after delete = %+v, want [%+v]", rows, two)
	}
	// Deleting a row that is not there is not an error.
	if err := reg.DeleteEdgeRules(context.Background(), "acct1", "shop"); err != nil {
		t.Fatalf("second delete: %v", err)
	}

	// An upsert replaces the stored row.
	two.Rules, two.Unconfirmed = []byte(edgeRulesA), false
	if err := reg.SetEdgeRules(context.Background(), two); err != nil {
		t.Fatal(err)
	}
	if rows, err := reg.ListEdgeRules(); err != nil || len(rows) != 1 || !sameEdgeRulesRow(rows[0], two) {
		t.Fatalf("rows after upsert = %+v, %v, want [%+v]", rows, err, two)
	}

	// An empty account or app is refused before anything is written.
	for _, bad := range []EdgeRulesRow{{App: "shop", Rules: []byte(edgeRulesA)}, {Account: "acct1", Rules: []byte(edgeRulesA)}} {
		if err := reg.SetEdgeRules(context.Background(), bad); err == nil {
			t.Fatalf("SetEdgeRules(%+v) = nil, want an error", bad)
		}
	}
}

func TestEdgeRulesSetUnchangedIsNoop(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: "shop.example.com", Kind: "static", Status: "ready", Account: "acct1", App: "shop", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	row := EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesA)}
	if err := reg.SetEdgeRules(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	// A sentinel stamp no real write produces, so a rewrite shows up.
	if _, err := reg.sql.Exec(`UPDATE app_edge_rules SET updated_at = 1`); err != nil {
		t.Fatal(err)
	}
	fp1, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetEdgeRules(context.Background(), EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesA)}); err != nil {
		t.Fatal(err)
	}
	if got := edgeRulesUpdatedAt(t, reg, "acct1", "shop"); got != 1 {
		t.Fatalf("updated_at after an unchanged set = %d, want 1 (untouched)", got)
	}
	if fp2, err := reg.Fingerprint(); err != nil || fp2 != fp1 {
		t.Fatalf("Fingerprint after an unchanged set = %s, %v, want %s", fp2, err, fp1)
	}

	// A changed row does write.
	row.Unconfirmed = true
	if err := reg.SetEdgeRules(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if got := edgeRulesUpdatedAt(t, reg, "acct1", "shop"); got == 1 {
		t.Fatal("updated_at after a changed set is still 1")
	}
}

// A registry with routes and no edge-rules rows digests exactly as it did
// before the table existed, so rolling this out reloads no edge and forces
// no snapshot. The fixture and pinned digests are
// TestFingerprintsUnchangedWithoutRateLimit's, which predate the table; they
// must never be re-pinned to follow a change to the edge-rules section. A row
// set and then deleted leaves no trace either.
func TestFingerprintUnchangedWithoutEdgeRules(t *testing.T) {
	reg := openTestRegistry(t)
	for _, rt := range []Route{
		{Host: "a.example.com", Kind: "static", Status: "ready", CreatedAt: 1000},
		{Host: "b.example.com", Kind: "instance", Status: "ready", Socket: "/run/b.sock", DBPath: "/data/b.db",
			Version: "v1", Channel: "stable", Region: "ie", Hibernate: true, CreatedAt: 1000},
		{Host: "c.example.com", Kind: "service", Addr: "127.0.0.1:9", Status: "ready", Gate: "$2a$10$hash", CreatedAt: 1000},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	const wantFP, wantSnap = "3:eb320047f70557ed38dca3e3d8737eedd9dde9eaeab6d06b3087c35a254a7d5b", "3:b0eafec28c73c277183b73cd69ec5fe9d443781ebde4ce3c795ce51ec5ddc79d"
	check := func(when string) {
		t.Helper()
		fp, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		snap, err := reg.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		if fp != wantFP {
			t.Errorf("%s: Fingerprint = %s, want %s", when, fp, wantFP)
		}
		if snap != wantSnap {
			t.Errorf("%s: SnapshotFingerprint = %s, want %s", when, snap, wantSnap)
		}
	}
	check("no rows")
	if err := reg.SetEdgeRules(context.Background(), EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesA)}); err != nil {
		t.Fatal(err)
	}
	if err := reg.DeleteEdgeRules(context.Background(), "acct1", "shop"); err != nil {
		t.Fatal(err)
	}
	check("a row set and deleted")
}

func TestFingerprintMovesOnEdgeRulesChange(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: "shop.example.com", Kind: "static", Status: "ready", Account: "acct1", App: "shop", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	type digests struct{ fp, snap string }
	take := func() digests {
		t.Helper()
		fp, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		snap, err := reg.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return digests{fp, snap}
	}
	moved := func(step string, before digests) digests {
		t.Helper()
		after := take()
		if after.fp == before.fp {
			t.Errorf("%s: Fingerprint did not move", step)
		}
		if after.snap == before.snap {
			t.Errorf("%s: SnapshotFingerprint did not move", step)
		}
		return after
	}
	set := func(row EdgeRulesRow) {
		t.Helper()
		if err := reg.SetEdgeRules(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}

	d0 := take()
	row := EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesEmpty)}
	set(row)
	d := moved("a row added", d0)

	// Same length, different bytes: content, not length, is hashed.
	row.Rules = []byte(`{"schema":1,"paths":[],"headers":[]}`)
	if len(row.Rules) != len(edgeRulesEmpty) {
		t.Fatal("fixture: the reordered rules must be the same length")
	}
	set(row)
	d = moved("rules changed", d)
	row.Rules = []byte(edgeRulesA)
	set(row)
	d = moved("rules changed again", d)

	row.Unconfirmed = true
	set(row)
	d = moved("unconfirmed set", d)
	row.Unconfirmed = false
	set(row)
	d = moved("unconfirmed cleared", d)

	// A second app's row moves it too, and the account and app are part of
	// the digest: the same rules under another app is a different digest.
	set(EdgeRulesRow{Account: "acct1", App: "blog", Rules: []byte(edgeRulesA)})
	d = moved("a second row added", d)
	if err := reg.DeleteEdgeRules(context.Background(), "acct1", "blog"); err != nil {
		t.Fatal(err)
	}
	moved("the second row deleted", d)

	if err := reg.DeleteEdgeRules(context.Background(), "acct1", "shop"); err != nil {
		t.Fatal(err)
	}
	if got := take(); got != d0 {
		t.Fatalf("digests after deleting every row = %+v, want the original %+v", got, d0)
	}
}

// ListEdgeRules reads over a fresh connection, as List and Fingerprint do,
// never the long-lived pool: a pooled connection can hold a stale WAL
// snapshot of another process's commits (List's doc), and Reload would then
// load rules that disagree with the fingerprint Watch records beside them.
// The witness pins the pool's only connection inside a read transaction
// that has already taken its snapshot, writes a row through a second
// handle (another process, in production), and requires ListEdgeRules to
// return that row. A pool read here either waits on the held connection or
// sees the old snapshot.
func TestListEdgeRulesReadsFreshConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })

	tx, err := reg.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM app_edge_rules`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("snapshot read = %d, %v", n, err)
	}

	row := EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesA)}
	if err := other.SetEdgeRules(context.Background(), row); err != nil {
		t.Fatal(err)
	}

	type result struct {
		rows []EdgeRulesRow
		err  error
	}
	got := make(chan result, 1)
	go func() {
		rows, err := reg.ListEdgeRules()
		got <- result{rows, err}
	}()
	select {
	case res := <-got:
		if res.err != nil || len(res.rows) != 1 || !sameEdgeRulesRow(res.rows[0], row) {
			t.Fatalf("ListEdgeRules = %+v, %v, want [%+v]", res.rows, res.err, row)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ListEdgeRules waited on the long-lived pool instead of opening a fresh connection")
	}
}

func TestRemoteEdgeRules(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	one := EdgeRulesRow{Account: "acct1", App: "shop", Rules: []byte(edgeRulesA), Unconfirmed: true}
	two := EdgeRulesRow{Account: "acct1", App: "zeta", Rules: []byte(edgeRulesEmpty)}
	fp0, err := r.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []EdgeRulesRow{one, two} {
		if err := r.SetEdgeRules(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := r.ListEdgeRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || !sameEdgeRulesRow(rows[0], one) || !sameEdgeRulesRow(rows[1], two) {
		t.Fatalf("rows = %+v, want [%+v %+v]", rows, one, two)
	}
	if fp, err := r.Fingerprint(); err != nil || fp == fp0 {
		t.Fatalf("Fingerprint over the remote = %s, %v; did not move from %s", fp, err, fp0)
	}
	if err := r.DeleteEdgeRules(context.Background(), "acct1", "shop"); err != nil {
		t.Fatal(err)
	}
	if rows, err := r.ListEdgeRules(); err != nil || len(rows) != 1 || !sameEdgeRulesRow(rows[0], two) {
		t.Fatalf("rows after delete = %+v, %v, want [%+v]", rows, err, two)
	}
	if err := r.SetEdgeRules(context.Background(), EdgeRulesRow{App: "shop", Rules: []byte(edgeRulesA)}); err == nil {
		t.Fatal("an empty account was not an error over the remote")
	}
	if err := r.DeleteEdgeRules(context.Background(), "acct1", "zeta"); err != nil {
		t.Fatal(err)
	}
	if rows, err := r.ListEdgeRules(); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("rows after deleting every row = %#v, %v, want an empty non-nil list", rows, err)
	}
}

func sameEdgeRulesRow(a, b EdgeRulesRow) bool {
	return a.Account == b.Account && a.App == b.App && bytes.Equal(a.Rules, b.Rules) && a.Unconfirmed == b.Unconfirmed
}

func edgeRulesUpdatedAt(t *testing.T, reg *Registry, account, app string) int64 {
	t.Helper()
	var at int64
	if err := reg.sql.QueryRow(`SELECT updated_at FROM app_edge_rules WHERE account = ? AND app = ?`, account, app).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}
