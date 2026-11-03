package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoOfflineRetirement(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	id, _ := demo.NewIdentity(rand.Reader)
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	d := demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: 1800000000}
	receipt := demobuild.Retirement{Demo: d, Account: "shop", App: id.App, Fleet: "demo", Box: "box", Tombstone: d.ExpiresAt}
	wire, err := demobuild.SignRetirement(key, receipt)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rt := registry.Route{Host: d.Host, Kind: "instance", Account: "shop", App: id.App, Region: "fleet/demo", Assigned: "box", DemoID: d.ID, DemoHost: d.Host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt}
	if err = reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	if _, err = store.Put(t.Context(), release.AppPrefix(receipt.Account, receipt.App)+"demo-retire.json", wire, ""); err != nil {
		t.Fatal(err)
	}
	if err = release.TrashApp(t.Context(), store, receipt.Account, receipt.App, "expiry", time.Unix(receipt.Tombstone, 0)); err != nil {
		t.Fatal(err)
	}
	data := release.NewDirStore(t.TempDir())
	marker := "instances/" + d.Host + "/demo-initialized/" + d.ID + ".json"
	if _, err = data.Put(t.Context(), marker, []byte("proof"), ""); err != nil {
		t.Fatal(err)
	}
	rootCalls, acks := 0, 0
	fail := true
	w := &demoWorker{store: store, cfg: cfg, pub: pub, box: "box", reg: reg, data: data, dataPrefix: "instances", complete: func(ctx context.Context, _ []byte) error {
		if _, _, err := data.Get(ctx, marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("remote marker retained after final ack")
		}
		return nil
	},
		purge: func(ctx context.Context, in instancectl.DemoPurgeRequest) error {
			rootCalls++
			row, _ := reg.Get(d.Host)
			if rootCalls <= 2 && (row == nil || row.HoldOp != "demo-retire/"+d.ID) {
				t.Fatal("purge before route held")
			}
			if fail {
				return errors.New("cgroup populated")
			}
			return nil
		},
		acknowledge: func(ctx context.Context, b []byte) error {
			acks++
			if acks == 1 {
				if _, _, err := data.Get(ctx, marker); err != nil {
					t.Fatal("remote marker removed before local acknowledgment")
				}
			}
			return nil
		}}
	if err = w.retireDemo(t.Context(), wire); err == nil || acks != 0 {
		t.Fatal("ack before local purge")
	}
	fail = false
	if err = w.retireDemo(t.Context(), wire); err != nil {
		t.Fatal(err)
	}
	if acks != 1 || rootCalls != 2 {
		t.Fatalf("calls root=%d ack=%d", rootCalls, acks)
	}
	if row, err := reg.Get(d.Host); err != nil || row != nil {
		t.Fatalf("route retained: %+v %v", row, err)
	}
	if err = w.retireDemo(t.Context(), wire); err != nil || acks != 2 {
		t.Fatalf("lost ack replay: %v", err)
	}
	receipt.Box = "wrong"
	bad, _ := demobuild.SignRetirement(key, receipt)
	if err = w.retireDemo(t.Context(), bad); err == nil || acks != 2 {
		t.Fatal("wrong box retirement")
	}
	wire[5] ^= 1
	if err = w.retireDemo(t.Context(), wire); err == nil || acks != 2 {
		t.Fatal("bad signature retirement")
	}
	if versionSweepGrace(func(string) string { return "" }) != release.DefaultSweepGrace {
		t.Fatal("ordinary grace changed")
	}
}
