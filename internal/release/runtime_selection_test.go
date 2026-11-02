package release

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

type selectionCountingStore struct {
	Store
	gets int
}

func (s *selectionCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	return s.Store.Get(ctx, key)
}
func TestStatelessSelectionSharesCanonicalRead(t *testing.T) {
	ctx := context.Background()
	store := NewDirStore(t.TempDir())
	data := []byte("executable")
	path := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	m := Manifest{App: "shop", Version: "v1", Kind: "binary", Stateless: true, Swap: DemandHold, Artifacts: map[string]Artifact{adoptPlatform: {File: "shop"}}}
	if err := Ship(ctx, store, "bab", m, map[string][]byte{adoptPlatform: data}); err != nil {
		t.Fatal(err)
	}
	counted := &selectionCountingStore{Store: store}
	got, err := CanonicalRuntimeSelection(ctx, counted, "bab", "shop", "v1", path, false)
	if err != nil || !got.Stateless || got.ManifestDigest == "" || got.Identity.Demand != DemandHold || counted.gets != 1 {
		t.Fatalf("selection=%+v gets=%d err=%v", got, counted.gets, err)
	}
}

func TestStatelessSelectionKeepsCanonicalDemandFallback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(path, []byte("executable"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, store := range []Store{NewDirStore(t.TempDir()), unreadableStore{NewDirStore(t.TempDir())}} {
		demand, digest, wantErr := CanonicalDemand(ctx, store, "bab", "shop", "v1", adoptPlatform, path)
		selection, err := CanonicalRuntimeSelection(ctx, store, "bab", "shop", "v1", path, false)
		if err != wantErr || selection.Identity.Demand != demand || selection.Identity.Digest != digest || selection.Stateless || selection.ManifestDigest != "" {
			t.Fatalf("selection=%+v err=%v; old=%s/%s/%v", selection, err, demand, digest, wantErr)
		}
		if _, err := CanonicalRuntimeSelection(ctx, store, "bab", "shop", "v1", path, true); err == nil {
			t.Fatal("stateless projection accepted missing declaration")
		}
	}
}
