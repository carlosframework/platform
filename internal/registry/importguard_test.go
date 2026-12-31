package registry

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The domains pass and `carlos add`'s short form don't change an import's
// account while it is under way (#2117): the writes they make refuse a host
// the import journal holds, in each of its states, and write nothing, also
// when the row is just as listed. `carlos add` with its other flags and
// `carlos remove` don't ask the journal.
func TestImportGuard(t *testing.T) {
	ctx := context.Background()
	local, err := Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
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
		listed := legacyRow() // with no row there, the one that was
		if before != nil {
			listed = *before
		}
		if ok, err := local.SetAccountIfUnchanged(ctx, listed, "cac"); ok || !errors.Is(err, ErrImportUnderway) {
			t.Errorf("%s: SetAccountIfUnchanged = %v %v, want ErrImportUnderway", state, ok, err)
		}
		// No mint is made there.
		src := mustRoute(t, local, other.Host)
		if ok, err := local.AddPlatformRoute(mintOf(importHost, src), src); ok || !errors.Is(err, ErrImportUnderway) {
			t.Errorf("%s: a mint at the import's host = %v %v, want ErrImportUnderway", state, ok, err)
		}
		// Nor is one made from the import's route, however like the listed one it is.
		if ok, err := local.AddPlatformRoute(mintOf("new.shop.example.com", listed), listed); ok || !errors.Is(err, ErrImportUnderway) {
			t.Errorf("%s: a mint from the import's route = %v %v, want ErrImportUnderway", state, ok, err)
		}
		if rt, err := local.Get("new.shop.example.com"); err != nil || rt != nil {
			t.Errorf("%s: a mint from the import's route wrote %+v %v", state, rt, err)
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
			if ok, err := local.SetAccountIfUnchanged(ctx, mustRoute(t, local, other.Host), acct); err != nil || !ok {
				t.Errorf("%s: SetAccountIfUnchanged elsewhere: %v %v", state, ok, err)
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
	if err := local.Delete(importHost); err != nil {
		t.Fatal(err)
	}
	src := mustRoute(t, local, other.Host)
	if ok, err := local.AddPlatformRoute(mintOf(importHost, src), src); err != nil || !ok {
		t.Fatalf("AddPlatformRoute after the import: %v %v", ok, err)
	}
	if ok, err := local.SetAccountIfUnchanged(ctx, mustRoute(t, local, importHost), "cac"); err != nil || !ok {
		t.Fatalf("SetAccountIfUnchanged after the import: %v %v", ok, err)
	}
	if got := mustRoute(t, local, importHost); got.Account != "cac" {
		t.Fatalf("account = %q, want cac", got.Account)
	}
	// A host with no row and no import is no error, as before.
	if ok, err := local.SetAccountIfUnchanged(ctx, Route{Host: "nobody.example.com"}, "cac"); err != nil || ok {
		t.Fatalf("SetAccountIfUnchanged of an unknown host: %v %v", ok, err)
	}
}

// mintOf is the platform route a domains pass would copy from src.
func mintOf(host string, src Route) Route {
	return Route{Host: host, Kind: src.Kind, Socket: src.Socket, Addr: src.Addr, App: src.App,
		Account: src.Account, Status: "ready", Platform: true}
}

// A mint creates a route and never replaces one.
func TestAMintReplacesNobodysRoute(t *testing.T) {
	const host = "shop.bab.oncarlos.test"
	reg := openTestRegistry(t)
	mustUpsert(t, reg, legacyRow(), Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready",
		Socket: "/run/carlos/other.sock", DBPath: "/data/other.db"})
	src, taken := mustRoute(t, reg, importHost), mustRoute(t, reg, host)
	if ok, err := reg.AddPlatformRoute(mintOf(host, src), src); err != nil || ok {
		t.Errorf("a mint over a route = %v %v, want nothing written", ok, err)
	}
	if got := mustRoute(t, reg, host); !reflect.DeepEqual(got, taken) {
		t.Errorf("the route changed: %+v, want %+v", got, taken)
	}
	if err := reg.Delete(host); err != nil {
		t.Fatal(err)
	}
	if ok, err := reg.AddPlatformRoute(mintOf(host, src), src); err != nil || !ok {
		t.Fatalf("the mint = %v %v", ok, err)
	}
	if got := mustRoute(t, reg, host); got.Addr != src.Addr || !got.Platform {
		t.Fatalf("minted %+v", got)
	}
}

// A canary's route the platform minted is rebuilt from the mint, and only by
// one for the same app and account.
func TestAMintRebuildsThePlatformsOwnCanary(t *testing.T) {
	const host = "beta.shop.bab.oncarlos.test"
	own := Route{Host: host, Kind: "static", App: "shop", Account: "bab", Status: "ready", Channel: "stable", Platform: true, Canary: true}
	mint := own
	mint.Channel = "canary/beta"
	with := func(change func(*Route)) Route { rt := own; change(&rt); return rt }
	source := legacyRow()
	source.Kind, source.Account = "static", "bab"
	for name, c := range map[string]struct {
		stored Route
		want   bool
	}{
		"its own":          {own, true},
		"another app's":    {with(func(rt *Route) { rt.App = "blog" }), false},
		"another account":  {with(func(rt *Route) { rt.Account = "cac" }), false},
		"not a canary's":   {with(func(rt *Route) { rt.Canary = false }), false},
		"not the platform": {with(func(rt *Route) { rt.Platform = false }), false},
	} {
		t.Run(name, func(t *testing.T) {
			reg := openTestRegistry(t)
			mustUpsert(t, reg, source, c.stored)
			before := mustRoute(t, reg, host)
			if ok, err := reg.AddPlatformRoute(mint, mustRoute(t, reg, source.Host)); err != nil || ok != c.want {
				t.Fatalf("= %v %v, want %v", ok, err, c.want)
			}
			got := mustRoute(t, reg, host)
			if c.want && got.Channel != mint.Channel {
				t.Fatalf("channel %q, want %q", got.Channel, mint.Channel)
			}
			if !c.want && !reflect.DeepEqual(got, before) {
				t.Fatalf("the route changed: %+v, want %+v", got, before)
			}
		})
	}
	t.Run("by an apex", func(t *testing.T) {
		reg := openTestRegistry(t)
		mustUpsert(t, reg, source, own)
		apex := mint
		apex.Canary = false
		if ok, err := reg.AddPlatformRoute(apex, mustRoute(t, reg, source.Host)); err != nil || ok {
			t.Fatalf("= %v %v, want nothing written", ok, err)
		}
	})
}

// SetAccountIfUnchanged's UPDATE leaves a journaled host out itself: it isn't written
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
	ctx := context.Background()
	if _, err := reg.SetAccountIfUnchanged(ctx, mustRoute(t, reg, other.Host), "cac"); err == nil || !strings.Contains(err.Error(), "account write attempted") {
		t.Fatalf("a host with no import = %v, want the trigger's abort (it isn't armed)", err)
	}
	if _, err := reg.SetAccountIfUnchanged(ctx, mustRoute(t, reg, importHost), "cac"); !errors.Is(err, ErrImportUnderway) {
		t.Fatalf("the import's host = %v, want ErrImportUnderway", err)
	}
}

// The mint is the agent's own, on the registry it opened: root's child
// makes none.
func TestAMintIsLocalOnly(t *testing.T) {
	remote, _ := remoteTestRegistry(t)
	if _, err := remote.AddPlatformRoute(mintOf("shop.bab.oncarlos.test", legacyRow()), legacyRow()); !errors.Is(err, errRemoteMethod) {
		t.Fatalf("AddPlatformRoute through root's child = %v, want errRemoteMethod", err)
	}
}
