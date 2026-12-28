package registry

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The domains pass and `carlos accounts migrate` don't change an import's
// account while it is under way (#2117): the writes they make refuse a host
// the import journal holds, in each of its states, and write nothing. Other
// writers, `carlos add` and `carlos remove` among them, don't ask the journal. A mint is the
// pass's own, so it is made on local.
func TestImportGuard(t *testing.T) {
	path := t.TempDir() + "/registry.db"
	reg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	assertImportGuard(t, reg, reg)
}

// The same through root's registry child: the refusal keeps its identity
// across the pipe.
func TestRemoteImportGuard(t *testing.T) {
	remote, path := remoteTestRegistry(t)
	local, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	assertImportGuard(t, remote, local)
}

// assertImportGuard writes through reg; local owns the journal.
func assertImportGuard(t *testing.T, reg, local *Registry) {
	t.Helper()
	if err := local.Upsert(legacyRow()); err != nil {
		t.Fatal(err)
	}
	other := legacyRow()
	other.Host = "plain.shop.example.com"
	if err := local.Upsert(other); err != nil {
		t.Fatal(err)
	}
	refused := func(state string) {
		t.Helper()
		before, err := local.Get(importHost)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.SetAccount(importHost, "cac"); !errors.Is(err, ErrImportUnderway) {
			t.Errorf("%s: SetAccount = %v, want ErrImportUnderway", state, err)
		}
		// No mint is made there.
		if err := local.MintRoute(mintOf(importHost, other)); !errors.Is(err, ErrImportUnderway) {
			t.Errorf("%s: a mint at the import's host = %v, want ErrImportUnderway", state, err)
		}
		after, err := local.Get(importHost)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Errorf("%s: the route changed:\nbefore %+v\nafter  %+v", state, before, after)
		}
		// Nor is the row deleted on the strength of a list, however like the
		// listed one it is.
		if before != nil {
			if deleted, err := local.DeleteIfUnchanged(*before); err != nil || deleted {
				t.Errorf("%s: DeleteIfUnchanged = %v %v, want the row kept", state, deleted, err)
			}
			mustRoute(t, local, importHost)
		}
		// Any other host is written as before.
		for _, acct := range []string{"cac", "bab"} {
			if err := reg.SetAccount(other.Host, acct); err != nil {
				t.Errorf("%s: SetAccount elsewhere: %v", state, err)
			}
			if got := mustRoute(t, local, other.Host); got.Account != acct {
				t.Errorf("%s: the other route's account = %q, want %q", state, got.Account, acct)
			}
		}
	}

	stored := mustRoute(t, local, importHost)
	if err := local.SwapForImport(ImportJournal{Host: importHost, SeedID: importSeedID, RecordKey: importRecordKey, Original: stored, At: 1}, swapRow()); err != nil {
		t.Fatal(err)
	}
	refused(JournalSwapped)
	if err := local.CloseImportGate(importHost, importSeedID, 1); err != nil {
		t.Fatal(err)
	}
	refused(JournalRollingBack)
	// With the import's own row gone there is nothing to replace, and still
	// nothing is created.
	if err := local.Delete(importHost); err != nil {
		t.Fatal(err)
	}
	refused(JournalRollingBack + ", no row")
	if err := local.RestoreImportRoute(importHost, importSeedID); err != nil {
		t.Fatal(err)
	}
	refused(JournalCleanupPending)
	// A row whose original no longer parses still holds its host.
	db, err := sql.Open("sqlite", local.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE import_journal SET original = '{' WHERE host = ?`, importHost); err != nil {
		t.Fatal(err)
	}
	refused("an unreadable original")
	if _, err := db.Exec(`DELETE FROM import_journal WHERE host = ?`, importHost); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Once the journal lets go, both write again.
	mustUpsert(t, local, legacyRow())
	src := mustRoute(t, local, importHost)
	if err := local.Delete(importHost); err != nil {
		t.Fatal(err)
	}
	if err := local.MintRoute(mintOf(importHost, src)); err != nil {
		t.Fatalf("MintRoute after the import: %v", err)
	}
	if err := reg.SetAccount(importHost, "cac"); err != nil {
		t.Fatalf("SetAccount after the import: %v", err)
	}
	if got := mustRoute(t, local, importHost); got.Account != "cac" {
		t.Fatalf("account = %q, want cac", got.Account)
	}
	// A host with no row and no import is no error, as before.
	if err := reg.SetAccount("nobody.example.com", "cac"); err != nil {
		t.Fatalf("SetAccount of an unknown host: %v", err)
	}
}

// mintOf is the platform route a domains pass would copy from src.
func mintOf(host string, src Route) Route {
	return Route{Host: host, Kind: src.Kind, Socket: src.Socket, Addr: src.Addr, App: src.App,
		Account: src.Account, Status: "ready", Platform: true}
}

// A mint creates a route and never replaces one.
func TestMintRouteReplacesNobodysRoute(t *testing.T) {
	const host = "shop.bab.oncarlos.test"
	reg := openTestRegistry(t)
	mustUpsert(t, reg, legacyRow(), Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready",
		Socket: "/run/carlos/other.sock", DBPath: "/data/other.db"})
	src, taken := mustRoute(t, reg, importHost), mustRoute(t, reg, host)
	if err := reg.MintRoute(mintOf(host, src)); !errors.Is(err, ErrMintTaken) {
		t.Errorf("a mint over a route = %v, want ErrMintTaken", err)
	}
	if got := mustRoute(t, reg, host); !reflect.DeepEqual(got, taken) {
		t.Errorf("the route changed: %+v, want %+v", got, taken)
	}
	if err := reg.Delete(host); err != nil {
		t.Fatal(err)
	}
	if err := reg.MintRoute(mintOf(host, src)); err != nil {
		t.Fatal(err)
	}
	if got := mustRoute(t, reg, host); got.Addr != src.Addr || !got.Platform {
		t.Fatalf("minted %+v", got)
	}
}

// A canary's route the platform minted is rebuilt from the mint, and only by
// one for the same app and account.
func TestMintRouteRebuildsThePlatformsOwnCanary(t *testing.T) {
	const host = "beta.shop.bab.oncarlos.test"
	own := Route{Host: host, Kind: "static", App: "shop", Account: "bab", Status: "ready", Channel: "stable", Platform: true, Canary: true}
	mint := own
	mint.Channel = "canary/beta"
	with := func(change func(*Route)) Route { rt := own; change(&rt); return rt }
	for name, c := range map[string]struct {
		stored Route
		want   error
	}{
		"its own":          {own, nil},
		"another app's":    {with(func(rt *Route) { rt.App = "blog" }), ErrMintTaken},
		"another account":  {with(func(rt *Route) { rt.Account = "cac" }), ErrMintTaken},
		"not a canary's":   {with(func(rt *Route) { rt.Canary = false }), ErrMintTaken},
		"not the platform": {with(func(rt *Route) { rt.Platform = false }), ErrMintTaken},
	} {
		t.Run(name, func(t *testing.T) {
			reg := openTestRegistry(t)
			mustUpsert(t, reg, c.stored)
			before := mustRoute(t, reg, host)
			if err := reg.MintRoute(mint); !errors.Is(err, c.want) {
				t.Fatalf("= %v, want %v", err, c.want)
			}
			got := mustRoute(t, reg, host)
			if c.want == nil && got.Channel != mint.Channel {
				t.Fatalf("channel %q, want %q", got.Channel, mint.Channel)
			}
			if c.want != nil && !reflect.DeepEqual(got, before) {
				t.Fatalf("the route changed: %+v, want %+v", got, before)
			}
		})
	}
	t.Run("by an apex", func(t *testing.T) {
		reg := openTestRegistry(t)
		mustUpsert(t, reg, own)
		apex := mint
		apex.Canary = false
		if err := reg.MintRoute(apex); !errors.Is(err, ErrMintTaken) {
			t.Fatalf("= %v, want ErrMintTaken", err)
		}
	})
}

// SetAccount's UPDATE leaves a journaled host out itself: it isn't written
// and then rolled back. The trigger stops any change of an account, and on a
// host with no import it fires.
func TestSetAccountNeverWritesAnImportsRow(t *testing.T) {
	reg := openTestRegistry(t)
	other := legacyRow()
	other.Host = "plain.shop.example.com"
	mustUpsert(t, reg, legacyRow(), other)
	stored := mustRoute(t, reg, importHost)
	if err := reg.SwapForImport(ImportJournal{Host: importHost, SeedID: importSeedID, RecordKey: importRecordKey, Original: stored, At: 1}, swapRow()); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.sql.Exec(`CREATE TRIGGER no_account_write BEFORE UPDATE OF account ON routes BEGIN SELECT RAISE(ABORT, 'account write attempted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetAccount(other.Host, "cac"); err == nil || !strings.Contains(err.Error(), "account write attempted") {
		t.Fatalf("a host with no import = %v, want the trigger's abort (it isn't armed)", err)
	}
	if err := reg.SetAccount(importHost, "cac"); !errors.Is(err, ErrImportUnderway) {
		t.Fatalf("the import's host = %v, want ErrImportUnderway", err)
	}
}

// The mint is the agent's own, on the registry it opened: root's child
// makes none.
func TestMintRouteIsLocalOnly(t *testing.T) {
	remote, _ := remoteTestRegistry(t)
	if err := remote.MintRoute(mintOf("shop.bab.oncarlos.test", legacyRow())); !errors.Is(err, errRemoteMethod) {
		t.Fatalf("MintRoute through root's child = %v, want errRemoteMethod", err)
	}
}
