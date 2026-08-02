package appconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func testRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return reg
}

func TestSyncWritesFileAndRestartsOnChange(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()

	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pubKey, err := ParsePublicKey(pub, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	envelope, err := Seal(pubKey, []byte("shh"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := SetSecret(ctx, s, "bab", "keymail", map[string]string{"SES_SECRET": envelope}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "keymail.example.com", Kind: "instance", App: "keymail", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	var restarted []string
	restart := func(host string) error { restarted = append(restarted, host); return nil }
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(envDir, "keymail.example.com.env"))
	if err != nil {
		t.Fatalf("read rendered env: %v", err)
	}
	want := "LOG_LEVEL=debug\nSES_SECRET=shh\n"
	if string(got) != want {
		t.Fatalf("rendered env = %q, want %q", got, want)
	}
	if len(restarted) != 1 || restarted[0] != "keymail.example.com" {
		t.Fatalf("restarted = %v, want exactly [keymail.example.com]", restarted)
	}

	// A second pass with nothing changed must not write or restart again.
	restarted = nil
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync (second pass): %v", err)
	}
	if len(restarted) != 0 {
		t.Fatalf("second pass restarted %v, want none", restarted)
	}
}

func TestSyncSkipsRoutesWithNoConfigEverSet(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "bare.example.com", Kind: "instance", App: "bareapp", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var restarted []string
	restart := func(host string) error { restarted = append(restarted, host); return nil }
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(envDir, "bare.example.com.env")); !os.IsNotExist(err) {
		t.Fatalf("expected no env file for a route with no config ever set, stat err = %v", err)
	}
	if len(restarted) != 0 {
		t.Fatalf("restarted = %v, want none", restarted)
	}
}

func TestSyncLeavesHandStagedFileAloneWhenNoManifestExists(t *testing.T) {
	// The migration case: an app whose env file is still hand-staged on the
	// host, with nothing in the bucket for it yet. Turning this feature on
	// (setting CARLOS_SECRETS_KEY) must not truncate that file — "no
	// manifest object at all" is a no-op, not "converge to empty".
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "legacy.example.com", Kind: "instance", App: "legacyapp", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	path := filepath.Join(envDir, "legacy.example.com.env")
	staged := "DATABASE_URL=postgres://staged\nAPI_TOKEN=hand-written\n"
	if err := os.WriteFile(path, []byte(staged), 0o600); err != nil {
		t.Fatalf("stage env file: %v", err)
	}

	var restarted []string
	if err := Sync(ctx, reg, s, privKey, envDir, func(h string) error {
		restarted = append(restarted, h)
		return nil
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read staged env: %v", err)
	}
	if string(got) != staged {
		t.Fatalf("hand-staged env file = %q, want it untouched (%q)", got, staged)
	}
	if len(restarted) != 0 {
		t.Fatalf("restarted = %v, want none", restarted)
	}
}

func TestSyncConvergesToEmptyAfterEveryVarIsUnset(t *testing.T) {
	// The mirror of the case above: the manifest object DOES exist, it just
	// has no vars left. That is a real, operator-intended state and must
	// converge — the file is emptied and the unit restarted.
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "keymail.example.com", Kind: "instance", App: "keymail", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var restarted []string
	restart := func(h string) error { restarted = append(restarted, h); return nil }
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	path := filepath.Join(envDir, "keymail.example.com.env")
	if got, err := os.ReadFile(path); err != nil || string(got) != "LOG_LEVEL=debug\n" {
		t.Fatalf("after set: env = %q, err = %v; want LOG_LEVEL=debug", got, err)
	}

	if err := Unset(ctx, s, "bab", "keymail", []string{"LOG_LEVEL"}); err != nil {
		t.Fatalf("Unset: %v", err)
	}
	restarted = nil
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync (after unset): %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read env after unset: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("after full unset: env = %q, want empty", got)
	}
	if len(restarted) != 1 || restarted[0] != "keymail.example.com" {
		t.Fatalf("restarted = %v, want exactly [keymail.example.com]", restarted)
	}
}

func TestSyncReapsEnvFilesForHostsWithNoRoute(t *testing.T) {
	// A decommissioned route's env file may hold decrypted secrets; nothing
	// else on the box removes it. A host that still has a route row keeps
	// its file even if it has no config set at all.
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "live.example.com", Kind: "instance", App: "keymail", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// A route that exists but is not syncable (mid-provisioning) must also
	// keep its file — reaping keys off the full route list, not syncable().
	if err := reg.Upsert(registry.Route{
		Host: "pending.example.com", Kind: "instance", App: "keymail", Account: "bab", Status: "provisioning",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	files := map[string]string{
		"live.example.com.env":    "KEEP=1\n",
		"pending.example.com.env": "KEEP=2\n",
		"gone.example.com.env":    "SECRET=leftover\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(envDir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("stage %s: %v", name, err)
		}
	}

	if err := Sync(ctx, reg, s, privKey, envDir, func(string) error { return nil }); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if _, err := os.Stat(filepath.Join(envDir, "gone.example.com.env")); !os.IsNotExist(err) {
		t.Fatalf("orphaned env file survived Sync, stat err = %v", err)
	}
	for _, name := range []string{"live.example.com.env", "pending.example.com.env"} {
		got, err := os.ReadFile(filepath.Join(envDir, name))
		if err != nil {
			t.Fatalf("%s: want it kept, read err = %v", name, err)
		}
		if string(got) != files[name] {
			t.Fatalf("%s = %q, want it untouched (%q)", name, got, files[name])
		}
	}
}

func TestSyncSurvivesAMissingEnvDir(t *testing.T) {
	// A box that has never materialized anything has no env dir; the reap
	// step must not turn that into an error.
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := filepath.Join(t.TempDir(), "never-created")
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "bare.example.com", Kind: "instance", App: "bareapp", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := Sync(ctx, reg, s, privKey, envDir, func(string) error { return nil }); err != nil {
		t.Fatalf("Sync with a missing env dir: %v", err)
	}
}

func TestSyncMaterializesEveryRouteOfAMultiRouteApp(t *testing.T) {
	// One app, two simultaneous routes (e.g. a stable route and a canary
	// route are two different Hosts) — the shared config must land in
	// both routes' env files, per spec §5's per-route-host materialization.
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	for _, host := range []string{"stable.keymail.example.com", "canary.keymail.example.com"} {
		if err := reg.Upsert(registry.Route{
			Host: host, Kind: "instance", App: "keymail", Account: "bab", Status: "ready",
		}); err != nil {
			t.Fatalf("Upsert %s: %v", host, err)
		}
	}
	if err := Sync(ctx, reg, s, privKey, envDir, func(string) error { return nil }); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	for _, host := range []string{"stable.keymail.example.com", "canary.keymail.example.com"} {
		got, err := os.ReadFile(filepath.Join(envDir, host+".env"))
		if err != nil {
			t.Fatalf("%s: read rendered env: %v", host, err)
		}
		if string(got) != "LOG_LEVEL=debug\n" {
			t.Fatalf("%s: rendered env = %q, want LOG_LEVEL=debug", host, got)
		}
	}
}
