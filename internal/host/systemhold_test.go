package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// holdLegFixture is a legFixture whose box is fleet-a/<label>, with its log
// lines kept and its spread draws counted.
type holdLegFixture struct {
	*legFixture
	mu    sync.Mutex
	logs  []string
	draws int
}

func newHoldLegFixture(t *testing.T, label string) *holdLegFixture {
	t.Helper()
	h := &holdLegFixture{legFixture: newLegFixture(t, "stable", "v1")}
	h.leg.holdFleet, h.leg.holdLabel = "fleet-a", label
	h.leg.logf = func(format string, args ...any) {
		h.mu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.mu.Unlock()
	}
	h.leg.jitter = func(d time.Duration) time.Duration { h.draws++; return d / 2 }
	return h
}

// shareStore points h's leg at other's store and key: two boxes on one
// deployment's channel.
func (h *holdLegFixture) shareStore(other *holdLegFixture) {
	h.store, h.priv = other.store, other.priv
	h.leg.store, h.leg.pub = other.store, other.leg.pub
	h.leg.fetchTo = func(ctx context.Context, key, dst, sha string) error {
		return release.FetchToFile(ctx, other.store, key, dst, systemArtifactLimit, sha)
	}
}

func (h *holdLegFixture) setHolds(t *testing.T, edit func([]release.SystemHold) []release.SystemHold) {
	t.Helper()
	if _, err := release.SetSystemHolds(context.Background(), h.store, release.RootSigner(h.priv), release.SystemComponentRouter, "stable", h.now,
		func(hs []release.SystemHold) ([]release.SystemHold, error) { return edit(hs), nil }); err != nil {
		t.Fatal(err)
	}
}

func (h *holdLegFixture) holdBox(t *testing.T, label string, d time.Duration) {
	t.Helper()
	h.setHolds(t, func(hs []release.SystemHold) []release.SystemHold {
		return append(hs, release.SystemHold{Fleet: "fleet-a", Label: label, SetBy: "ops@example.com", SetAt: h.now, Until: h.now.Add(d)})
	})
}

func (h *holdLegFixture) releaseAll(t *testing.T) {
	t.Helper()
	h.setHolds(t, func([]release.SystemHold) []release.SystemHold { return nil })
}

func (h *holdLegFixture) logged(substr string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, l := range h.logs {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

// promoteAt writes a v2 pointer whose PromotedAt is at, in the past, so a
// rewrite that stamped a new PromotedAt would show as a second draw.
func (h *holdLegFixture) promoteAt(t *testing.T, at time.Time, spread time.Duration) {
	t.Helper()
	body := []byte("ELF v2")
	sum := sha256.Sum256(body)
	key := release.SystemArtifactKey("v2", "linux-arm64")
	if _, err := h.store.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
	p := release.SystemPointer{Schema: 1, Component: release.SystemComponentRouter, Channel: "stable", Spread: spread.String(), PromotedAt: at,
		Current: release.SystemRelease{Version: "v2", Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: key, SHA256: hex.EncodeToString(sum[:])}}}}
	wrapper, err := release.SignRootEnvelope(release.RootSigner(h.priv), &p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Put(context.Background(), release.SystemPointerKey(release.SystemComponentRouter, "stable"), wrapper, ""); err != nil {
		t.Fatal(err)
	}
}

// TestSystemLegHeldBoxWaitsAndAppliesAfterRelease: a held box does not ask
// root, even past its deadline; once released it applies on the deadline
// it drew before the hold, which the hold writes never moved.
func TestSystemLegHeldBoxWaitsAndAppliesAfterRelease(t *testing.T) {
	h := newHoldLegFixture(t, "box-1")
	ctx := context.Background()
	h.promoteAt(t, time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC), 10*time.Minute)
	h.leg.observe(ctx)
	if h.leg.pending == nil {
		t.Fatal("no pending after the promote")
	}
	deadline := h.leg.pending.deadline
	h.holdBox(t, "box-1", 2*time.Hour)
	h.leg.observe(ctx) // the serial move a hold write makes
	h.leg.tick(ctx, h.now.Add(6*time.Minute))
	h.leg.tick(ctx, h.now.Add(30*time.Minute))
	if _, err := h.marker(); err == nil {
		t.Fatal("a held box asked root to apply")
	}
	if !h.leg.pending.deadline.Equal(deadline) || h.draws != 1 {
		t.Fatalf("deadline %v (drawn %d times), want %v drawn once: a hold write is not a promote", h.leg.pending.deadline, h.draws, deadline)
	}
	if n := h.logged("are held until"); n != 1 {
		t.Fatalf("held line said %d times, want once: %q", n, h.logs)
	}
	h.releaseAll(t)
	h.leg.observe(ctx)
	h.leg.tick(ctx, h.now.Add(31*time.Minute))
	h.leg.tick(ctx, h.now.Add(31*time.Minute+2*time.Second))
	if _, err := h.marker(); err != nil {
		t.Fatal("released box did not ask root")
	}
	if r := h.request(); r == nil || r.Version != "v2" || !r.PromotedAt.Equal(time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("request = %+v, want v2 under the original promote", r)
	}
	if h.draws != 1 {
		t.Fatalf("spread drawn %d times, want once", h.draws)
	}
	if n := h.logged("has ended"); n != 1 {
		t.Fatalf("ended line said %d times, want once: %q", n, h.logs)
	}
}

// TestSystemLegHoldExpiresOnTheBoxClock: no release needed; once Until
// passes by the box's own clock, the box goes ahead.
func TestSystemLegHoldExpiresOnTheBoxClock(t *testing.T) {
	h := newHoldLegFixture(t, "box-1")
	ctx := context.Background()
	h.promoteAt(t, time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC), 0)
	h.holdBox(t, "box-1", time.Hour)
	h.leg.observe(ctx)
	h.leg.tick(ctx, h.now.Add(59*time.Minute))
	if _, err := h.marker(); err == nil {
		t.Fatal("asked root inside the hold")
	}
	h.leg.tick(ctx, h.now.Add(time.Hour+time.Second))
	h.leg.tick(ctx, h.now.Add(time.Hour+3*time.Second))
	if _, err := h.marker(); err != nil {
		t.Fatal("did not ask root after the hold expired")
	}
	if h.logged("has ended") != 1 {
		t.Fatalf("logs = %q, want the hold's end said once", h.logs)
	}
}

// TestSystemLegHoldsOnlyRewriteDoesNotRetriggerAnUnheldBox: a hold on
// another box is no new work here: the pending keeps its deadline and its
// draw, and a box that has already applied stays done.
func TestSystemLegHoldsOnlyRewriteDoesNotRetriggerAnUnheldBox(t *testing.T) {
	h := newHoldLegFixture(t, "box-2")
	ctx := context.Background()
	promoted := time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC)
	h.promoteAt(t, promoted, 10*time.Minute)
	h.leg.observe(ctx)
	before := h.leg.pending
	h.holdBox(t, "box-1", time.Hour)
	h.leg.observe(ctx)
	if h.leg.pending != before || h.draws != 1 {
		t.Fatalf("pending replaced (%p -> %p) or spread re-drawn (%d draws) by a hold on another box", before, h.leg.pending, h.draws)
	}
	// Applied: root recorded the watermark at this promote, and the build
	// now matches. A rewrite must not hand root a second request.
	h.leg.build, h.leg.pending = "v2", nil
	os.MkdirAll(systemRootDir(h.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(h.opt), "seen.json"), systemSeen{"stable": promoted}, 0o644)
	h.releaseAll(t)
	h.leg.observe(ctx)
	h.leg.tick(ctx, h.now.Add(time.Hour))
	if h.leg.pending != nil {
		t.Fatalf("a holds-only rewrite re-armed an applied box: %+v", h.leg.pending)
	}
	if _, err := h.marker(); err == nil {
		t.Fatal("a holds-only rewrite asked root again")
	}
}

// TestSystemLegTwoBoxesRollOneAfterTheOther is the runbook: hold box-1,
// update, box-2 applies, release box-1, box-1 applies.
func TestSystemLegTwoBoxesRollOneAfterTheOther(t *testing.T) {
	ctx := context.Background()
	one := newHoldLegFixture(t, "box-1")
	two := newHoldLegFixture(t, "box-2")
	two.shareStore(one)
	// The promote below judges expiry on the real clock, so the boxes' do too.
	one.now = time.Now().UTC().Truncate(time.Second)
	two.now = one.now
	one.promoteAt(t, time.Date(2026, 9, 6, 8, 0, 0, 0, time.UTC), 0) // both boxes run v2 under this; the update below is v3
	one.leg.build, two.leg.build = "v2", "v2"
	one.holdBox(t, "box-1", 2*time.Hour)
	// The update: a promote to v3 carries the hold forward.
	body := []byte("ELF v3")
	sum := sha256.Sum256(body)
	rel := release.SystemRelease{Version: "v3", Artifacts: map[string]release.SystemArtifact{
		"linux-arm64": {Key: release.SystemArtifactKey("v3", "linux-arm64"), SHA256: hex.EncodeToString(sum[:])}}}
	if _, err := one.store.Put(ctx, rel.Artifacts["linux-arm64"].Key, body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := release.PromoteSystem(ctx, one.store, release.RootSigner(one.priv), release.SystemComponentRouter, "stable", rel, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*holdLegFixture{one, two} {
		f.leg.observe(ctx)
		f.leg.tick(ctx, f.now.Add(time.Minute))
		f.leg.tick(ctx, f.now.Add(time.Minute+2*time.Second))
	}
	if _, err := two.marker(); err != nil {
		t.Fatal("box-2 did not apply")
	}
	if _, err := one.marker(); err == nil {
		t.Fatal("box-1 applied with box-2, while held")
	}
	one.releaseAll(t)
	one.leg.observe(ctx)
	one.leg.tick(ctx, one.now.Add(2*time.Minute))
	one.leg.tick(ctx, one.now.Add(2*time.Minute+2*time.Second))
	if r := one.request(); r == nil || r.Version != "v3" {
		t.Fatalf("box-1 after release: request = %+v, want v3", r)
	}
}

// TestSystemLegIgnoresHoldsFromAReplayedPointer: a pointer older than the
// watermark changes nothing, its holds included.
func TestSystemLegIgnoresHoldsFromAReplayedPointer(t *testing.T) {
	h := newHoldLegFixture(t, "box-1")
	ctx := context.Background()
	h.promoteAt(t, time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC), 0)
	h.holdBox(t, "box-1", time.Hour)
	// The hold write is a head of its own, stamped on the signer's clock;
	// the watermark is past it.
	p, _, err := release.GetSystemPointer(ctx, h.store, h.leg.pub, release.SystemComponentRouter, "stable")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(systemRootDir(h.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(h.opt), "seen.json"), systemSeen{"stable": p.PromotedAt.Add(30 * time.Minute)}, 0o644)
	h.leg.observe(ctx)
	if h.leg.hold != nil {
		t.Fatalf("took a hold from a pointer root would refuse as a replay: %+v", h.leg.hold)
	}
}

// TestSystemLegHoldDuringTheDownloadStopsTheRequest: a hold that lands while
// the box downloads (an operator holds it and the serial moves) is seen
// before root is asked, on the tick after the download (#1442 review P1-1).
func TestSystemLegHoldDuringTheDownloadStopsTheRequest(t *testing.T) {
	h := newHoldLegFixture(t, "box-1")
	ctx := context.Background()
	h.promoteAt(t, time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC), 0)
	h.leg.observe(ctx)
	real := h.leg.fetchTo
	h.leg.fetchTo = func(ctx context.Context, key, dst, sha string) error {
		h.holdBox(t, "box-1", time.Hour) // the operator's hold, mid-download
		return real(ctx, key, dst, sha)
	}
	h.leg.tick(ctx, h.now) // downloads
	h.leg.observe(ctx)     // the serial move the hold write made
	h.leg.tick(ctx, h.now.Add(2*time.Second))
	h.leg.tick(ctx, h.now.Add(4*time.Second))
	if _, err := h.marker(); err == nil {
		t.Fatal("asked root after a hold landed during the download")
	}
	if r := h.request(); r != nil {
		t.Fatalf("wrote a request %+v despite the hold", r)
	}
}
