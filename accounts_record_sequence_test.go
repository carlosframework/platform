package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestPlan9B8MigrationCannotReplaySequencedRecord(t *testing.T) {
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	ctx := context.Background()
	for _, family := range []string{"instances", "sidecars"} {
		t.Run(family, func(t *testing.T) {
			store := release.NewDirStore(t.TempDir())
			key := "apps/bab/app/" + family + "/record.json"
			legacy := []byte("{\"schema\": 1}\n")
			if _, err := putMigrationObject(ctx, store, key, legacy); err != nil {
				t.Fatal(err)
			}
			raw, _, err := store.Get(ctx, key)
			if err != nil || !bytes.Equal(raw, legacy) {
				t.Fatalf("legacy bytes: %s %v", raw, err)
			}
			key = "apps/bab/app/" + family + "/new.json"
			if _, err := putMigrationObject(ctx, store, key, []byte(`{"record_seq":9}`)); !errors.Is(err, provision.ErrRecordSequence) {
				t.Fatalf("replayed sequence: %v", err)
			}
			if _, _, err := store.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("replay wrote: %v", err)
			}
		})
	}
}

func TestPlan9B8MigrationPreflightRefusesBeforeAnyCopy(t *testing.T) {
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	source := "apps/bab/app/instances/source.json"
	dest := "apps/cac/app/instances/source.json"
	for _, body := range []string{`{"record_seq":0}`, `{"record_seq":9}`} {
		if err := store.Delete(ctx, source); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Put(ctx, source, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
		plan := []copyOp{{from: "apps/bab/app/channel.json", to: "apps/cac/app/channel.json"}, {from: source, to: dest}}
		if err := validateMigrationRecords(ctx, store, plan); !errors.Is(err, provision.ErrRecordSequence) {
			t.Fatalf("preflight: %v", err)
		}
		keys, err := store.List(ctx, "apps/cac/")
		if err != nil || len(keys) != 0 {
			t.Fatalf("preflight wrote: %v %v", keys, err)
		}
	}
}

// Claim mode refuses a present record_seq; legacy bodies without one
// still pass preflight and are copied byte for byte.
func TestPlan9M1MigrationToleratesBodiesMainCopied(t *testing.T) {
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	ctx := context.Background()
	for name, body := range map[string]string{
		"malformed": `{"schema": 1`,
		"array":     `[1,2]`,
		"empty":     ``,
		"duplicate": `{"a":1,"a":2}`,
		"text":      "not json\n",
		"open-seq":  `{"record_seq":1`,
	} {
		t.Run(name, func(t *testing.T) {
			store := release.NewDirStore(t.TempDir())
			source := "apps/bab/app/instances/source.json"
			dest := "apps/cac/app/instances/source.json"
			if _, err := store.Put(ctx, source, []byte(body), ""); err != nil {
				t.Fatal(err)
			}
			if err := validateMigrationRecords(ctx, store, []copyOp{{from: source, to: dest}}); err != nil {
				t.Fatalf("preflight refused a body main copied: %v", err)
			}
			if _, err := putMigrationObject(ctx, store, dest, []byte(body)); err != nil {
				t.Fatalf("copy: %v", err)
			}
			raw, _, err := store.Get(ctx, dest)
			if err != nil || !bytes.Equal(raw, []byte(body)) {
				t.Fatalf("bytes changed: %q %v", raw, err)
			}
		})
	}
	for name, body := range map[string]string{
		"duplicate-seq": `{"record_seq":1,"record_seq":2}`,
		"case-seq":      `{"Record_Seq":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			store := release.NewDirStore(t.TempDir())
			dest := "apps/cac/app/instances/source.json"
			if _, err := putMigrationObject(ctx, store, dest, []byte(body)); !errors.Is(err, provision.ErrRecordSequence) {
				t.Fatalf("sequence-bearing body: %v", err)
			}
		})
	}
}

// The hostname history at carlos accounts migrate (nearest-region
// never-reuse plan, Task 10; spec §2; Paul's ruling on #404): the verb never
// creates a data-kind record, in any mode, and refuses a plan that would
// before writing anything (S6); an identical destination is already
// copied; static sites, services and other objects copy as before; and a
// carlos below the history's floor refuses before any write.

func migrateRecordBody(host, kind string, incarnation bool) []byte {
	b := `{"schema":1,"host":"` + host + `","slug":"x","app":"app","account":"cac","channel":"stable","created_at":"2026-10-26T09:00:00Z"`
	if kind != "" {
		b += `,"kind":"` + kind + `"`
	}
	if incarnation {
		b += `,"incarnation":1`
	}
	return []byte(b + "}")
}

func setHistory(t *testing.T, store release.Store, mode string) {
	t.Helper()
	_, etag, err := provision.ReadHostsState(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.WriteHostsState(context.Background(), store, provision.HostsState{Mode: mode}, etag); err != nil {
		t.Fatal(err)
	}
}

const sidecarBody = `{"schema":1,"name":"bot","host":"bot.app.cac.sidecar.internal","app":"app","account":"cac","channel":"stable"}`

// TestMigrateNeverCreatesDataRecords: with no history and in every mode, an
// instance record (with or without an incarnation) or a sidecar is not
// created at an absent destination, and nothing is written.
func TestMigrateNeverCreatesDataRecords(t *testing.T) {
	for _, mode := range []string{"", provision.HostsModeIncomplete, provision.HostsModeActive, provision.HostsModeInvalidated} {
		inner := release.NewDirStore(t.TempDir())
		if mode != "" {
			setHistory(t, inner, mode)
		}
		store := &orderStore{Store: inner}
		for _, incarnation := range []bool{false, true} {
			key := provision.RecordKey("cac", "app", "shop.example.com")
			_, err := copyMigrationRecord(context.Background(), store, key, migrateRecordBody("shop.example.com", "", incarnation))
			if err == nil || err.Error() != "shop.example.com: not migrated. carlos accounts migrate doesn't move an instance that holds data." {
				t.Fatalf("mode %q: an instance record = %v, want S6", mode, err)
			}
		}
		if _, err := copyMigrationRecord(context.Background(), store, provision.SidecarRecordKey("cac", "app", "bot"), []byte(sidecarBody)); err == nil ||
			!strings.HasPrefix(err.Error(), "bot.app.cac.sidecar.internal: not migrated.") {
			t.Fatalf("mode %q: a sidecar record = %v, want S6", mode, err)
		}
		if len(store.puts) != 0 {
			t.Fatalf("mode %q: puts = %v, want none", mode, store.puts)
		}
	}
}

func TestMigrateIdenticalDestinationPasses(t *testing.T) {
	inner := release.NewDirStore(t.TempDir())
	key := provision.RecordKey("cac", "app", "shop.example.com")
	body := migrateRecordBody("shop.example.com", "", false)
	if _, err := inner.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
	store := &orderStore{Store: inner}
	if copied, err := copyMigrationRecord(context.Background(), store, key, body); err != nil || copied {
		t.Fatalf("an identical present destination = %v %v, want already copied", copied, err)
	}
	if _, err := copyMigrationRecord(context.Background(), store, key, migrateRecordBody("shop.example.com", "", true)); err == nil || !strings.Contains(err.Error(), "already exists with different content") {
		t.Fatalf("a different present destination = %v, want the verb's refusal", err)
	}
	if len(store.puts) != 0 {
		t.Fatalf("puts = %v, want none", store.puts)
	}
}

// TestMigrateUnrelatedObjectsPass: a channel pointer, a static record and
// a service record copy, with no mark.
func TestMigrateUnrelatedObjectsPass(t *testing.T) {
	store := &orderStore{Store: release.NewDirStore(t.TempDir())}
	setHistory(t, store.Store, provision.HostsModeActive)
	for key, body := range map[string][]byte{
		"apps/cac/app/channel.json":                           []byte(`{"v":1}`),
		provision.RecordKey("cac", "app", "site.example.com"): migrateRecordBody("site.example.com", "static", false),
		provision.RecordKey("cac", "app", "svc.example.com"):  migrateRecordBody("svc.example.com", "service", false),
	} {
		store.puts = nil
		if copied, err := copyMigrationRecord(context.Background(), store, key, body); err != nil || !copied {
			t.Fatalf("%s = %v %v, want it copied", key, copied, err)
		}
		if len(store.puts) != 1 || store.puts[0] != key {
			t.Fatalf("%s put %v, want the object alone", key, store.puts)
		}
	}
}

// TestMigratePlanWithDataRefusesBeforeWriting: the verb's plan for an app
// with a static site and an instance that holds data refuses (S6) before
// anything is copied, the static record and the pointer included.
func TestMigratePlanWithDataRefusesBeforeWriting(t *testing.T) {
	inner := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	for key, body := range map[string][]byte{
		"apps/cac/shop/channels/stable.json":                   []byte(`{"v":1}`),
		provision.RecordKey("cac", "shop", "site.example.com"): migrateRecordBody("site.example.com", "static", false),
		provision.RecordKey("cac", "shop", "shop.example.com"): migrateRecordBody("shop.example.com", "", false),
	} {
		if _, err := inner.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	store := &orderStore{Store: inner}
	plan, _, _ := migrationPlan(ctx, store, "shop", "cac", "bab", release.AppPrefix("bab", "shop"))
	if len(plan) < 3 {
		t.Fatalf("plan = %+v, want the three objects", plan)
	}
	err := refuseDataRecords(ctx, store, plan)
	if err == nil || err.Error() != "shop.example.com: not migrated. carlos accounts migrate doesn't move an instance that holds data." {
		t.Fatalf("plan with an instance = %v, want S6", err)
	}
	if len(store.puts) != 0 {
		t.Fatalf("puts = %v, want none", store.puts)
	}
	// Without the instance the plan passes.
	if err := inner.Delete(ctx, provision.RecordKey("cac", "shop", "shop.example.com")); err != nil {
		t.Fatal(err)
	}
	plan, _, _ = migrationPlan(ctx, store, "shop", "cac", "bab", release.AppPrefix("bab", "shop"))
	if err := refuseDataRecords(ctx, store, plan); err != nil {
		t.Fatalf("plan with a static site alone = %v, want it to pass", err)
	}
}

// TestMigrateFloorPrecedesTheRegistry: below the floor the verb refuses
// before it opens (and so migrates) the registry.
func TestMigrateFloorPrecedesTheRegistry(t *testing.T) {
	bin := buildCarlos(t)
	dir := t.TempDir()
	bucket := filepath.Join(dir, "bucket")
	if _, err := provision.WriteHostsFloor(context.Background(), release.NewDirStore(bucket), provision.HostsFloor{Version: "v999.0.0", Commit: "x"}, ""); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(dir, "registry.db")
	out, err := runCarlosEnv(t, bin, []string{"accounts", "migrate", "-registry", reg, "-app", "shop", "-to", "cac"}, "CARLOS_DEPLOYMENT_DIR="+bucket)
	if err == nil || !strings.Contains(out, "this carlos is older than the hostname history's floor, v999.0.0. update carlos, then run it again.") {
		t.Fatalf("migrate below the floor: %v\n%s", err, out)
	}
	if _, err := os.Stat(reg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the registry was created before the refusal: %v", err)
	}
}

// TestMigrateCommandRefusesDataBeforeCopying (Astra branch r2, P2 2): the
// built carlos, with a real destination account and a mixed plan (release
// objects, a channel pointer, a static record and an instance that holds
// data), refuses with S6 and copies nothing. With the instance's identical
// copy already at the destination, the same command migrates the rest.
func TestMigrateCommandRefusesDataBeforeCopying(t *testing.T) {
	tmp := t.TempDir()
	carlosBin := sharedCarlos(t)
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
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
	m := release.Manifest{Schema: 1, App: "demo", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "demo"}}}
	if err := release.Ship(ctx, store, release.OpsAccount, m, map[string][]byte{"linux-amd64": []byte("v1 bytes")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "demo", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	dataKey := provision.RecordKey(release.OpsAccount, "demo", "shop.example.com")
	dataBody := []byte(`{"schema":1,"host":"shop.example.com","slug":"shop","app":"demo","account":"` + release.OpsAccount + `","channel":"stable","created_at":"2026-10-26T09:00:00Z"}`)
	for key, body := range map[string][]byte{
		dataKey: dataBody,
		provision.RecordKey(release.OpsAccount, "demo", "site.example.com"): []byte(`{"schema":1,"host":"site.example.com","slug":"site","app":"demo","account":"` + release.OpsAccount + `","channel":"stable","kind":"static","created_at":"2026-10-26T09:00:00Z"}`),
	} {
		if _, err := store.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	env := carlosTestEnv(t, "CARLOS_DEPLOYMENT_DIR="+storeDir, "CARLOS_RELEASE_PUBKEY="+pubB64,
		"CARLOS_RELEASE_KEY="+seed, "HOME="+tmp, "CARLOS_CONSOLE=", "CARLOS_DESTINATION=")
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		cmd.Dir = tmp
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run("accounts", "create", "-registry", regPath, "-name", "kass", "-owner", "paul@keymail.dev")
	if err != nil {
		t.Fatalf("accounts create: %v\n%s", err, out)
	}
	sqid := regexp.MustCompile(`(?m)^\s*sqid:\s*(\S+)`).FindStringSubmatch(out)[1]
	dst := release.AppPrefix(sqid, "demo")
	for _, dry := range []bool{true, false} {
		args := []string{"accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid}
		if dry {
			args = append(args, "-dry-run")
		}
		out, err = run(args...)
		if err == nil || !strings.Contains(out, "shop.example.com: not migrated. carlos accounts migrate doesn't move an instance that holds data.") {
			t.Fatalf("migrate (dry run %v) of an app with data: %v\n%s", dry, err, out)
		}
		if keys, err := store.List(ctx, dst); err != nil || len(keys) != 0 {
			t.Fatalf("destination after the refusal = %v %v, want nothing copied", keys, err)
		}
	}
	// The instance's identical copy is already there: the rest migrates and
	// the instance is left as it is.
	destData := provision.RecordKey(sqid, "demo", "shop.example.com")
	if _, err := store.Put(ctx, destData, dataBody, ""); err != nil {
		t.Fatal(err)
	}
	if out, err := run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid); err != nil {
		t.Fatalf("migrate with the instance already copied: %v\n%s", err, out)
	}
	if _, _, err := store.Get(ctx, provision.RecordKey(sqid, "demo", "site.example.com")); err != nil {
		t.Fatalf("the static record was not migrated: %v", err)
	}
	if got, _, err := store.Get(ctx, destData); err != nil || string(got) != string(dataBody) {
		t.Fatalf("the instance record changed: %s %v", got, err)
	}
}

type orderStore struct {
	release.Store
	puts []string
}

func (s *orderStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.puts = append(s.puts, key)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func TestCLIRefusesBelowFloor(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := checkMigrationFloor(ctx, store, "v0.29.0", ""); err != nil {
		t.Fatalf("no floor = %v, want allowed", err)
	}
	if _, err := provision.WriteHostsFloor(ctx, store, provision.HostsFloor{Version: "v0.30.0", Commit: "abc123"}, ""); err != nil {
		t.Fatal(err)
	}
	want := "this carlos is older than the hostname history's floor, v0.30.0. update carlos, then run it again."
	for _, build := range []struct{ version, commit string }{{"v0.29.0", ""}, {"dev", ""}, {"0123abc", "def456"}} {
		if err := checkMigrationFloor(ctx, store, build.version, build.commit); err == nil || err.Error() != want {
			t.Errorf("%+v below the floor = %v, want B10", build, err)
		}
	}
	for _, build := range []struct{ version, commit string }{{"v0.30.0", ""}, {"v0.31.2", ""}, {"dev", "abc123"}} {
		if err := checkMigrationFloor(ctx, store, build.version, build.commit); err != nil {
			t.Errorf("%+v at or above the floor = %v, want allowed", build, err)
		}
	}
}

// TestCLIBareCommitFloorSaysRaiseIt (hosts-floor-names-a-release design):
// a floor that names a commit and no release still refuses every build but
// its own commit, since a binary cannot tell whether it contains a commit,
// and the refusal says how to give the floor a release instead of telling
// a release that may well be newer to update.
func TestCLIBareCommitFloorSaysRaiseIt(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	commit := "50c0cb14b429993b89bcb71dbf51a645580cc4aa"
	if _, err := provision.WriteHostsFloor(ctx, store, provision.HostsFloor{Version: "50c0cb14", Commit: commit}, ""); err != nil {
		t.Fatal(err)
	}
	want := "the hostname history's floor, 50c0cb14, names a commit and not a release, so this carlos can't tell whether it is at or above it. " +
		"give the floor a release with console hosts-used raise-floor, then run this again."
	for _, build := range []struct{ version, commit string }{
		{"v0.34.3", "e047662751aaaedbad638d1ab9279d32f5860914"}, {"v0.1.0", ""}, {"dev", ""}, {"0123abc", "0123abcdef"},
	} {
		if err := checkMigrationFloor(ctx, store, build.version, build.commit); err == nil || err.Error() != want {
			t.Errorf("%+v against a bare-commit floor = %v, want %q", build, err, want)
		}
	}
	if err := checkMigrationFloor(ctx, store, "50c0cb14", commit); err != nil {
		t.Errorf("the floor's own commit = %v, want allowed", err)
	}
}
