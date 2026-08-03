package ledger

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestManifestRoundTrip(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := ReadManifest(ctx, st, "bab", "platform"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing manifest: %v, want os.ErrNotExist", err)
	}
	m := Manifest{Schema: Schema, Public: true, Ledgers: []string{"carbon"}, Title: "CARLOS"}
	if err := WriteManifest(ctx, st, "bab", "platform", m); err != nil {
		t.Fatal(err)
	}
	got, err := ReadManifest(ctx, st, "bab", "platform")
	if err != nil || !got.Public || got.Title != "CARLOS" || len(got.Ledgers) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	// Overwrite flips public off — WriteManifest must replace, not create-only.
	m.Public = false
	if err := WriteManifest(ctx, st, "bab", "platform", m); err != nil {
		t.Fatal(err)
	}
	got, _ = ReadManifest(ctx, st, "bab", "platform")
	if got.Public {
		t.Fatal("manifest overwrite did not take")
	}
}
