package release

import (
	"context"
	"errors"
	"os"
	"strings"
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
	m, err := MaterializeHeldUnder(ctx, s, heldPub, nr(t), opt, heldRoute(), "v1", offGate(t), work, func(publish func() error) error {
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
	if _, err := MaterializeHeldUnder(ctx, s, heldPub, nr(t), opt, heldRoute(), "v1", offGate(t), nil, nil); !errors.Is(err, errHeldNoGuard) {
		t.Fatalf("no selection: %v", err)
	}
	if _, err := MaterializeHeldUnder(ctx, s, heldPub, nr(t), opt, heldRoute(), "v1", offGate(t), &heldClaimWork{shut: true}, nil); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("a refused selection: %v", err)
	}
	if got, _ := LiveVersion(opt, heldTestHost); got != "" {
		t.Fatalf("live/<host> names %q", got)
	}
	noOp := heldRoute()
	noOp.HoldOp = ""
	if _, err := MaterializeHeldUnder(ctx, s, heldPub, nr(t), opt, noOp, "v1", offGate(t), &heldClaimWork{}, nil); err == nil {
		t.Fatal("a row no move holds was staged")
	}
}

// Settings spec rev 11 §4.3a on the claim path: MaterializeHeldUnder stages
// only a build a promotion record or a ratchet-admitted pointer authorizes,
// bound to that digest. A build nothing authorizes, or a replayed record over
// other bytes under the same name, is refused before an artifact byte is read
// or written: nothing staged, no selection entered, live/<host> untouched.
func TestMaterializeHeldUnderStagesOnlyAnAuthorizedBuild(t *testing.T) {
	t.Run("nothing authorizes it", func(t *testing.T) {
		ctx, s, opt := heldFixture(t)
		t.Setenv("CARLOS_HOST_CLAIM", "1")
		shipRelease(t, s, "bab", "console", "v3", adoptPlatform, []byte("shipped, never promoted"))
		rec := &heldRecordingStore{Store: s}
		work := &heldClaimWork{}
		if _, err := MaterializeHeldUnder(ctx, rec, heldPub, nr(t), opt, heldRoute(), "v3", offGate(t), work, nil); !errors.Is(err, ErrHeldNotAuthorized) {
			t.Fatalf("MaterializeHeldUnder of a never-promoted build = %v; want ErrHeldNotAuthorized", err)
		}
		heldClaimNothingStaged(t, rec, work, opt, "v3", false)
	})
	t.Run("a replayed record over other bytes", func(t *testing.T) {
		ctx, s, opt := heldFixture(t)
		t.Setenv("CARLOS_HOST_CLAIM", "1")
		saved, _, err := s.Get(ctx, PromotionRecordKey("bab", "console", "v1"))
		if err != nil {
			t.Fatal(err)
		}
		if err := DeleteVersion(ctx, s, "bab", "console", "v1"); err != nil {
			t.Fatal(err)
		}
		shipRelease(t, s, "bab", "console", "v1", adoptPlatform, []byte("nobody promoted these"))
		if _, err := s.Put(ctx, PromotionRecordKey("bab", "console", "v1"), saved, ""); err != nil {
			t.Fatal(err)
		}
		rec := &heldRecordingStore{Store: s}
		work := &heldClaimWork{}
		if _, err := MaterializeHeldUnder(ctx, rec, heldPub, nr(t), opt, heldRoute(), "v1", offGate(t), work, nil); !errors.Is(err, ErrManifestDigest) {
			t.Fatalf("MaterializeHeldUnder under a replayed record = %v; want ErrManifestDigest", err)
		}
		heldClaimNothingStaged(t, rec, work, opt, "v1", true)
	})
}

// heldClaimNothingStaged fails the test if a claim-path held stage of version
// read its artifact, staged it, entered the selection or pointed live/<host>.
// manifestRead says whether the stage was allowed to read the manifest (to
// check a digest) before refusing.
func heldClaimNothingStaged(t *testing.T, rec *heldRecordingStore, work *heldClaimWork, opt, version string, manifestRead bool) {
	t.Helper()
	rel := ReleasesPrefix("bab", "console") + version + "/"
	manifest := ManifestKey("bab", "console", version)
	rec.mu.Lock()
	for _, c := range rec.calls {
		key, ok := strings.CutPrefix(c, "get ")
		if !ok || !strings.HasPrefix(key, rel) {
			continue
		}
		if manifestRead && key == manifest {
			continue
		}
		rec.mu.Unlock()
		t.Fatalf("the refused held stage read %s", key)
	}
	rec.mu.Unlock()
	if _, err := os.Stat(VersionPath(opt, "bab", version, "console")); err == nil {
		t.Fatalf("%s was staged", version)
	}
	if len(work.ids) != 0 {
		t.Fatalf("the refused held stage entered the selection under %v", work.ids)
	}
	if got, _ := LiveVersion(opt, heldTestHost); got != "" {
		t.Fatalf("live/<host> names %q", got)
	}
}
