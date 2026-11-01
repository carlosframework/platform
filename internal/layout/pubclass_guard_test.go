package layout

import (
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/layout/pubclass"
)

// Exhaustiveness (durability spec §5.3, guard tests): every name the
// layout pass tracks for a host, under both layouts, is sealed,
// regenerated, replicated or never, and a new artifact or fixed shape
// fails here until it is classified and listed.
func TestEveryArtifactAndFixedShapeIsNotApp(t *testing.T) {
	wantArtifacts := []string{"db", "db-wal", "db-shm", "env", "sidecar-env", "config-env", "socket", "litestream-shadow", "corrupt"}
	wantSuffixes := []string{".db.corrupt", ".config.env", "-sidecar.env", ".db-wal", ".db-shm", ".db", ".env"}
	if !slices.Equal(artifactNames, wantArtifacts) || !slices.Equal(pubclass.FixedSuffixes, wantSuffixes) {
		t.Fatalf("artifactNames %q or FixedSuffixes %q changed: classify the new name in pubclass, then list it here", artifactNames, pubclass.FixedSuffixes)
	}
	const h = "shop.example.com"
	bases := pubclass.FileBases(h)
	for _, name := range artifactNames {
		if _, ok := bases[name]; ok == (name == "socket") {
			t.Errorf("FileBases and artifactNames disagree on %s", name)
		}
	}
	if len(bases) != len(artifactNames)-1 {
		t.Errorf("FileBases has %d names, want %d", len(bases), len(artifactNames)-1)
	}
	for _, l := range []pubclass.Layout{pubclass.Flat, pubclass.Nested} {
		for name, base := range bases {
			if c := pubclass.Of(l, h, base, name == "litestream-shadow"); c == pubclass.App {
				t.Errorf("%v: artifact %s (%s) is app", l, name, base)
			}
		}
		for _, s := range pubclass.FixedSuffixes {
			if c := pubclass.Of(l, h, h+s, false); c == pubclass.App {
				t.Errorf("%v: %s%s is app", l, h, s)
			}
		}
	}
	for name := range NestedPlatformNames(h) {
		if c := pubclass.Of(pubclass.Nested, h, name, false); c == pubclass.App {
			t.Errorf("nested platform name %s is app", name)
		}
	}
}
