package release

// TrashRetired is the one rule the fleet drain (#1008 T9) and the region
// HA departure scan (#1192) share: an app's records stop holding work only
// when its trash marker is positively present and its production flag is
// positively clear. Every other answer, including a read failure, keeps
// the work.

import (
	"context"
	"testing"
	"time"
)

func TestTrashRetired(t *testing.T) {
	ctx := context.Background()
	priv, pub := testKeys(t)

	t.Run("live app", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		if got, err := TrashRetired(ctx, s, pub, "bab", "g6x"); got || err != nil {
			t.Fatalf("TrashRetired(live) = %v, %v; want false, nil", got, err)
		}
	})
	t.Run("trashed app", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		if err := TrashApp(ctx, s, "bab", "g6x", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		if got, err := TrashRetired(ctx, s, pub, "bab", "g6x"); !got || err != nil {
			t.Fatalf("TrashRetired(trashed) = %v, %v; want true, nil", got, err)
		}
		// A keyless box retires trashed apps without reading the flag.
		if got, err := TrashRetired(ctx, s, nil, "bab", "g6x"); !got || err != nil {
			t.Fatalf("TrashRetired(trashed, no key) = %v, %v; want true, nil", got, err)
		}
	})
	t.Run("trashed production app keeps its work", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		if err := SetProduction(ctx, s, priv, "bab", "g6x", true, "paul@keymail.dev"); err != nil {
			t.Fatal(err)
		}
		if err := TrashApp(ctx, s, "bab", "g6x", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		if got, err := TrashRetired(ctx, s, pub, "bab", "g6x"); got || err != nil {
			t.Fatalf("TrashRetired(trashed production) = %v, %v; want false, nil", got, err)
		}
	})
	t.Run("unreadable marker is an error", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		if _, err := s.Put(ctx, AppTombstoneKey("bab", "g6x"), []byte(`{"schema":2}`), ""); err != nil {
			t.Fatal(err)
		}
		if got, err := TrashRetired(ctx, s, pub, "bab", "g6x"); got || err == nil {
			t.Fatalf("TrashRetired(bad marker) = %v, %v; want false and an error", got, err)
		}
	})
	t.Run("unreadable flag is an error", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		if err := TrashApp(ctx, s, "bab", "g6x", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, ProductionKey("bab", "g6x"), []byte(`not json`), ""); err != nil {
			t.Fatal(err)
		}
		if got, err := TrashRetired(ctx, s, pub, "bab", "g6x"); got || err == nil {
			t.Fatalf("TrashRetired(bad flag) = %v, %v; want false and an error", got, err)
		}
	})
}
