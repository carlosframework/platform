package registry

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestRegionalDomainsTable pins the regional_domains table (#447, spec §7.2)
// on a local registry and over the remote transport the root passes use:
// a claim's rows written as one set, an ordered list, a Fingerprint that
// moves on what the edge reads (host, target, account, app, region) and not
// on created_at, and an idempotent empty set that removes a claim's rows.
func TestRegionalDomainsTable(t *testing.T) {
	local := openTestRegistry(t)
	t.Cleanup(func() { local.Close() })
	remote, _ := remoteTestRegistry(t)
	for _, c := range []struct {
		name string
		reg  *Registry
	}{{"local", local}, {"remote", remote}} {
		t.Run(c.name, func(t *testing.T) { regionalTableCase(t, c.reg) })
	}
}

func regionalTableCase(t *testing.T, reg *Registry) {
	t.Helper()
	fp := func() string {
		t.Helper()
		s, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	list := func() []RegionalDomain {
		t.Helper()
		got, err := reg.ListRegional()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	set := func(host string, rows ...RegionalDomain) {
		t.Helper()
		if err := reg.ReplaceRegionalSet(host, rows); err != nil {
			t.Fatalf("ReplaceRegionalSet(%s): %v", host, err)
		}
	}
	empty := fp()
	if got := list(); len(got) != 0 {
		t.Fatalf("a fresh registry lists %+v", got)
	}

	star := RegionalDomain{Host: "*.shop.example.com", Target: "shop-uk.example.net", Account: "abc", App: "shop", Region: "uk", CreatedAt: 100}
	apex := RegionalDomain{Host: "shop.example.com", Target: "shop-uk.example.net", Account: "abc", App: "shop", Region: "uk", CreatedAt: 100}
	deny := RegionalDomain{Host: "cafe.example.com", Account: "abc", App: "cafe", Region: "uk", CreatedAt: 100}
	set(apex.Host, apex, star)
	set(deny.Host, deny)
	// Ordered by host: "*" sorts before letters.
	if got, want := list(), []RegionalDomain{star, deny, apex}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ListRegional =\n%+v\nwant\n%+v", got, want)
	}
	withRows := fp()
	if withRows == empty {
		t.Fatal("Fingerprint blind to new regional_domains rows")
	}

	// A rewrite with only a new created_at: same digest, and created_at
	// itself is kept (ON CONFLICT updates target, account, app, region only).
	again, againStar := apex, star
	again.CreatedAt, againStar.CreatedAt = 999, 999
	set(apex.Host, again, againStar)
	if got := fp(); got != withRows {
		t.Fatalf("Fingerprint moved on a created_at-only rewrite: %s -> %s", withRows, got)
	}
	if got := list(); got[0].CreatedAt != 100 || got[2].CreatedAt != 100 {
		t.Fatalf("rewrite changed created_at: %+v", got)
	}

	// Each field the edge reads moves the digest.
	for _, mod := range []struct {
		field string
		set   func(*RegionalDomain)
	}{
		{"target", func(d *RegionalDomain) { d.Target = "" }},
		{"account", func(d *RegionalDomain) { d.Account = "other" }},
		{"app", func(d *RegionalDomain) { d.App = "cafe" }},
		{"region", func(d *RegionalDomain) { d.Region = "" }},
	} {
		before := fp()
		d, ds := apex, star
		mod.set(&d)
		mod.set(&ds)
		set(apex.Host, d, ds)
		if fp() == before {
			t.Fatalf("Fingerprint blind to a %s change", mod.field)
		}
		d.CreatedAt, ds.CreatedAt = 100, 100
		if got := list(); got[0] != ds || got[2] != d {
			t.Fatalf("after a %s change the rows are %+v, want %+v and %+v", mod.field, got, ds, d)
		}
		set(apex.Host, apex, star)
	}
	if got := fp(); got != withRows {
		t.Fatalf("Fingerprint after restoring the rows = %s, want %s", got, withRows)
	}

	// A smaller set removes the claim's other key in the same write; other
	// claims' rows are untouched.
	set(apex.Host, apex)
	if got, want := list(), []RegionalDomain{deny, apex}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the apex-only set ListRegional = %+v, want %+v", got, want)
	}
	set(apex.Host, apex, star)

	// The empty set removes a claim's rows and is idempotent, and removing
	// every row restores the empty digest.
	for _, h := range []string{apex.Host, deny.Host, apex.Host, "never.example.com"} {
		set(h)
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("after the empty sets ListRegional = %+v", got)
	}
	if got := fp(); got != empty {
		t.Fatalf("Fingerprint after add+remove = %s, want back to %s", got, empty)
	}
}

// TestReplaceRegionalSetRefusesForeignKeys: a set holds only its claim's
// keys (the apex and "*.<apex>"); any other key refuses the whole set and
// writes nothing, so one claim's write can never touch another's rows.
func TestReplaceRegionalSetRefusesForeignKeys(t *testing.T) {
	local := openTestRegistry(t)
	t.Cleanup(func() { local.Close() })
	remote, _ := remoteTestRegistry(t)
	for _, c := range []struct {
		name string
		reg  *Registry
	}{{"local", local}, {"remote", remote}} {
		t.Run(c.name, func(t *testing.T) {
			apex := RegionalDomain{Host: "shop.example.com", Account: "abc", App: "shop"}
			for _, rows := range [][]RegionalDomain{
				{apex, {Host: "cafe.example.com"}},
				{apex, {Host: "*.cafe.example.com"}},
				{apex, {Host: "a.shop.example.com"}},
				{apex, apex},
			} {
				if err := c.reg.ReplaceRegionalSet("shop.example.com", rows); err == nil {
					t.Errorf("set %+v accepted", rows)
				}
			}
			if err := c.reg.ReplaceRegionalSet("", nil); err == nil {
				t.Error("a set with no claim host accepted")
			}
			if got, err := c.reg.ListRegional(); err != nil || len(got) != 0 {
				t.Fatalf("a refused set wrote %+v (%v)", got, err)
			}
		})
	}
}

// TestReplaceRegionalSetIsAtomic (#447 ruling 7): a claim's apex and star
// rows are one transaction. A failure on any row, injected at the SQL level
// on the registry's own file, leaves the claim's rows exactly as they were
// (none on a first write, the old pair on a rewrite or a removal), on a
// local registry and through the remote transport.
func TestReplaceRegionalSetIsAtomic(t *testing.T) {
	localPath := filepath.Join(t.TempDir(), "registry.db")
	local, err := Open(localPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	remote, remotePath := remoteTestRegistry(t)
	for _, c := range []struct {
		name string
		reg  *Registry
		path string
	}{{"local", local, localPath}, {"remote", remote, remotePath}} {
		t.Run(c.name, func(t *testing.T) {
			apex := RegionalDomain{Host: "shop.example.com", Target: "shop-uk.example.net", Account: "abc", App: "shop", Region: "uk", CreatedAt: 100}
			star := apex
			star.Host = "*.shop.example.com"
			list := func() []RegionalDomain {
				t.Helper()
				got, err := c.reg.ListRegional()
				if err != nil {
					t.Fatal(err)
				}
				return got
			}

			// First write, the star's INSERT fails: neither row.
			drop := injectRegionalFault(t, c.path, "INSERT", "NEW.host = '*.shop.example.com'")
			if err := c.reg.ReplaceRegionalSet(apex.Host, []RegionalDomain{apex, star}); err == nil {
				t.Fatal("a set whose star write failed reported success")
			}
			if got := list(); len(got) != 0 {
				t.Fatalf("a failed first set left %+v, want no row", got)
			}
			drop()
			if err := c.reg.ReplaceRegionalSet(apex.Host, []RegionalDomain{apex, star}); err != nil {
				t.Fatal(err)
			}
			pair := list()
			if len(pair) != 2 {
				t.Fatalf("rows = %+v, want the pair", pair)
			}

			// Rewrite to deny, the star's UPDATE fails: the old pair stays.
			drop = injectRegionalFault(t, c.path, "UPDATE", "NEW.host = '*.shop.example.com'")
			da, ds := apex, star
			da.Target, ds.Target = "", ""
			if err := c.reg.ReplaceRegionalSet(apex.Host, []RegionalDomain{da, ds}); err == nil {
				t.Fatal("a rewrite whose star update failed reported success")
			}
			if got := list(); !reflect.DeepEqual(got, pair) {
				t.Fatalf("a failed rewrite left %+v, want %+v", got, pair)
			}
			drop()

			// Removal, and an apex-only set (the star removed), with the
			// star's DELETE failing: the old pair stays.
			drop = injectRegionalFault(t, c.path, "DELETE", "OLD.host = '*.shop.example.com'")
			for _, rows := range [][]RegionalDomain{nil, {apex}} {
				if err := c.reg.ReplaceRegionalSet(apex.Host, rows); err == nil {
					t.Fatalf("set %+v whose star delete failed reported success", rows)
				}
				if got := list(); !reflect.DeepEqual(got, pair) {
					t.Fatalf("a failed set %+v left %+v, want %+v", rows, got, pair)
				}
			}
			drop()
			if err := c.reg.ReplaceRegionalSet(apex.Host, nil); err != nil {
				t.Fatal(err)
			}
			if got := list(); len(got) != 0 {
				t.Fatalf("after the removal rows = %+v", got)
			}
		})
	}
}

// injectRegionalFault opens the registry file a second time and creates a
// BEFORE trigger on regional_domains that raises when cond holds; the
// returned func drops it.
func injectRegionalFault(t *testing.T, path, event, cond string) (drop func()) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	name := "inject_regional_" + strings.ToLower(event)
	for _, q := range []string{
		"PRAGMA busy_timeout=5000",
		"CREATE TRIGGER " + name + " BEFORE " + event + " ON regional_domains WHEN " + cond +
			" BEGIN SELECT RAISE(FAIL, 'injected'); END",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return func() {
		t.Helper()
		if _, err := db.Exec("DROP TRIGGER " + name); err != nil {
			t.Fatal(err)
		}
	}
}
