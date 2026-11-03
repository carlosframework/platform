package host

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func TestInstanceRegistryHostAppReusesClaimRegistry(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: "blog.example.com", Kind: "instance", Account: "k7xq", App: "blog"}); err != nil {
		t.Fatal(err)
	}
	lookup := instanceRegistryHostApp(reg)
	for i := 0; i < 2; i++ {
		acct, app, err := lookup("blog.example.com")
		if err != nil || acct != "k7xq" || app != "blog" {
			t.Fatalf("lookup = %q %q %v", acct, app, err)
		}
	}
	if _, _, err := lookup("unknown.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unknown host = %v", err)
	}
	if _, err := reg.List(); err != nil {
		t.Fatalf("lookup closed shared registry: %v", err)
	}
}

func TestInstanceRegistryHostRuntimeRefusesDemo(t *testing.T) {
	for _, marker := range []registry.Route{{}, {DemoID: "id"}, {DemoHost: "shop.example.com"}, {DemoLifetime: "life"}, {DemoExpiresAt: 1}} {
		t.Run("marker", func(t *testing.T) {
			dd := t.TempDir()
			t.Setenv("CARLOS_DATA_DIR", dd)
			reg, err := registry.Open(filepath.Join(dd, "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			marker.Host, marker.App, marker.Runtime = "shop.example.com", "shop", registry.RuntimeRootfsV1
			if err := reg.Upsert(marker); err != nil {
				t.Fatal(err)
			}
			runtime, err := instanceRegistryHostRuntime(marker.Host)
			if marker.IsDemo() {
				if !errors.Is(err, demo.ErrPolicy) {
					t.Fatalf("demo runtime=%q err=%v", runtime, err)
				}
			} else if err != nil || runtime != marker.Runtime {
				t.Fatalf("ordinary runtime=%q err=%v", runtime, err)
			}
		})
	}
}
