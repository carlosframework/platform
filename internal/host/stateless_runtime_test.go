package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestStatelessRuntimeUsesDurableFailureBook(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	id := replicas.Identity{Account: "bab", App: "shop", Host: "shop.example.com", Incarnation: "lifetime"}
	target := replicas.Build{Version: "v1", Digest: "manifest"}
	var first string
	for restart := 0; restart < 2; restart++ {
		svc := activator.New(activator.Config{}, &activator.ExecBackend{ServedPools: testSharedPoolEvidence}, reg)
		armRolloutAndRelay(context.Background(), func(string) string { return "" }, svc, reg, dir, nil, nil)
		if svc.ReplicaDeployID == nil {
			t.Fatal("runtime has no durable deploy ID carrier")
		}
		got, err := svc.ReplicaDeployID(id, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if restart == 0 {
			first = got
		} else if got != first {
			t.Fatal("restart changed durable release ID")
		}
		svc.Shutdown(context.Background())
	}
}

func TestStatelessStorageDeclarationRetriesOpeningStore(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	path := filepath.Join(t.TempDir(), "shop")
	data := []byte("executable")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	manifest := release.Manifest{App: "shop", Version: "v1", Kind: "binary", Stateless: true, Artifacts: map[string]release.Artifact{platform: {File: "shop"}}}
	if err := release.Ship(ctx, store, "bab", manifest, map[string][]byte{platform: data}); err != nil {
		t.Fatal(err)
	}
	digest, err := release.FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	id := release.StagedIdentity{Version: "v1", StagedPath: path, Digest: digest}
	for _, projected := range []bool{false, true} {
		opens := 0
		read := storageDeclaration(func(context.Context) (release.Store, error) {
			opens++
			if opens == 1 {
				return nil, errors.New("transient open failure")
			}
			return store, nil
		})
		if opens != 0 {
			t.Fatal("opened eagerly")
		}
		rt := registry.Route{Account: "bab", App: "shop", Stateless: projected}
		mode, _, err := read(ctx, rt, id)
		if mode || (err != nil) != projected {
			t.Fatalf("first read: %v %v", mode, err)
		}
		for i := 0; i < 2; i++ {
			mode, sum, err := read(ctx, rt, id)
			if err != nil || !mode || sum == "" {
				t.Fatalf("retry: mode=%v sum=%s err=%v", mode, sum, err)
			}
		}
		if opens != 2 {
			t.Fatalf("opens=%d", opens)
		}
	}
}

func TestStatelessPreparationUsesReconcileObservation(t *testing.T) {
	index := &provision.LifetimeIndex{}
	read := replicaRecordFacts(index, nil)
	ctx := context.Background()
	rt := registry.Route{Account: "bab", App: "shop", Host: "shop.example.com"}
	if _, err := read(ctx, rt); err == nil {
		t.Fatal("missing reconcile observation accepted")
	}
	rec := provision.Record{Account: rt.Account, App: rt.App, Host: rt.Host, CreatedAt: time.Unix(1, 0), ReplicaDeploy: &replicas.Deploy{ID: "deploy", Phase: "released", Swap: replicas.Swap{Order: []string{"a"}}}}
	index.Merge(map[string]provision.Record{rt.Host: rec})
	rec.ReplicaDeploy.Phase = "failed"
	rec.ReplicaDeploy.Swap.Order[0] = "changed"
	first, err := read(ctx, rt)
	if err != nil || first.ReplicaDeploy.Phase != "released" || first.ReplicaDeploy.Swap.Order[0] != "a" {
		t.Fatalf("observation=%+v err=%v", first, err)
	}
	first.ReplicaDeploy.Phase = "unknown"
	second, err := read(ctx, rt)
	if err != nil || second.ReplicaDeploy.Phase != "released" {
		t.Fatalf("caller changed shared observation: %+v %v", second, err)
	}
	wrong := rt
	wrong.App = "other"
	if _, err := read(ctx, wrong); err == nil {
		t.Fatal("wrong app accepted")
	}
	index.Replace(nil)
	if _, err := read(ctx, rt); err == nil {
		t.Fatal("removed observation retained")
	}
}

type declarationCacheStore struct {
	release.Store
	gets int
}

func (s *declarationCacheStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	return s.Store.Get(ctx, key)
}

func TestStatelessStorageDeclarationMemoizesOnlyVerifiedIdentity(t *testing.T) {
	store := &declarationCacheStore{Store: release.NewDirStore(t.TempDir())}
	data := []byte("executable")
	path := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(path, data, 0755); err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	for _, app := range []string{"shop", "other"} {
		m := release.Manifest{App: app, Version: "v1", Kind: "binary", Artifacts: map[string]release.Artifact{platform: {File: "app"}}}
		if err := release.Ship(t.Context(), store, "bab", m, map[string][]byte{platform: data}); err != nil {
			t.Fatal(err)
		}
	}
	digest, err := release.FileSHA256Cached(path)
	if err != nil {
		t.Fatal(err)
	}
	id := release.StagedIdentity{Version: "v1", StagedPath: path, Digest: digest}
	read := storageDeclaration(func(context.Context) (release.Store, error) { return store, nil })
	store.gets = 0
	for _, app := range []string{"shop", "shop", "other", "other"} {
		mode, sum, err := read(t.Context(), registry.Route{Account: "bab", App: app}, id)
		if err != nil || mode || sum == "" {
			t.Fatalf("declaration: %v %s %v", mode, sum, err)
		}
	}
	if store.gets != 2 {
		t.Fatalf("manifest GETs=%d, want one per app", store.gets)
	}
	if err := os.WriteFile(path, []byte("changed"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := read(t.Context(), registry.Route{Account: "bab", App: "shop"}, id); !errors.Is(err, release.ErrStagedCopyChanged) {
		t.Fatalf("memo accepted changed staged bytes: %v", err)
	}
	id.Digest, err = release.FileSHA256Cached(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := read(t.Context(), registry.Route{Account: "bab", App: "shop"}, id); !errors.Is(err, release.ErrStagedDigestMismatch) {
		t.Fatalf("memo accepted a different artifact under the same version: %v", err)
	}
	if store.gets != 3 {
		t.Fatalf("changed digest reused declaration: GETs=%d", store.gets)
	}
}
