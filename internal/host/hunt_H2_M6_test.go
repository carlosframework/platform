package host

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Hunt H2-M6 (verifier: fable). On a nested-default box with no recorded
// intent, mintLayoutIntentWith (internal/host/layoutleg.go:718-749) asks
// defaultLayoutIntent (layoutleg.go:127-150); while the nested gate has not
// answered it returns "", and the mint falls back to nested only when the
// registry already holds an activator-managed nested row. The secure
// expectation asserted here: on a nested-default box a fresh record is
// never minted flat while isolation is merely not-yet-probed; it is minted
// nested (the wake still waits on the gate) or the mint is deferred. On
// current code a box with zero nested rows returns LayoutModeNone (flat).
func TestHunt_H2_M6_MintIsNotFlatWhileTheNestedGateIsUnanswered(t *testing.T) {
	resetLayoutGlobals(t)
	t.Setenv(layoutDefaultEnv, "nested")
	t.Setenv("CARLOS_DATA_DIR", "/data")
	prev := layoutBuild
	t.Cleanup(func() { layoutBuild = prev })
	layoutBuild = func() string { return "v0.25.0" }
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	noRows := func() ([]registry.Route, error) { return nil, nil }

	// The window the finding names: a pass is armed, the control service
	// has not yet probed, so the gate answers "not ready".
	armDefaultGate(t, errors.New("isolation not ready: the control service has not probed yet"))
	mode, err := mintLayoutIntentWith(ctx, s, noRows)
	if err == nil && mode != release.LayoutModeNested {
		t.Errorf("gate unanswered, zero nested rows: mint = %q, want nested or a deferral; the record is minted flat (layoutleg.go:744-746)", mode)
	}

	// The same box with one managed nested row mints nested: the fallback
	// the design relies on, which a box with no nested tenants lacks.
	managed := registry.Route{Host: "a.example.com", Kind: "instance", Hibernate: true,
		DBPath: provision.NestedDBPath("/data", "a.example.com"), Socket: provision.NestedSocket("a.example.com")}
	if mode, err := mintLayoutIntentWith(ctx, s, func() ([]registry.Route, error) { return []registry.Route{managed}, nil }); err != nil || mode != release.LayoutModeNested {
		t.Fatalf("gate unanswered, one managed nested row: mint = %q %v, want nested", mode, err)
	}

	// Before any pass is armed (a fresh process, before newLayoutPass): the
	// gate is nil and the default answers "" too.
	layoutDefaultGate.Store(nil)
	mode, err = mintLayoutIntentWith(ctx, s, noRows)
	if err == nil && mode != release.LayoutModeNested {
		t.Errorf("no gate armed, zero nested rows: mint = %q, want nested or a deferral", mode)
	}
}
