package apppolicy

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestAPolicyWriteBumpsTheAppScope writes through this package, not the
// store, so it lives here: release cannot import apppolicy (Astra plan R7-1).
func TestAPolicyWriteBumpsTheAppScope(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	s.EnableChangeIndex()
	_, priv := newKey(t)
	p := p1(testNow)
	p.Account = "bab"
	if err := PutIfMatch(ctx, s, priv, p, ""); err != nil {
		t.Fatal(err)
	}
	if err := Delete(ctx, s, "bab", "shop"); err != nil {
		t.Fatal(err)
	}
	idx, _, err := release.ReadChangeIndex(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Entries["apps/bab/shop"] != 2 || len(idx.Entries) != 1 {
		t.Fatalf("entries = %v, want apps/bab/shop at 2 and nothing else", idx.Entries)
	}
}
