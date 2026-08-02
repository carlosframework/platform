package appconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// execKit is the shared setup: store, registry, dataDir, keypair.
func execKit(t *testing.T) (ctx context.Context, s release.Store, reg *registry.Registry, dataDir, priv, pub string) {
	t.Helper()
	s = release.NewDirStore(t.TempDir())
	ctx = context.Background()
	reg = testRegistry(t)
	dataDir = t.TempDir()
	var err error
	priv, pub, err = GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return
}

func TestSyncExecWritesConfigFileAndBouncesOnChange(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var bounced []string
	bounce := func(h string) error { bounced = append(bounced, h); return nil }
	if err := SyncExec(ctx, reg, s, pk, dd, bounce); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dd, "inst.example.com.config.env"))
	if err != nil {
		t.Fatalf("read config env: %v", err)
	}
	if string(got) != "LOG_LEVEL=debug\n" {
		t.Fatalf("config env = %q, want LOG_LEVEL=debug", got)
	}
	if fi, _ := os.Stat(filepath.Join(dd, "inst.example.com.config.env")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config env mode = %v, want 0600", fi.Mode().Perm())
	}
	if len(bounced) != 1 || bounced[0] != "inst.example.com" {
		t.Fatalf("bounced = %v, want exactly [inst.example.com]", bounced)
	}
	// Second pass, nothing changed: no bounce.
	bounced = nil
	if err := SyncExec(ctx, reg, s, pk, dd, bounce); err != nil {
		t.Fatalf("SyncExec (second): %v", err)
	}
	if len(bounced) != 0 {
		t.Fatalf("unchanged pass bounced %v, want none", bounced)
	}
}

func TestSyncExecRemovesFileWhenManifestDeleted(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := reg.Upsert(registry.Route{
		Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// A config file sync wrote earlier, whose manifest object is now gone:
	// only sync writes this namespace, so it must be removed — and the
	// running instance bounced, or it keeps stale config until next wake.
	path := filepath.Join(dd, "inst.example.com.config.env")
	if err := os.WriteFile(path, []byte("OLD=1\n"), 0o600); err != nil {
		t.Fatalf("stage: %v", err)
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config file survived manifest deletion, stat err = %v", err)
	}
	if len(bounced) != 1 {
		t.Fatalf("bounced = %v, want the stale-config instance bounced once", bounced)
	}
}

func TestSyncExecNeverTouchesInstanceEnvOrOutOfScopeRoutes(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"A": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	// The instance's own env file must never be read, changed, or reaped.
	own := filepath.Join(dd, "inst.example.com.env")
	if err := os.WriteFile(own, []byte("CARLOS_ADMIN_TOKEN=tok\n"), 0o600); err != nil {
		t.Fatalf("stage own env: %v", err)
	}
	routes := []registry.Route{
		{Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/inst.sock"},
		{Host: "unit.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/u.sock", Backing: registry.BackingUnit},
		{Host: "proxy.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Addr: "127.0.0.1:8444"},
		{Host: "alias.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/a.sock", Platform: true},
		{Host: "pending.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "provisioning", Socket: "/run/carlos/p.sock"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if got, _ := os.ReadFile(own); string(got) != "CARLOS_ADMIN_TOKEN=tok\n" {
		t.Fatalf("instance env file was touched: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dd, "inst.example.com.config.env")); err != nil {
		t.Fatalf("in-scope route got no config file: %v", err)
	}
	for _, h := range []string{"unit.example.com", "proxy.example.com", "alias.example.com", "pending.example.com"} {
		if _, err := os.Stat(filepath.Join(dd, h+".config.env")); !os.IsNotExist(err) {
			t.Fatalf("out-of-scope route %s got a config file, stat err = %v", h, err)
		}
	}
}

func TestSyncExecReapsOnlyItsOwnNamespace(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"X": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "live.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/l.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	files := map[string]bool{ // name -> should survive
		"live.example.com.config.env":     true,  // has a route
		"gone.example.com.config.env":     false, // no route: reaped
		"gone.example.com.config.env.tmp": false, // stale tmp: reaped
		"gone.example.com.env":            true,  // NOT ours: instance file, never reaped
		"gone.example.com-sidecar.env":    true,  // NOT ours: sidecar file, never reaped
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(dd, name), []byte("X=1\n"), 0o600); err != nil {
			t.Fatalf("stage %s: %v", name, err)
		}
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	for name, keep := range files {
		_, err := os.Stat(filepath.Join(dd, name))
		if keep && err != nil {
			t.Fatalf("%s: want kept, got %v", name, err)
		}
		if !keep && !os.IsNotExist(err) {
			t.Fatalf("%s: want reaped, stat err = %v", name, err)
		}
	}
}

func TestSyncExecEmptyRegistryRemovesNothing(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	path := filepath.Join(dd, "orphan.example.com.config.env")
	if err := os.WriteFile(path, []byte("X=1\n"), 0o600); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("empty registry removed a config file: %v", err)
	}
}

func TestSyncExecRefusesNonBareHostname(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	_ = reg // routes injected directly via the per-route helper below
	m := &Manifest{Schema: 1, App: "eleven", Vars: map[string]Var{"A": {Kind: "env", Value: "1"}}}
	for _, host := range []string{"../escape", "a/b", "", ".", ".."} {
		syncExecHost(registry.Route{Host: host}, m, pk, dd, func(string) error { return nil })
	}
	ents, err := os.ReadDir(dd)
	if err != nil {
		t.Fatalf("read dataDir: %v", err)
	}
	if len(ents) != 0 {
		t.Fatalf("dataDir = %v, want nothing written for non-bare hostnames", ents)
	}
	_ = ctx
	_ = s
}
