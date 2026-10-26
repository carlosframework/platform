package registry

import (
	"errors"
	"strings"
	"testing"
)

// The platform alias (a domains-minted apex, Platform) copies its source
// instance's socket once, at mint time. These tests pin #338 and #392: every
// registry door that moves an instance's socket moves the same tenant's
// aliases that name it, in the same transaction, and never another tenant's.

const (
	aliasSrc     = "shop-a.abc.example.com"
	aliasApex    = "shop.abc.example.com"
	aliasOther   = "shop.xyz.example.com"
	aliasFlat    = "/run/carlos/" + aliasSrc + ".sock"
	aliasNested  = "/run/carlos/instances/" + aliasSrc + "/app.sock"
	aliasFlatDB  = "/data/" + aliasSrc + ".db"
	aliasNestDB  = "/data/instances/" + aliasSrc + "/" + aliasSrc + ".db"
	aliasAccount = "abc"
)

func aliasSource(sock, db string) Route {
	return Route{Host: aliasSrc, Kind: "instance", App: "shop", Account: aliasAccount, Hibernate: true, Socket: sock, DBPath: db}
}

func aliasMint(host, account, sock string) Route {
	return Route{Host: host, Kind: "instance", App: "shop", Account: account, Platform: true, Socket: sock}
}

func mustUpsert(t *testing.T, r *Registry, rts ...Route) {
	t.Helper()
	for _, rt := range rts {
		if err := r.Upsert(rt); err != nil {
			t.Fatalf("upsert %s: %v", rt.Host, err)
		}
	}
}

func socketOf(t *testing.T, r *Registry, host string) string {
	t.Helper()
	return mustRoute(t, r, host).Socket
}

// Nesting and un-nesting (the layout pass's one door) carry the alias both
// ways. Another account's alias that happens to name the same path, and a
// non-platform row on it, stay where they are.
func TestSetInstancePathsCarriesTheTenantsAliases(t *testing.T) {
	r := openTestRegistry(t)
	mustUpsert(t, r,
		aliasSource(aliasFlat, aliasFlatDB),
		aliasMint(aliasApex, aliasAccount, aliasFlat),
		aliasMint(aliasOther, "xyz", aliasFlat),
		Route{Host: "hand.abc.example.com", Kind: "instance", App: "shop", Account: aliasAccount, Socket: aliasFlat},
	)
	if err := r.SetInstancePaths(aliasSrc, aliasFlatDB, aliasFlat, aliasNestDB, aliasNested); err != nil {
		t.Fatal(err)
	}
	if got := socketOf(t, r, aliasApex); got != aliasNested {
		t.Errorf("alias after nesting = %q, want %q", got, aliasNested)
	}
	if got := socketOf(t, r, aliasOther); got != aliasFlat {
		t.Errorf("another account's alias moved to %q", got)
	}
	if got := socketOf(t, r, "hand.abc.example.com"); got != aliasFlat {
		t.Errorf("a non-platform row moved to %q", got)
	}
	if err := r.SetInstancePaths(aliasSrc, aliasNestDB, aliasNested, aliasFlatDB, aliasFlat); err != nil {
		t.Fatal(err)
	}
	if got := socketOf(t, r, aliasApex); got != aliasFlat {
		t.Errorf("alias after un-nesting = %q, want %q", got, aliasFlat)
	}
	// A missed CAS moves nothing, the alias included.
	if err := r.SetInstancePaths(aliasSrc, aliasNestDB, aliasNested, "/x", "/y"); !errors.Is(err, ErrPathsChanged) {
		t.Fatalf("stale CAS = %v", err)
	}
	if got := socketOf(t, r, aliasApex); got != aliasFlat {
		t.Errorf("alias moved on a missed CAS: %q", got)
	}
}

// A row that lands with a new socket (a move landing, a re-mint, an
// adoption's insert, `carlos add` over the host) carries the same tenant's
// aliases that name its other-layout socket or its previous one.
func TestUpsertCarriesTheTenantsAliases(t *testing.T) {
	t.Run("insert nested over a flat alias", func(t *testing.T) {
		r := openTestRegistry(t)
		mustUpsert(t, r, aliasMint(aliasApex, aliasAccount, aliasFlat), aliasMint(aliasOther, "xyz", aliasFlat))
		mustUpsert(t, r, aliasSource(aliasNested, aliasNestDB))
		if got := socketOf(t, r, aliasApex); got != aliasNested {
			t.Errorf("alias = %q, want %q", got, aliasNested)
		}
		if got := socketOf(t, r, aliasOther); got != aliasFlat {
			t.Errorf("another account's alias moved to %q", got)
		}
	})
	t.Run("rewrite from a foreign socket", func(t *testing.T) {
		r := openTestRegistry(t)
		mustUpsert(t, r, aliasSource("/srv/shop.sock", ""), aliasMint(aliasApex, aliasAccount, "/srv/shop.sock"))
		mustUpsert(t, r, aliasSource(aliasNested, aliasNestDB))
		if got := socketOf(t, r, aliasApex); got != aliasNested {
			t.Errorf("alias = %q, want %q", got, aliasNested)
		}
	})
	t.Run("a new tenant on the host takes nobody's alias", func(t *testing.T) {
		r := openTestRegistry(t)
		mustUpsert(t, r, aliasSource("/srv/shop.sock", ""), aliasMint(aliasApex, aliasAccount, "/srv/shop.sock"))
		next := aliasSource(aliasNested, aliasNestDB)
		next.Account = "xyz"
		mustUpsert(t, r, next)
		if got := socketOf(t, r, aliasApex); got != "/srv/shop.sock" {
			t.Errorf("the previous tenant's alias followed a new tenant to %q", got)
		}
	})
	t.Run("another app of the same account is left alone", func(t *testing.T) {
		r := openTestRegistry(t)
		other := aliasMint(aliasApex, aliasAccount, aliasFlat)
		other.App = "blog"
		mustUpsert(t, r, other, aliasSource(aliasNested, aliasNestDB))
		if got := socketOf(t, r, aliasApex); got != aliasFlat {
			t.Errorf("another app's alias moved to %q", got)
		}
	})
	t.Run("a platform upsert carries nothing", func(t *testing.T) {
		r := openTestRegistry(t)
		mustUpsert(t, r, aliasMint(aliasApex, aliasAccount, aliasFlat))
		mustUpsert(t, r, aliasMint("shop-2.abc.example.com", aliasAccount, aliasNested))
		if got := socketOf(t, r, aliasApex); got != aliasFlat {
			t.Errorf("a platform row moved another platform row to %q", got)
		}
	})
}

func TestLayoutSibling(t *testing.T) {
	long := strings.Repeat("a", 50) + ".example.com"
	for _, tc := range []struct{ host, sock, want string }{
		{aliasSrc, aliasFlat, aliasNested},
		{aliasSrc, aliasNested, aliasFlat},
		{aliasSrc, "/srv/shop.sock", ""},
		{aliasSrc, "/run/carlos/instances/other.example.com/app.sock", ""},
		{aliasSrc, "/run/carlos/other.example.com.sock", ""},
		{aliasSrc, "", ""},
		{"app", "/run/carlos/app.sock", "/run/carlos/instances/app/app.sock"},
		{"app", "/run/carlos/instances/app/app.sock", "/run/carlos/app.sock"},
		{"", "/run/carlos/.sock", ""},
	} {
		if got := LayoutSibling(tc.host, tc.sock); got != tc.want {
			t.Errorf("LayoutSibling(%q, %q) = %q, want %q", tc.host, tc.sock, got, tc.want)
		}
	}
	nested := LayoutSibling(long, "/run/carlos/"+long+".sock")
	if !strings.HasPrefix(nested, "/run/carlos/instances/_") || LayoutSibling(long, nested) != "/run/carlos/"+long+".sock" {
		t.Errorf("long host round trip: %q", nested)
	}
}

// RepointPlatformSocket is the repair's door: it moves an alias onto its
// source's socket only when the alias names the source's other-layout
// socket and both rows are one tenant's. Everything else is refused.
func TestRepointPlatformSocketRefusesAcrossTenants(t *testing.T) {
	r := openTestRegistry(t)
	mustUpsert(t, r, aliasMint(aliasApex, aliasAccount, aliasFlat), aliasMint(aliasOther, "xyz", aliasFlat))
	// Inserted with the source already nested: the Upsert carry would move
	// the same tenant's alias at once, so put it back to the stale state
	// the repair meets on a box today.
	mustUpsert(t, r, aliasSource(aliasNested, aliasNestDB))
	if _, err := r.sql.Exec(`UPDATE routes SET socket = ? WHERE host = ?`, aliasFlat, aliasApex); err != nil {
		t.Fatal(err)
	}

	if changed, err := r.RepointPlatformSocket(aliasOther, aliasSrc); err == nil || changed {
		t.Errorf("cross-account repoint = %v, %v; want a refusal", changed, err)
	}
	if got := socketOf(t, r, aliasOther); got != aliasFlat {
		t.Errorf("another account's alias moved to %q", got)
	}
	changed, err := r.RepointPlatformSocket(aliasApex, aliasSrc)
	if err != nil || !changed {
		t.Fatalf("repoint = %v, %v", changed, err)
	}
	if got := socketOf(t, r, aliasApex); got != aliasNested {
		t.Errorf("alias = %q, want %q", got, aliasNested)
	}
	// Idempotent: the alias no longer names the source's other socket.
	if changed, err := r.RepointPlatformSocket(aliasApex, aliasSrc); err != nil || changed {
		t.Errorf("second repoint = %v, %v; want no change", changed, err)
	}
	// Not a platform row, or a source that is itself a platform row: refused.
	if _, err := r.RepointPlatformSocket(aliasSrc, aliasApex); err == nil {
		t.Error("repoint of a non-platform row was accepted")
	}
	if _, err := r.RepointPlatformSocket("absent.example.com", aliasSrc); err == nil {
		t.Error("repoint of an absent alias was accepted")
	}
}
