package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// writeOldSystemPointer signs p as a promote made at promotedAt, in the
// past, so a rewrite that stamped a fresh PromotedAt would be visible.
func writeOldSystemPointer(t *testing.T, s Store, priv ed25519.PrivateKey, p SystemPointer, promotedAt time.Time) []byte {
	t.Helper()
	p.Schema, p.PromotedAt = 1, promotedAt
	payload, err := json.MarshalIndent(&p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := signRootPayload(RootSigner(priv), payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), SystemPointerKey(p.Component, p.Channel), wrapper, ""); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func holdFor(fleet, label string, setAt time.Time, d time.Duration) SystemHold {
	return SystemHold{Fleet: fleet, Label: label, SetBy: "ops@example.com", SetAt: setAt, Until: setAt.Add(d)}
}

// TestSetSystemHoldsIsNotAPromotion: a holds-only rewrite keeps PromotedAt
// and every other field, so no box sees a new promotion in it.
func TestSetSystemHoldsIsNotAPromotion(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	promoted := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	writeOldSystemPointer(t, s, priv, SystemPointer{ActivationID: "act-1", Component: "router", Channel: "stable",
		Current: testSystemRelease("v0.44.0"), History: []SystemRelease{testSystemRelease("v0.43.0")}, Spread: "10m0s",
		Audit: []Promotion{{Version: "v0.44.0", To: "stable", Actor: "paul"}}, AllowBelowRootfsFloor: true}, promoted)
	before, _, err := GetSystemPointer(ctx, s, pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	got, err := SetSystemHolds(ctx, s, RootSigner(priv), "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) {
		return append(h, holdFor("fleet-a", "box-1", now, 2*time.Hour)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	after, _, err := GetSystemPointer(ctx, s, pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if !after.PromotedAt.Equal(promoted) || !got.PromotedAt.Equal(promoted) {
		t.Fatalf("PromotedAt = %v, want %v kept: a holds-only rewrite must not read as a promote", after.PromotedAt, promoted)
	}
	if len(after.Holds) != 1 || after.Holds[0].Box() != "fleet-a/box-1" {
		t.Fatalf("holds = %+v", after.Holds)
	}
	if !sameSystemMoveExceptHolds(before, after) {
		t.Fatalf("a holds-only rewrite changed more than the holds:\nbefore %+v\nafter  %+v", before, after)
	}
}

// TestSetSystemHoldsDropsExpiredAndRefusesBadHolds: expired entries go on
// any write; a hold past the cap, or on no channel, is refused.
func TestSetSystemHoldsDropsExpiredAndRefusesBadHolds(t *testing.T) {
	priv, _ := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) { return h, nil }); !errors.Is(err, ErrSystemHoldNoPointer) {
		t.Fatalf("no pointer: err = %v, want ErrSystemHoldNoPointer", err)
	}
	writeOldSystemPointer(t, s, priv, SystemPointer{Component: "router", Channel: "stable", Current: testSystemRelease("v0.44.0"), Spread: "5m0s",
		Holds: []SystemHold{holdFor("fleet-a", "old", now.Add(-3*time.Hour), time.Hour), holdFor("fleet-a", "live", now.Add(-time.Hour), 2*time.Hour)}}, now.Add(-4*time.Hour))
	var seen []SystemHold
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) { seen = h; return h, nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Label != "live" {
		t.Fatalf("edit saw %+v, want only the unexpired hold", seen)
	}
	for name, h := range map[string]SystemHold{
		"over the cap": holdFor("fleet-a", "box-1", now, SystemHoldMax+time.Minute),
		"no setter":    {Fleet: "fleet-a", Label: "box-1", SetAt: now, Until: now.Add(time.Hour)},
		"bad label":    holdFor("fleet-a", "Box_1", now, time.Hour),
	} {
		if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(hs []SystemHold) ([]SystemHold, error) { return append(hs, h), nil }); err == nil {
			t.Errorf("%s: written, want refused", name)
		}
	}
}

// TestPromoteAndRollbackCarryLiveHolds: "hold, then update" works because
// a promote keeps the unexpired holds, and a rollback does too.
func TestPromoteAndRollbackCarryLiveHolds(t *testing.T) {
	priv, _ := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) {
		return append(h, holdFor("fleet-a", "box-1", now, time.Hour)), nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.45.0"), SystemPromoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.HoldFor("fleet-a", "box-1"); !ok {
		t.Fatalf("promote dropped the hold: %+v", p.Holds)
	}
	r, err := RollbackSystem(ctx, s, sg, "router", "stable", SystemPromoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.HoldFor("fleet-a", "box-1"); !ok {
		t.Fatalf("rollback dropped the hold: %+v", r.Holds)
	}
}

// TestPublicationRetryAfterAHoldRewriteStillLands: a published activation
// whose response was lost, then rewritten by a hold, still answers as
// landed on retry rather than as a conflict.
func TestPublicationRetryAfterAHoldRewriteStillLands(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	prepared, err := PrepareSystemPromotion(ctx, s, sg, "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{}, "act-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishSystemPublication(ctx, s, pub, prepared); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) {
		return append(h, holdFor("fleet-a", "box-1", now, time.Hour)), nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, _, _ := s.Get(ctx, SystemPointerKey("router", "stable"))
	if bytes.Equal(raw, prepared.After) {
		t.Fatal("the hold did not rewrite the pointer; the test proves nothing")
	}
	if _, err := PublishSystemPublication(ctx, s, pub, prepared); err != nil {
		t.Fatalf("retry after a hold rewrite: %v, want landed", err)
	}
	// A different move is still a conflict.
	other, err := PrepareSystemPromotion(ctx, NewDirStore(t.TempDir()), sg, "router", "stable", testSystemRelease("v0.45.0"), SystemPromoteOptions{}, "act-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishSystemPublication(ctx, s, pub, other); err == nil {
		t.Fatal("another move's publication answered landed")
	}
}

func TestSystemHoldInForceAndHonoured(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if !holdFor("f", "b", now, time.Hour).InForce(now) {
		t.Error("a fresh hold is not in force")
	}
	if holdFor("f", "b", now.Add(-2*time.Hour), time.Hour).InForce(now) {
		t.Error("an expired hold is in force")
	}
	if holdFor("f", "b", now, 30*time.Hour).InForce(now) {
		t.Error("a hold far past the cap is in force on the box")
	}
	for build, want := range map[string]bool{SystemHoldsFloor: true, "v9.0.0": true, "v0.43.11": false, "dev": false, "": false, "3f3dbc1f": false} {
		if got := SystemHoldHonouredBy(build); got != want {
			t.Errorf("SystemHoldHonouredBy(%q) = %v, want %v", build, got, want)
		}
	}
	for box, ok := range map[string]bool{"fleet-a/box-1": true, "box-1": true, "a/b/c": false, "/box": false, "Fleet/box": false, "": false} {
		if _, _, err := ParseSystemHoldBox(box); (err == nil) != ok {
			t.Errorf("ParseSystemHoldBox(%q) err = %v, want ok=%v", box, err, ok)
		}
	}
}

// TestPromoteWritesItsHoldsInTheSameWrite: `update --hold` signs the holds
// into the promote itself, replacing an older hold on the same box.
func TestPromoteWritesItsHoldsInTheSameWrite(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) {
		return append(h, holdFor("fleet-a", "box-1", now, time.Hour), holdFor("fleet-a", "box-3", now, time.Hour)), nil
	}); err != nil {
		t.Fatal(err)
	}
	add := []SystemHold{holdFor("fleet-a", "box-1", now, 3*time.Hour), holdFor("fleet-a", "box-2", now, 2*time.Hour)}
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.45.0"), SystemPromoteOptions{Holds: add}); err != nil {
		t.Fatal(err)
	}
	p, _, err := GetSystemPointer(ctx, s, pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.45.0" || len(p.Holds) != 3 {
		t.Fatalf("pointer %s holds %+v, want v0.45.0 with three holds", p.Current.Version, p.Holds)
	}
	if h, _ := p.HoldFor("fleet-a", "box-1"); !h.Until.Equal(now.Add(3 * time.Hour)) {
		t.Fatalf("box-1 hold = %+v, want the update's", h)
	}
	if _, ok := p.HoldFor("fleet-a", "box-3"); !ok {
		t.Fatal("the update dropped another box's hold")
	}
}

// TestPromoteRefusesAHoldThatEndedDuringIngestion: a hold given with the
// update that has ended by signing time stops the promote; nothing is
// written (#1442 review P1-3).
func TestPromoteRefusesAHoldThatEndedDuringIngestion(t *testing.T) {
	priv, _ := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Now().UTC()
	ended := holdFor("fleet-a", "box-1", now.Add(-2*time.Minute), time.Minute)
	if _, err := PromoteSystem(ctx, s, RootSigner(priv), "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{Holds: []SystemHold{ended}}); !errors.Is(err, ErrSystemHoldExpired) {
		t.Fatalf("err = %v, want ErrSystemHoldExpired", err)
	}
	if _, _, err := s.Get(ctx, SystemPointerKey("router", "stable")); err == nil {
		t.Fatal("a refused promote wrote the pointer")
	}
}

// clockStore advances a fake clock on every read of the pointer: a read
// that blocks for as long as step.
type clockStore struct {
	Store
	now  *time.Time
	step time.Duration
}

func (s clockStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == SystemPointerKey("router", "stable") {
		*s.now = s.now.Add(s.step)
	}
	return s.Store.Get(ctx, key)
}

func withSystemClock(t *testing.T, now *time.Time) {
	t.Helper()
	old := systemNow
	systemNow = func() time.Time { return *now }
	t.Cleanup(func() { systemNow = old })
}

// TestPromoteJudgesHoldExpiryAtSigningAfterTheRead: a hold with one second
// left when the promote starts, and a pointer read that takes two, is
// ended at signing time: refused, nothing written (#1442 round 3, ruling 4).
func TestPromoteJudgesHoldExpiryAtSigningAfterTheRead(t *testing.T) {
	priv, _ := testKeys(t)
	base := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	if _, err := PromoteSystem(ctx, base, sg, "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	withSystemClock(t, &now)
	s := clockStore{Store: base, now: &now, step: 2 * time.Second}
	h := holdFor("fleet-a", "box-1", now.Add(-time.Hour), time.Hour+time.Second)
	before, _, _ := base.Get(ctx, SystemPointerKey("router", "stable"))
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.45.0"), SystemPromoteOptions{Holds: []SystemHold{h}}); !errors.Is(err, ErrSystemHoldExpired) {
		t.Fatalf("err = %v, want ErrSystemHoldExpired: the hold ended during the read", err)
	}
	after, _, _ := base.Get(ctx, SystemPointerKey("router", "stable"))
	if !bytes.Equal(before, after) {
		t.Fatal("a refused promote wrote the pointer")
	}
}

// TestPublicationRefusesAHoldThatEndedAfterSigning: the window between
// signing and the store commit (the floor judgments) is judged again.
func TestPublicationRefusesAHoldThatEndedAfterSigning(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Now().UTC()
	withSystemClock(t, &now)
	h := holdFor("fleet-a", "box-1", now, time.Minute)
	prepared, err := PrepareSystemPromotion(ctx, s, RootSigner(priv), "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{Holds: []SystemHold{h}}, "")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := PublishSystemPublication(ctx, s, pub, prepared); !errors.Is(err, ErrSystemHoldExpired) {
		t.Fatalf("err = %v, want ErrSystemHoldExpired", err)
	}
	if _, _, err := s.Get(ctx, SystemPointerKey("router", "stable")); err == nil {
		t.Fatal("the refused publication was written")
	}
}

// TestReservedPreparationCarriesNoHolds: a promote or rollback prepared
// for an activation (id set) drops carried holds and refuses given ones.
func TestReservedPreparationCarriesNoHolds(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.43.0"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) {
		return append(h, holdFor("fleet-a", "box-1", now, time.Hour)), nil
	}); err != nil {
		t.Fatal(err)
	}
	promote, err := PrepareSystemPromotion(ctx, s, sg, "router", "stable", testSystemRelease("v0.45.0"), SystemPromoteOptions{}, "act-1")
	if err != nil {
		t.Fatal(err)
	}
	rollback, err := PrepareSystemRollback(ctx, s, sg, "router", "stable", SystemPromoteOptions{}, "act-2")
	if err != nil {
		t.Fatal(err)
	}
	for name, pubn := range map[string]SystemPublication{"promote": promote, "rollback": rollback} {
		p, err := pubn.Verify(pub)
		if err != nil || len(p.Holds) != 0 {
			t.Errorf("%s: reserved preparation holds %+v (err %v), want none", name, p, err)
		}
	}
	if _, err := PrepareSystemPromotion(ctx, s, sg, "router", "stable", testSystemRelease("v0.45.0"),
		SystemPromoteOptions{Holds: []SystemHold{holdFor("fleet-a", "box-2", now, time.Hour)}}, "act-3"); !errors.Is(err, ErrSystemHoldsWithReservations) {
		t.Fatalf("given holds on a reserved preparation: err = %v", err)
	}
}

// TestReservationsStartRefusesLiveHoldsAndClearsARacingOne: the writer
// that starts reservations refuses while a hold is live, and a hold that
// lands between its check and its write is cleared by its check after.
func TestReservationsStartRefusesLiveHoldsAndClearsARacingOne(t *testing.T) {
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	sg := RootSigner(priv)
	if _, err := PromoteSystem(ctx, s, sg, "router", "stable", testSystemRelease("v0.44.0"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := RefuseLiveSystemHolds(ctx, s, sg); err != nil {
		t.Fatalf("no holds: %v", err)
	}
	now := time.Now().UTC()
	if _, err := SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []SystemHold) ([]SystemHold, error) {
		return append(h, holdFor("fleet-a", "box-1", now, time.Hour)), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := RefuseLiveSystemHolds(ctx, s, sg); !errors.Is(err, ErrSystemHoldsLive) {
		t.Fatalf("live hold: err = %v, want ErrSystemHoldsLive", err)
	}
	// The race: the hold landed after the first check; the check after the
	// reservations write clears it.
	if err := ClearRacingSystemHolds(ctx, s, sg); err != nil {
		t.Fatal(err)
	}
	if live, err := LiveSystemHolds(ctx, s, pub, time.Now()); err != nil || len(live) != 0 {
		t.Fatalf("after the clear: live %v err %v", live, err)
	}
}
