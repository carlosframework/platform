package registry

import (
	"strings"
	"testing"
)

// Fleet public routes, whole-branch review round 1, finding 1: Fingerprint
// moves on every change to a row's routing identity (host, kind, account,
// app, platform) and on every change to a forward row's inertness, so the
// edge's watcher reloads on each; a row's rowid alone does not identify it.

func fingerprintOf(t *testing.T, reg *Registry) string {
	t.Helper()
	fp, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

// PutForward's conflict update rewrites Account and App in place: same
// rowid, every other fingerprinted column unchanged. Each must move the
// digest.
func TestFingerprintSeesAForwardRowsAccountAndApp(t *testing.T) {
	reg := openTestRegistry(t)
	rt := validForward("shop.example.com", "home")
	if err := reg.PutForward(rt); err != nil {
		t.Fatal(err)
	}
	prev := fingerprintOf(t, reg)
	for _, step := range []struct {
		name string
		edit func(*Route)
	}{
		{"account", func(r *Route) { r.Account = "baj" }},
		{"app", func(r *Route) { r.App = "blog" }},
	} {
		step.edit(&rt)
		if err := reg.PutForward(rt); err != nil {
			t.Fatal(err)
		}
		fp := fingerprintOf(t, reg)
		if fp == prev {
			t.Errorf("a PutForward that changed only %s left the fingerprint at %s", step.name, fp)
		}
		prev = fp
	}
}

// DeleteForward of the highest-rowid row and PutForward of another hostname
// with the same declared fields reuses the rowid; the digest must still move.
func TestFingerprintSeesAHostReplacedOnItsRowid(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.PutForward(validForward("a.example.com", "home")); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutForward(validForward("old.example.com", "home")); err != nil {
		t.Fatal(err)
	}
	rowid := func(host string) int64 {
		t.Helper()
		var id int64
		if err := reg.sql.QueryRow(`SELECT rowid FROM routes WHERE host = ?`, host).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldID := rowid("old.example.com")
	before := fingerprintOf(t, reg)
	if deleted, err := reg.DeleteForward("old.example.com"); err != nil || !deleted {
		t.Fatalf("DeleteForward = %v, %v", deleted, err)
	}
	if err := reg.PutForward(validForward("new.example.com", "home")); err != nil {
		t.Fatal(err)
	}
	if id := rowid("new.example.com"); id != oldID {
		t.Fatalf("the new row took rowid %d, not %d; the test needs the reuse", id, oldID)
	}
	if after := fingerprintOf(t, reg); after == before {
		t.Fatalf("replacing old.example.com by new.example.com on rowid %d left the fingerprint at %s", oldID, after)
	}
}

// Each identity column, changed alone by raw SQL behind every writer, moves
// the digest, and each change is distinct from the others.
func TestFingerprintSeesEachIdentityColumn(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: "h.example.com", Kind: "instance", Socket: "/s", App: "shop", Account: "bah", Status: "ready", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	base := fingerprintOf(t, reg)
	seen := map[string]string{base: "the base row"}
	for _, c := range []struct{ column, set, reset string }{
		{"host", "host = 'g.example.com'", "host = 'h.example.com'"},
		{"kind", "kind = 'service'", "kind = 'instance'"},
		{"account", "account = 'baj'", "account = 'bah'"},
		{"app", "app = 'blog'", "app = 'shop'"},
		{"platform", "platform = 1", "platform = 0"},
	} {
		if _, err := reg.sql.Exec(`UPDATE routes SET ` + c.set); err != nil {
			t.Fatal(err)
		}
		fp := fingerprintOf(t, reg)
		if prev, dup := seen[fp]; dup {
			t.Errorf("%s changed: fingerprint %s is the same as %s's", c.column, fp, prev)
		}
		seen[fp] = c.column
		if _, err := reg.sql.Exec(`UPDATE routes SET ` + c.reset); err != nil {
			t.Fatal(err)
		}
		if fp := fingerprintOf(t, reg); fp != base {
			t.Fatalf("%s reset: fingerprint %s, want the base %s", c.column, fp, base)
		}
	}
}

// A forward row's admission reads every forbidden column (InertForward), so
// each one, set alone on a stored forward row, moves the digest: the edge
// must reload and refuse the row. Steering, pool and the rest are not
// otherwise hashed for a row of any other kind.
func TestFingerprintSeesEachForbiddenColumnOfAForwardRow(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	if err := reg.PutForward(validForward(host, "home")); err != nil {
		t.Fatal(err)
	}
	base := fingerprintOf(t, reg)
	for _, c := range ForwardForbidden {
		var v, zero any = "x", ""
		if c.Type == "INTEGER" {
			v, zero = 1, 0
		}
		if _, err := reg.sql.Exec(`UPDATE routes SET `+c.Column+` = ? WHERE host = ?`, v, host); err != nil {
			t.Fatalf("%s: %v", c.Column, err)
		}
		if fp := fingerprintOf(t, reg); fp == base {
			t.Errorf("forbidden %s set on a forward row left the fingerprint at the inert row's %s", c.Column, fp)
		}
		if _, err := reg.sql.Exec(`UPDATE routes SET `+c.Column+` = ? WHERE host = ?`, zero, host); err != nil {
			t.Fatalf("%s: %v", c.Column, err)
		}
	}
	if fp := fingerprintOf(t, reg); fp != base {
		t.Fatalf("every forbidden column back at zero: fingerprint %s, want %s", fp, base)
	}
}

// The inertness term is a forward row's only: steering on a row of another
// kind still does not move the digest (Route.Steering's exclusion).
func TestFingerprintInertnessTermIsForwardRowsOnly(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: "h.example.com", Kind: "instance", Socket: "/s", Status: "ready", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	before := fingerprintOf(t, reg)
	if _, err := reg.sql.Exec(`UPDATE routes SET steering = 'x'`); err != nil {
		t.Fatal(err)
	}
	if after := fingerprintOf(t, reg); after != before {
		t.Fatalf("steering on an instance row moved the fingerprint %s -> %s", before, after)
	}
	if !strings.HasPrefix(before, "1:") {
		t.Fatalf("fingerprint %s does not count one route", before)
	}
}
