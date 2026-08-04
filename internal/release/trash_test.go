package release

import (
	"context"
	"testing"
	"time"
)

func TestTrashAppRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	now := time.Date(2026, 8, 4, 16, 0, 0, 0, time.UTC)

	// The key path is a wire contract: later tasks (route hiding, the purge
	// pass) string-match "deleted.json" independently of this package.
	if got, want := AppTombstoneKey("bab", "derp"), "apps/bab/derp/deleted.json"; got != want {
		t.Fatalf("AppTombstoneKey(bab, derp) = %q, want %q", got, want)
	}

	// Absent: (nil, nil), not an error.
	if tomb, err := ReadAppTombstone(ctx, s, "bab", "derp"); err != nil || tomb != nil {
		t.Fatalf("absent marker: got %v, %v; want nil, nil", tomb, err)
	}
	if err := TrashApp(ctx, s, "bab", "derp", "paul@keymail.dev", now); err != nil {
		t.Fatalf("TrashApp: %v", err)
	}
	tomb, err := ReadAppTombstone(ctx, s, "bab", "derp")
	if err != nil || tomb == nil {
		t.Fatalf("ReadAppTombstone: got %v, %v", tomb, err)
	}
	if tomb.Account != "bab" || tomb.App != "derp" || tomb.Actor != "paul@keymail.dev" || !tomb.DeletedAt.Equal(now) {
		t.Fatalf("tombstone fields: %+v", tomb)
	}
	// Idempotent: trashing a trashed app is nil and does NOT move the clock.
	if err := TrashApp(ctx, s, "bab", "derp", "eve@keymail.dev", now.Add(time.Hour)); err != nil {
		t.Fatalf("second TrashApp: %v", err)
	}
	tomb2, _ := ReadAppTombstone(ctx, s, "bab", "derp")
	if !tomb2.DeletedAt.Equal(now) || tomb2.Actor != "paul@keymail.dev" {
		t.Fatalf("second trash rewrote the marker: %+v", tomb2)
	}
	// Restore deletes the marker; restoring an untrashed app is fine.
	if err := RestoreApp(ctx, s, "bab", "derp"); err != nil {
		t.Fatalf("RestoreApp: %v", err)
	}
	if tomb, _ := ReadAppTombstone(ctx, s, "bab", "derp"); tomb != nil {
		t.Fatalf("marker survived restore: %+v", tomb)
	}
	if err := RestoreApp(ctx, s, "bab", "derp"); err != nil {
		t.Fatalf("restore of untrashed app: %v", err)
	}
}

// TestReadAppTombstoneParsesWireShape pins the JSON tags against the spec's
// exact example body — a struct-tag typo would still fail the negative
// tests above (any parse error refuses), so only a positive round-trip on
// literal bytes catches it.
func TestReadAppTombstoneParsesWireShape(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	body := []byte(`{"schema":1,"account":"bab","app":"derp","deleted_at":"2026-08-04T16:00:00Z","actor":"paul@keymail.dev"}`)
	if _, err := s.Put(ctx, AppTombstoneKey("bab", "derp"), body, ""); err != nil {
		t.Fatal(err)
	}
	tomb, err := ReadAppTombstone(ctx, s, "bab", "derp")
	if err != nil || tomb == nil {
		t.Fatalf("ReadAppTombstone: got %v, %v", tomb, err)
	}
	want := time.Date(2026, 8, 4, 16, 0, 0, 0, time.UTC)
	if tomb.Account != "bab" || tomb.App != "derp" || tomb.Actor != "paul@keymail.dev" || !tomb.DeletedAt.Equal(want) {
		t.Fatalf("tombstone fields: %+v", tomb)
	}
}

func TestReadAppTombstoneRefusesDisagreement(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	// A marker whose body claims a different app than its path is a lie
	// about identity: error, never acted on.
	body := []byte(`{"schema":1,"account":"bab","app":"OTHER","deleted_at":"2026-08-04T16:00:00Z","actor":"x@y.z"}`)
	if _, err := s.Put(ctx, AppTombstoneKey("bab", "derp"), body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAppTombstone(ctx, s, "bab", "derp"); err == nil {
		t.Fatal("path/body disagreement was not refused")
	}
	// Malformed JSON: error too.
	if _, err := s.Put(ctx, AppTombstoneKey("bab", "junk"), []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAppTombstone(ctx, s, "bab", "junk"); err == nil {
		t.Fatal("malformed marker was not refused")
	}
	// Zero deleted_at: refused — the cooloff clock would never expire and
	// the marker would be acted on with no timestamp to reason from.
	body = []byte(`{"schema":1,"account":"bab","app":"noat","actor":"x@y.z"}`)
	if _, err := s.Put(ctx, AppTombstoneKey("bab", "noat"), body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAppTombstone(ctx, s, "bab", "noat"); err == nil {
		t.Fatal("marker with zero deleted_at was not refused")
	}
}
