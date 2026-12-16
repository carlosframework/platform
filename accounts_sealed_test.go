package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretseal"
)

// sealerFor seals test secrets as v2 envelopes bound to acct/app.
func sealerFor(t *testing.T, acct, app string) func(plain string) appconfig.Var {
	t.Helper()
	_, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := appconfig.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	return func(plain string) appconfig.Var {
		t.Helper()
		env, err := appconfig.SealBound(pub, appconfig.Binding{Account: acct, App: app}, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		return appconfig.Var{Kind: "secret", Envelope: env}
	}
}

// sealedWorld is a store holding app demo under ops: a default bundle with
// a plain var and a v2 secret sealed to ops/demo, an environment and an
// instance layer each holding a v2 secret of their own.
func sealedWorld(t *testing.T, store release.Store) {
	t.Helper()
	ctx := context.Background()
	seal := sealerFor(t, release.OpsAccount, "demo")
	if err := appconfig.SetEnv(ctx, store, release.OpsAccount, "demo", map[string]string{"PLAIN": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetSecret(ctx, store, release.OpsAccount, "demo", map[string]appconfig.Var{"STRIPE_KEY": seal("sk-live")}); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SaveEnvironment(ctx, store, release.OpsAccount, "demo", "staging",
		map[string]appconfig.Var{"SMTP_PASS": seal("smtp")}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := appconfig.ApplyInstance(ctx, store, release.OpsAccount, "demo", "a.demo.example.com",
		map[string]appconfig.Var{"NODE_TOKEN": seal("node")}, nil); err != nil {
		t.Fatal(err)
	}
}

func migratePlanTo(t *testing.T, store release.Store, app, to string) ([]copyOp, string) {
	t.Helper()
	plan, src, _ := migrationPlan(context.Background(), store, app, release.OpsAccount, to, release.AppPrefix(to, app))
	return plan, src
}

// TestMigrateRefusesBoundSecretsBeforeAnyWrite (H3-M3 rounds 2 and 3): a
// v2 secret is sealed to its account and app, so a byte copy under another
// account opens nowhere. The preflight names every such secret, by bundle,
// with the command that removes it from that bundle (none exists for an
// instance's layer, and the refusal says so), before anything is written.
func TestMigrateRefusesBoundSecretsBeforeAnyWrite(t *testing.T) {
	ctx := context.Background()
	inner := release.NewDirStore(t.TempDir())
	sealedWorld(t, inner)
	// A CSB3 secret carries its binding as CSB2 does (spec decision 12), so
	// the preflight refuses it too, beside STRIPE_KEY.
	kem, err := secretseal.NewPrivateKey(bytes.Repeat([]byte{0x22}, secretseal.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	pq, err := secretseal.Seal(kem.PublicKey(), secretseal.Binding{Account: release.OpsAccount, App: "demo"}, []byte("pq"))
	if err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetSecret(ctx, inner, release.OpsAccount, "demo", map[string]appconfig.Var{"PQ_TOKEN": {Kind: "secret", Envelope: pq}}); err != nil {
		t.Fatal(err)
	}
	if _, err := inner.Put(ctx, "apps/"+release.OpsAccount+"/demo/channels/stable.json", []byte(`{"v":1}`), ""); err != nil {
		t.Fatal(err)
	}
	store := &orderStore{Store: inner}
	plan, src := migratePlanTo(t, store, "demo", "cac")
	snap, err := snapshotConfig(ctx, store, "demo", src, "cac", plan, nil)
	if err == nil || snap != nil {
		t.Fatal("a plan carrying bound secrets passed the preflight")
	}
	for _, want := range []string{
		"demo holds secrets that open only for the account and app they",
		"copies under cac would not open there",
		"Nothing was copied",
		"default config (PQ_TOKEN STRIPE_KEY): carlos secrets unset --account bab --app demo PQ_TOKEN STRIPE_KEY",
		"environment staging (SMTP_PASS): carlos secrets unset --account bab --app demo --environment staging SMTP_PASS",
		"instance a.demo.example.com (NODE_TOKEN): no carlos command sets or removes an instance's own secrets, so an operator must remove them by hand from apps/bab/demo/instances-config/a.demo.example.com.json and restore them under cac after the migration",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if len(store.puts) != 0 {
		t.Fatalf("puts = %v, want none", store.puts)
	}

	// Without bound secrets the plan passes: plain vars, and a v1 envelope
	// (which opens under any account) travel as before.
	if _, err := appconfig.Unset(ctx, inner, release.OpsAccount, "demo", []string{"PQ_TOKEN", "STRIPE_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{appconfig.EnvironmentKey(release.OpsAccount, "demo", "staging"), appconfig.InstanceConfigKey(release.OpsAccount, "demo", "a.demo.example.com")} {
		if err := inner.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	plan, src = migratePlanTo(t, store, "demo", "cac")
	if _, err := snapshotConfig(ctx, store, "demo", src, "cac", plan, nil); err != nil {
		t.Fatalf("a plan without bound secrets = %v, want it to pass", err)
	}
}

// TestMigrateRefusesAnInstanceOnlyBoundSecret: an app whose only config is
// one instance's layer, holding a v2 secret, is refused too.
func TestMigrateRefusesAnInstanceOnlyBoundSecret(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	seal := sealerFor(t, release.OpsAccount, "solo")
	if _, _, err := appconfig.ApplyInstance(ctx, store, release.OpsAccount, "solo", "b.solo.example.com",
		map[string]appconfig.Var{"ONLY_HERE": seal("x")}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Get(ctx, appconfig.Key(release.OpsAccount, "solo")); err == nil {
		t.Fatal("fixture: the app has a default bundle")
	}
	plan, src := migratePlanTo(t, store, "solo", "cac")
	_, err := snapshotConfig(ctx, store, "solo", src, "cac", plan, nil)
	if err == nil || !strings.Contains(err.Error(), "instance b.solo.example.com (ONLY_HERE): no carlos command sets or removes") {
		t.Fatalf("instance-only bound secret = %v, want a refusal naming it", err)
	}
}

// putManifest writes a config bundle's bytes at key as they are, the way
// a legacy, account-less bundle sits in the bucket.
func putManifest(t *testing.T, store release.Store, key string, vars map[string]appconfig.Var) {
	t.Helper()
	body, err := json.Marshal(appconfig.Manifest{Schema: 1, App: "demo", Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

// TestMigrateLegacyRecoveryNamesTheObject (H3-M3 round 3 fixes, Astra P2):
// a bound secret in a legacy, account-less bundle (apps/<app>/…) is named
// by its object, with the plain statement that carlos secrets unset cannot
// edit it: that command edits apps/<account>/<app>/ only. Both ways a plan
// takes legacy objects: --from legacy, and the default plan's legacy-only
// bundles beside the qualified ones.
func TestMigrateLegacyRecoveryNamesTheObject(t *testing.T) {
	ctx := context.Background()
	seal := sealerFor(t, release.OpsAccount, "demo")
	legacyLine := func(label, names, key string) string {
		return label + " (" + names + "): " + key + " is a legacy key, which carlos secrets unset cannot edit, so an operator must remove them by hand from it"
	}

	t.Run("from legacy", func(t *testing.T) {
		store := release.NewDirStore(t.TempDir())
		putManifest(t, store, "apps/demo/config.json", map[string]appconfig.Var{"OLD_KEY": seal("x")})
		plan, src, _ := migrationPlan(ctx, store, "demo", release.LegacySource, "cac", release.AppPrefix("cac", "demo"))
		_, err := snapshotConfig(ctx, store, "demo", src, "cac", plan, nil)
		if err == nil || !strings.Contains(err.Error(), legacyLine("default config", "OLD_KEY", "apps/demo/config.json")) {
			t.Fatalf("refusal = %v, want the legacy object named", err)
		}
		if strings.Contains(err.Error(), "--account") {
			t.Fatalf("refusal %q offers a qualified unset for a legacy object", err)
		}
	})

	t.Run("default plan, legacy-only bundle", func(t *testing.T) {
		store := release.NewDirStore(t.TempDir())
		if err := appconfig.SetSecret(ctx, store, release.OpsAccount, "demo", map[string]appconfig.Var{"STRIPE_KEY": seal("y")}); err != nil {
			t.Fatal(err)
		}
		putManifest(t, store, "apps/demo/environments/staging.json", map[string]appconfig.Var{"SMTP_PASS": seal("z")})
		plan, src, _ := migrationPlan(ctx, store, "demo", "", "cac", release.AppPrefix("cac", "demo"))
		_, err := snapshotConfig(ctx, store, "demo", src, "cac", plan, nil)
		if err == nil {
			t.Fatal("a mixed plan carrying bound secrets passed the preflight")
		}
		for _, want := range []string{
			"default config (STRIPE_KEY): carlos secrets unset --account bab --app demo STRIPE_KEY",
			legacyLine("environment staging", "SMTP_PASS", "apps/demo/environments/staging.json"),
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not say %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "--environment staging") {
			t.Errorf("refusal %q offers a qualified unset for the legacy environment", err)
		}
	})
}

// failingStore fails every read of one key after the first, and serves the
// rest as they are.
type failingStore struct {
	release.Store
	key   string
	reads int
}

func (s *failingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.reads++
		if s.reads > 1 {
			return nil, "", errors.New("store: connection reset")
		}
	}
	return s.Store.Get(ctx, key)
}

// TestMigrateReportSeparatesUncheckedFromChanged (H3-M3 round 3 fixes,
// Astra P2): after the copy, a bundle that is gone is reported as changed,
// one whose read fails is reported as not checked, with advice to compare
// it by hand and not to redo changes that may never have happened, and an
// unchanged one is not reported at all.
func TestMigrateReportSeparatesUncheckedFromChanged(t *testing.T) {
	ctx := context.Background()
	inner := release.NewDirStore(t.TempDir())
	if err := appconfig.SetEnv(ctx, inner, release.OpsAccount, "demo", map[string]string{"PLAIN": "1"}); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"gone", "same"} {
		if err := appconfig.SaveEnvironment(ctx, inner, release.OpsAccount, "demo", env, map[string]appconfig.Var{"PLAIN": {Kind: "env", Value: "1"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	unreadable := appconfig.Key(release.OpsAccount, "demo")
	gone := appconfig.EnvironmentKey(release.OpsAccount, "demo", "gone")
	store := &failingStore{Store: inner, key: unreadable}
	plan, src := migratePlanTo(t, store, "demo", "cac")
	snap, err := snapshotConfig(ctx, store, "demo", src, "cac", plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := inner.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	changed, unchecked := configChangedSince(ctx, store, snap)
	if len(changed) != 1 || changed[0] != gone || len(unchecked) != 1 || changed[0] == unreadable || unchecked[0] != unreadable {
		t.Fatalf("changed %v, unchecked %v; want [%s] and [%s]", changed, unchecked, gone, unreadable)
	}
	var out bytes.Buffer
	reportConfigChanged(ctx, &out, store, snap, "cac")
	report := out.String()
	changedPart, uncheckedPart, ok := strings.Cut(report, "COULD NOT CHECK:")
	if !ok || !strings.Contains(changedPart, "CHANGED DURING THE MIGRATION:\n  "+gone+"\n") || strings.Contains(changedPart, unreadable) {
		t.Fatalf("report = %q", report)
	}
	if !strings.Contains(uncheckedPart, "  "+unreadable+"\n") ||
		!strings.Contains(uncheckedPart, "whether they changed during the\nmigration is unknown. Compare each with its copy under cac by hand.") {
		t.Fatalf("report = %q", report)
	}
	if strings.Contains(report, "same.json") {
		t.Fatalf("an unchanged bundle was reported: %q", report)
	}
}

// turningStore turns one object into other bytes right after its first
// read: a console or CLI write landing between the migration's preflight
// and its copy. It counts every read of that key.
type turningStore struct {
	release.Store
	key   string
	after []byte
	reads int
}

func (s *turningStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	if key == s.key {
		s.reads++
		if s.reads == 1 {
			if _, perr := s.Store.Put(ctx, key, s.after, etag); perr != nil {
				return nil, "", perr
			}
		}
	}
	return body, etag, err
}

// TestMigrateCopiesTheValidatedConfigBytes (H3-M3 round 3, Astra P1): a
// bundle that is plain when the preflight reads it and gains a v2 secret
// before the copy reaches it is copied as validated, never as the newer
// bytes, and the source is read once. The verb reports the bundle as
// changed during the migration. Default, environment and instance-only.
func TestMigrateCopiesTheValidatedConfigBytes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		write func(ctx context.Context, s release.Store) error
	}{
		{"default", appconfig.Key(release.OpsAccount, "demo"), func(ctx context.Context, s release.Store) error {
			return appconfig.SetEnv(ctx, s, release.OpsAccount, "demo", map[string]string{"PLAIN": "1"})
		}},
		{"environment", appconfig.EnvironmentKey(release.OpsAccount, "demo", "staging"), func(ctx context.Context, s release.Store) error {
			return appconfig.SaveEnvironment(ctx, s, release.OpsAccount, "demo", "staging", map[string]appconfig.Var{"PLAIN": {Kind: "env", Value: "1"}}, nil)
		}},
		{"instance-only", appconfig.InstanceConfigKey(release.OpsAccount, "demo", "a.demo.example.com"), func(ctx context.Context, s release.Store) error {
			_, _, err := appconfig.ApplyInstance(ctx, s, release.OpsAccount, "demo", "a.demo.example.com", map[string]appconfig.Var{"PLAIN": {Kind: "env", Value: "1"}}, nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			inner := release.NewDirStore(t.TempDir())
			if err := tc.write(ctx, inner); err != nil {
				t.Fatal(err)
			}
			validated, _, err := inner.Get(ctx, tc.key)
			if err != nil {
				t.Fatal(err)
			}
			// The newer bytes: the same bundle with a v2 secret added.
			var m appconfig.Manifest
			if err := json.Unmarshal(validated, &m); err != nil {
				t.Fatal(err)
			}
			m.Vars["LATE_SECRET"] = sealerFor(t, release.OpsAccount, "demo")("late")
			newer, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			store := &turningStore{Store: inner, key: tc.key, after: newer}
			plan, src := migratePlanTo(t, store, "demo", "cac")
			snap, err := snapshotConfig(ctx, store, "demo", src, "cac", plan, nil)
			if err != nil {
				t.Fatalf("preflight of a plain bundle = %v", err)
			}
			if _, err := copyMigrationPlan(ctx, store, plan, snap, src, pointerRebinder("demo", src, "cac")); err != nil {
				t.Fatal(err)
			}
			dst := "apps/cac/demo/" + strings.TrimPrefix(tc.key, release.AppPrefix(release.OpsAccount, "demo"))
			got, _, err := inner.Get(ctx, dst)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, validated) {
				t.Fatalf("the copy at %s is not the validated bytes:\n got %s\nwant %s", dst, got, validated)
			}
			if store.reads != 1 {
				t.Fatalf("the source bundle was read %d times by preflight and copy, want once", store.reads)
			}
			if changed, unchecked := configChangedSince(ctx, store, snap); len(changed) != 1 || changed[0] != tc.key || len(unchecked) != 0 {
				t.Fatalf("changed during the migration = %v (unchecked %v), want [%s]", changed, unchecked, tc.key)
			}
			var out bytes.Buffer
			reportConfigChanged(ctx, &out, store, snap, "cac")
			if !strings.Contains(out.String(), tc.key) || !strings.Contains(out.String(), "Make those changes again under cac.") {
				t.Fatalf("report = %q", out.String())
			}
			// A migration started now would see the bound secret and refuse.
			plan, src = migratePlanTo(t, inner, "demo", "cac")
			if _, err := snapshotConfig(ctx, inner, "demo", src, "cac", plan, nil); err == nil || !strings.Contains(err.Error(), "LATE_SECRET") {
				t.Fatalf("a fresh preflight over the newer bytes = %v, want a refusal", err)
			}
		})
	}
}

// TestMigrateCommandWithBoundSecretsChangesNothing (H3-M3 round 2, Astra
// P1): the built carlos, asked to move an app whose config holds a v2 secret,
// refuses (dry run and real run alike) and leaves every object in the
// bucket, source and destination, byte for byte as it was, and the route's
// account column unstamped.
func TestMigrateCommandWithBoundSecretsChangesNothing(t *testing.T) {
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
	sealedWorld(t, store)
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "demo.example.com", Kind: "instance",
		App: "demo", Status: "ready", Addr: "127.0.0.1:9000"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()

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

	before := bucketBytes(t, storeDir)
	for _, dry := range []bool{true, false} {
		args := []string{"accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid}
		if dry {
			args = append(args, "-dry-run")
		}
		out, err = run(args...)
		if err == nil || !strings.Contains(out, "demo holds secrets that open only for the account and app they") ||
			!strings.Contains(out, "Nothing was copied") {
			t.Fatalf("migrate (dry run %v) of an app with bound secrets: %v\n%s", dry, err, out)
		}
		if after := bucketBytes(t, storeDir); !maps.EqualFunc(before, after, bytes.Equal) {
			t.Fatalf("migrate (dry run %v) changed the bucket:\nbefore %v\nafter  %v", dry, slicesOfKeys(before), slicesOfKeys(after))
		}
	}
	reg, err = registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rt, err := reg.Get("demo.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rt == nil || rt.Account == sqid {
		t.Fatalf("the route was stamped %s despite the refusal", sqid)
	}
}

// bucketBytes is every object under a DirStore root, keyed by its path.
func bucketBytes(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func slicesOfKeys(m map[string][]byte) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
