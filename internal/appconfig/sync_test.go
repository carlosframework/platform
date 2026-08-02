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
