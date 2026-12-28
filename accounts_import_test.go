package main

import (
	"context"
	"database/sql"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const migrateSeed = "sd_aaaaaaaaaaaaaaaaaaaaaaaaaa"

// importAt swaps host's route for an import of app in account acct.
func importAt(t *testing.T, reg *registry.Registry, host, app, acct string) {
	t.Helper()
	if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "127.0.0.1:8401", App: app, Account: acct,
		Status: "ready", Channel: "stable", CreatedAt: 1700000000}); err != nil {
		t.Fatal(err)
	}
	original, err := reg.Get(host)
	if err != nil || original == nil {
		t.Fatalf("get %s: %v %v", host, original, err)
	}
	next := registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/instances/a/app.sock",
		DBPath: "/data/instances/a/a.db", App: app, Account: acct, Status: "ready", Channel: "stable",
		Hibernate: true, Provisioned: true, ImportGate: "abc123",
		SeedSource: `{"id":"` + migrateSeed + `","kind":"import","state":"swapped"}`}
	if err := reg.SwapForImport(registry.ImportJournal{Host: host, SeedID: migrateSeed, Original: *original,
		RecordKey: "apps/" + acct + "/" + app + "/instances/" + host + ".json", At: 1}, next); err != nil {
		t.Fatal(err)
	}
}

// `carlos accounts migrate` relabels every route of the app's name, in any
// account. With one of them mid-import it refuses before anything is
// copied, dry run or not (#2117); when the import is over it runs.
func TestAccountsMigrateRefusesWhileAnImportIsUnderWay(t *testing.T) {
	tmp := t.TempDir()
	bin := sharedCarlos(t)
	storeDir, regPath := filepath.Join(tmp, "store"), filepath.Join(tmp, "registry.db")
	store := release.NewDirStore(storeDir)
	ctx := context.Background()
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	m := release.Manifest{Schema: 1, App: "demo", Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{"static": {File: "site.tar.gz"}}}
	if err := release.Ship(ctx, store, release.OpsAccount, m, map[string][]byte{"static": []byte("site bytes")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "demo", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	env := carlosTestEnv(t, "CARLOS_DEPLOYMENT_DIR="+storeDir, "CARLOS_RELEASE_PUBKEY="+pubB64,
		"CARLOS_RELEASE_KEY="+seed, "HOME="+tmp, "CARLOS_CONSOLE=", "CARLOS_DESTINATION=")
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env, cmd.Dir = env, tmp
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run("accounts", "create", "-registry", regPath, "-name", "kass", "-owner", "paul@keymail.dev")
	if err != nil {
		t.Fatalf("accounts create: %v\n%s", err, out)
	}
	sqid := regexp.MustCompile(`(?m)^\s*sqid:\s*(\S+)`).FindStringSubmatch(out)[1]
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "static", App: "demo", Account: release.OpsAccount,
		Status: "ready", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	importAt(t, reg, "shop.example.com", "demo", "cac")
	importAccounts := func() map[string]string {
		t.Helper()
		routes, err := reg.List()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, rt := range routes {
			got[rt.Host] = rt.Account
		}
		return got
	}
	before := importAccounts()
	for _, extra := range [][]string{{"-dry-run"}, nil} {
		out, err := run(append([]string{"accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid}, extra...)...)
		if err == nil || !strings.Contains(out, "an import is under way at shop.example.com, so nothing was copied.") {
			t.Fatalf("migrate %v during an import: %v\n%s", extra, err, out)
		}
		if keys, err := store.List(ctx, release.AppPrefix(sqid, "demo")); err != nil || len(keys) != 0 {
			t.Fatalf("destination after the refusal = %v %v, want nothing copied", keys, err)
		}
		if after := importAccounts(); !reflect.DeepEqual(after, before) {
			t.Fatalf("accounts after the refusal = %v, want %v", after, before)
		}
	}
	if err := reg.CommitImport("shop.example.com", migrateSeed); err != nil {
		t.Fatal(err)
	}
	if out, err := run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid); err != nil {
		t.Fatalf("migrate after the import: %v\n%s", err, out)
	}
	for host, acct := range importAccounts() {
		if acct != sqid {
			t.Errorf("%s: account %q after the migration, want %q", host, acct, sqid)
		}
	}
}

// Only the routes the migration would relabel count, and an import that
// starts after the check keeps its account when its turn comes.
func TestMigrationMeetsImports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := refuseImportsUnderway(reg, "demo", "bbw"); err != nil {
		t.Fatal(err)
	}
	importAt(t, reg, "shop.example.com", "demo", "cac")
	if err := refuseImportsUnderway(reg, "other", "bbw"); err != nil {
		t.Errorf("another app's import: %v", err)
	}
	if err := refuseImportsUnderway(reg, "demo", "cac"); err != nil {
		t.Errorf("an import already in the account: %v", err)
	}
	if err := refuseImportsUnderway(reg, "demo", "bbw"); err == nil || !strings.Contains(err.Error(), "shop.example.com") {
		t.Errorf("refusal = %v, want one naming shop.example.com", err)
	}
	for host, app := range map[string]string{"a.example.com": "demo", "z.example.com": "demo", "other.example.com": "other"} {
		if err := reg.Upsert(registry.Route{Host: host, Kind: "static", App: app, Account: "cac", Status: "ready", Channel: "stable"}); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	var stamped []string
	err = relabelRoutes(reg, routes, "demo", "bbw", func(host string) { stamped = append(stamped, host) })
	if err == nil || !strings.Contains(err.Error(), "still have their old account: shop.example.com.") {
		t.Errorf("relabel during an import = %v", err)
	}
	if want := []string{"a.example.com", "z.example.com"}; !reflect.DeepEqual(stamped, want) {
		t.Errorf("stamped %v, want %v", stamped, want)
	}
	// Another failure stops it there, and what the imports kept is still named.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER stop BEFORE UPDATE OF account ON routes WHEN OLD.host = 'z.example.com' BEGIN SELECT RAISE(ABORT, 'disk trouble'); END`); err != nil {
		t.Fatal(err)
	}
	err = relabelRoutes(reg, routes, "demo", "bbw", func(string) {})
	if err == nil || !strings.Contains(err.Error(), "still have their old account: shop.example.com.") || !strings.Contains(err.Error(), "stamp z.example.com: ") {
		t.Errorf("an import and another failure = %v, want both", err)
	}
	for host, want := range map[string]string{"a.example.com": "bbw", "z.example.com": "bbw", "shop.example.com": "cac", "other.example.com": "cac"} {
		if rt, err := reg.Get(host); err != nil || rt == nil || rt.Account != want {
			t.Errorf("%s = %+v %v, want account %s", host, rt, err, want)
		}
	}
}
