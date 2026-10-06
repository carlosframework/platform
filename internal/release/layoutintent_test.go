package release

// The layout intent's WIRE SHAPE (isolated-exec design §8.2): what lands in
// control/layout.json, what a box makes of it for its own label, and that a
// schema this binary does not understand is refused rather than guessed at.

import (
	"context"
	"testing"
)

func TestLayoutIntentRoundTripAndScope(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()

	if _, found, err := LoadLayoutIntent(ctx, s, "kass-1"); err != nil || found {
		t.Fatalf("absent object: found=%v err=%v", found, err)
	}

	stamped, err := AppendLayoutIntent(ctx, s, LayoutIntent{Mode: LayoutModeNested, Scope: LayoutScope{Box: "kass-1"}})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if stamped.ID == "" || stamped.RequestedAt == "" {
		t.Fatalf("append did not return the stamped id and timestamp: %+v", stamped)
	}

	got, found, err := LoadLayoutIntent(ctx, s, "kass-1")
	if err != nil || !found || got.Mode != LayoutModeNested {
		t.Fatalf("round trip: %+v %v %v", got, found, err)
	}
	if got.ID != stamped.ID || got.RequestedAt != stamped.RequestedAt {
		t.Fatalf("stored request = %+v, want the returned stamped values %+v", got, stamped)
	}
	if !got.Applies("kass-1") || got.Applies("kass-2") {
		t.Error("box scope must match only the named box")
	}
	if _, found, err := LoadLayoutIntent(ctx, s, "kass-2"); err != nil || found {
		t.Fatalf("a box-scoped intent must not apply to another box: found=%v err=%v", found, err)
	}

	// A later fleet-wide request (empty scope) applies everywhere, including
	// kass-1, and it is newer, so it is the one that wins there too.
	second, err := AppendLayoutIntent(ctx, s, LayoutIntent{Mode: LayoutModeFlat})
	if err != nil {
		t.Fatalf("second append: %v", err)
	}
	if second.ID == stamped.ID {
		t.Fatalf("second append reused the first request's id %q", second.ID)
	}
	got, found, err = LoadLayoutIntent(ctx, s, "kass-1")
	if err != nil || !found || got.Mode != LayoutModeFlat {
		t.Fatalf("the newest applying request must win: %+v %v %v", got, found, err)
	}
	if !got.Applies("anything") {
		t.Error("an empty scope is the fleet")
	}

	// A newer schema is an error, not a guess. The store has no raw put, so
	// the fixture is written by deleting the key and putting the body fresh
	// (create-only).
	if err := s.Delete(ctx, LayoutIntentKey()); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Put(ctx, LayoutIntentKey(), []byte(`{"schema":2,"requests":[{"mode":"nested"}]}`), ""); err != nil {
		t.Fatalf("put newer-schema fixture: %v", err)
	}
	if _, _, err := LoadLayoutIntent(ctx, s, "kass-1"); err == nil {
		t.Fatal("a newer schema must be an error, not a guess")
	}
}

func TestValidLayoutMode(t *testing.T) {
	for _, m := range []string{LayoutModeFlat, LayoutModeNested} {
		if !ValidLayoutMode(m) {
			t.Errorf("ValidLayoutMode(%q) = false, want true", m)
		}
	}
	for _, m := range []string{LayoutModeNone, "bogus"} {
		if ValidLayoutMode(m) {
			t.Errorf("ValidLayoutMode(%q) = true, want false", m)
		}
	}
}

func TestAppendLayoutIntentRefusesAnInvalidMode(t *testing.T) {
	s := NewDirStore(t.TempDir())
	stamped, err := AppendLayoutIntent(context.Background(), s, LayoutIntent{Mode: "bogus"})
	if err == nil {
		t.Fatal("an invalid mode must be refused, not written")
	}
	if stamped != (LayoutIntent{}) {
		t.Fatalf("a refused append must return the zero value, got %+v", stamped)
	}
	if _, found, err := LoadLayoutIntent(context.Background(), s, "any"); err != nil || found {
		t.Fatalf("a refused append must leave the object absent: found=%v err=%v", found, err)
	}
}
