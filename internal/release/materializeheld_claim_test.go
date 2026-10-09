package release

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/hostwrite"
)

type heldClaimWork struct {
	ids  []hostwrite.Identity
	shut bool
}

func (w *heldClaimWork) With(_ context.Context, id hostwrite.Identity, fn func() error) error {
	w.ids = append(w.ids, id)
	if w.shut {
		return hostwrite.ErrUnavailable
	}
	return fn()
}

// TestMaterializeHeldUnderPublishesThroughTheClaimSelection (moves Plan 3
// Task 5, H13): with CARLOS_HOST_CLAIM on, the held release is staged as
// adoption stages and live/<host> is pointed at it inside the claim
// selection, under the identity naming exactly the pinned version, with the
// caller's lock inside it.
func TestMaterializeHeldUnderPublishesThroughTheClaimSelection(t *testing.T) {
	ctx, s, opt := heldFixture(t)
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	work := &heldClaimWork{}
	locked := 0
	m, err := MaterializeHeldUnder(ctx, s, opt, heldRoute(), "v1", offGate(t), work, func(publish func() error) error {
		locked++
		return publish()
	})
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || m.Version != "v1" {
		t.Fatalf("manifest %+v", m)
	}
	if got, err := LiveVersion(opt, heldTestHost); err != nil || got != "v1" {
		t.Fatalf("LiveVersion = %q, %v", got, err)
	}
	if len(work.ids) != 1 || work.ids[0] != (hostwrite.Identity{Release: "v1"}) || locked != 1 {
		t.Fatalf("publication ran under %v with the lock taken %d times", work.ids, locked)
	}
}

// A refused selection never points live/<host>; a missing selection is
// refused before anything is staged.
func TestMaterializeHeldUnderRefusals(t *testing.T) {
	ctx, s, opt := heldFixture(t)
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	if _, err := MaterializeHeldUnder(ctx, s, opt, heldRoute(), "v1", offGate(t), nil, nil); !errors.Is(err, errHeldNoGuard) {
		t.Fatalf("no selection: %v", err)
	}
	if _, err := MaterializeHeldUnder(ctx, s, opt, heldRoute(), "v1", offGate(t), &heldClaimWork{shut: true}, nil); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("a refused selection: %v", err)
	}
	if got, _ := LiveVersion(opt, heldTestHost); got != "" {
		t.Fatalf("live/<host> names %q", got)
	}
	noOp := heldRoute()
	noOp.HoldOp = ""
	if _, err := MaterializeHeldUnder(ctx, s, opt, noOp, "v1", offGate(t), &heldClaimWork{}, nil); err == nil {
		t.Fatal("a row no move holds was staged")
	}
}
