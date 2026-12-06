package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func departureInventoryRig(t *testing.T, withoutIndex ...bool) (*Controller, departureArm, release.Store, *provision.RecordView, string) {
	t.Helper()
	return departureInventoryRigBefore(t, nil, withoutIndex...)
}

// departureInventoryRigBefore is departureInventoryRig running before, when
// set, after the rig's own full pass and before the departure enrolls.
func departureInventoryRigBefore(t *testing.T, before func(departureArm, release.Store), withoutIndex ...bool) (*Controller, departureArm, release.Store, *provision.RecordView, string) {
	t.Helper()
	oldNudges := departureInventoryNudges
	departureInventoryNudges = newInventoryNudger(time.Now)
	t.Cleanup(func() { departureInventoryNudges = oldNudges })
	locks := locktest.NewLockFixture(t)
	a, _, _ := departureArmFixtureBucket(t, locks.Bucket)
	s, err := a.OpenStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s = &departureInventoryStore{DirStore: s.(*release.DirStore), entered: make(chan struct{}, 1), release: make(chan struct{})}
	a.OpenStore = func(context.Context) (release.Store, error) { return s, nil }
	signer := boxidtest.NewSigner(t)
	a.Verifier = boxid.Verifier{Account: a.Self.Account, Certs: signer.Certs()}
	iid := "i-2123456789abcdef0"
	ref := groupReferenceOf(a.Self.Account, iid)
	_, raw := signer.Record(t, ref, a.Self.Account, a.Self.Scope.CloudRegion, iid)
	if _, err = s.Put(t.Context(), boxid.Key(ref), raw, ""); err != nil {
		t.Fatal(err)
	}
	key := "control/edges/" + ref + ".json"
	raw, err = json.Marshal(edgesfile.PlacementView{V: 1, Box: ref, BoxID: ref, Region: a.Self.Scope.CloudRegion, Placement: a.Self.Scope.Placement, DataBucket: a.Self.Scope.DataBucket, SecretsKeyFP: a.Self.Scope.SecretsKeyFP})
	if err != nil {
		t.Fatal(err)
	}
	tag, err := s.Put(t.Context(), key, raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = release.BumpChangeIndex(t.Context(), s, key); err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: "other.example.com", Slug: "other", Account: release.OpsAccount, App: "other", Channel: "stable", Pool: "other", HA: true, CreatedAt: time.Now()}
	if err = provision.CreateRecord(t.Context(), s, rec); err != nil {
		t.Fatal(err)
	}
	oldInventory := boxDepartureInventory
	boxDepartureInventory = a.Inventory
	oldDue := backstopFullDue.Swap(false)
	oldEpoch := boxHAIngress.epoch
	oldRoutes := boxHAIngress.routes.Load()
	boxHAIngress.epoch = 0
	t.Cleanup(func() {
		boxDepartureInventory = oldInventory
		backstopFullDue.Store(oldDue)
		boxHAIngress.epoch = oldEpoch
		boxHAIngress.routes.Store(oldRoutes)
	})
	v := armView(t, s)
	if len(withoutIndex) > 0 && withoutIndex[0] {
		disarmView(t)
		v = nil
	}
	startInventoryBackstop(t, v)
	if v != nil {
		waitInventoryRound(t)
	}
	departureInventoryReconcile(t, a, s)
	if inv := a.Inventory.Snapshot(); !inv.Complete || len(inv.Records) != 1 {
		t.Fatalf("initial inventory: %+v", inv)
	}
	if before != nil {
		before(a, s)
	}
	c, life, err := armHADepartures(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if err = life.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	o, err := c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: ref, Scope: a.Self.Scope}, EdgesKey: key, EdgesETag: tag})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Enqueue(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	return c, a, s, v, departureID(c.cfg.DeploymentBucket, o.Box)
}

func departureInventoryReconcile(t *testing.T, a departureArm, s release.Store) {
	t.Helper()
	cfg := provision.ReconcileConfig{DataDir: t.TempDir(), Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	if err := reconcileSerializedAuth(t.Context(), s, a.Registry, cfg, nil, newAssetAuthority(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestDepartureInventoryNudgeRetiresGroup(t *testing.T) {
	c, a, s, v, id := departureInventoryRig(t)
	before := v.Snapshot()
	now := time.Now()
	c.cfg.Now = func() time.Time { return now }
	// A quiet index and another reconcile must not manufacture source freshness.
	departureInventoryReconcile(t, a, s)
	if !v.Snapshot().SourceReadStartedAt.Equal(before.SourceReadStartedAt) {
		t.Fatal("quiet refresh changed source read time")
	}
	if err := c.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	d, err := a.Registry.Departure(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Get(t.Context(), d.EdgesKey); err != nil {
		t.Fatal("deleted before a fresh inventory and lock rescan", err)
	}
	waitInventoryRound(t)
	departureInventoryReconcile(t, a, s)
	if !c.cfg.Inventory().FreshAfter(d.ObservedAt) {
		t.Fatal("nudge did not produce a full walk started after evidence")
	}
	for range 2 {
		now = now.Add(30 * time.Second)
		if err = c.step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	d, err = a.Registry.Departure(t.Context(), id)
	if err != nil || d.Phase != "complete" {
		t.Fatalf("departure still pending after two steps: %+v %v", d, err)
	}
	if _, _, err = s.Get(t.Context(), d.EdgesKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dead group edges file retained: %v", err)
	}
	if got := v.Snapshot().Epoch - before.Epoch; got != 1 {
		t.Fatalf("retirement required %d rebuilds, want one", got)
	}
}

func TestDepartureInventoryNudgeRateLimit(t *testing.T) {
	c, a, s, v, id := departureInventoryRig(t)
	start := time.Now()
	now := start
	c.cfg.Now = func() time.Time { return now }
	epoch := v.Snapshot().Epoch
	walks := uint64(0)
	for _, check := range []struct {
		seconds int
		walks   uint64
	}{{0, 1}, {30, 1}, {59, 1}, {60, 2}, {120, 3}, {180, 3}, {1200, 3}} {
		now = start.Add(time.Duration(check.seconds) * time.Second)
		setInventoryNudgeTime(now)
		// Keep the departure runnable while withholding the full reconcile pass.
		if _, err := a.Registry.RetryDeparture(t.Context(), id, now, now, "reserve", false); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ScanPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if check.walks > walks {
			waitInventoryRound(t)
			walks = check.walks
		}
		if got := v.Snapshot().Epoch - epoch; got != check.walks {
			t.Fatalf("at %ds: full rebuilds = %d, want %d", check.seconds, got, check.walks)
		}
		d, err := a.Registry.Departure(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = s.Get(t.Context(), d.EdgesKey); err != nil {
			t.Fatal("deleted without a published post-evidence inventory", err)
		}
	}
}

func TestDepartureInventoryCompletionNudge(t *testing.T) {
	c, a, s, v, id := departureInventoryRig(t)
	start := time.Now()
	now := start
	c.cfg.Now = func() time.Time { return now }
	setInventoryNudgeTime(now)
	if _, err := c.ScanPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitInventoryRound(t)
	if err := a.Registry.SaveDepartureScan(t.Context(), id, "scanning", registry.HADepartureScan{}); err != nil {
		t.Fatal(err)
	}
	epoch := v.Snapshot().Epoch
	for _, seconds := range []int{30, 60} {
		now = start.Add(time.Duration(seconds) * time.Second)
		setInventoryNudgeTime(now)
		// Resume completion while the new inventory has not yet been published.
		scan, err := a.Registry.DepartureScan(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		scan.Generation = departureInventoryDigest(c.cfg.Inventory())
		if err = a.Registry.SaveDepartureScan(t.Context(), id, "authority_complete", scan); err != nil {
			t.Fatal(err)
		}
		if err = c.Complete(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		want := epoch
		if seconds == 60 {
			waitInventoryRound(t)
			want++
		}
		if got := v.Snapshot().Epoch; got != want {
			t.Fatalf("completion at %ds: epoch %d, want %d", seconds, got, want)
		}
		d, err := a.Registry.Departure(t.Context(), id)
		if err != nil || d.Phase != "scanning" {
			t.Fatalf("stale completion did not return to scanning: %+v %v", d, err)
		}
		if _, _, err = s.Get(t.Context(), d.EdgesKey); err != nil {
			t.Fatal("stale completion deleted edges", err)
		}
	}
}

// Keep the real directory store and its optional interfaces; delay only the
// record listing to model a walk that outlives a departure step.
type departureInventoryStore struct {
	*release.DirStore
	block   atomic.Bool
	fail    atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (s *departureInventoryStore) wait(ctx context.Context, prefix string) error {
	if !strings.HasPrefix(prefix, "apps/") {
		return nil
	}
	if s.fail.Load() {
		return errors.New("inventory listing unavailable")
	}
	if s.block.Load() {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.release:
		}
	}
	return nil
}

func (s *departureInventoryStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if err := s.wait(ctx, prefix); err != nil {
		return nil, err
	}
	return s.DirStore.ListETags(ctx, prefix)
}

func (s *departureInventoryStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := s.wait(ctx, prefix); err != nil {
		return nil, err
	}
	return s.DirStore.List(ctx, prefix)
}

func TestDepartureInventoryNudgeStepDeadline(t *testing.T) {
	c, _, s, v, _ := departureInventoryRig(t)
	before := v.Snapshot()
	stalled := s.(*departureInventoryStore)
	stalled.block.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, scanErr := c.ScanPass(ctx)
	select {
	case <-stalled.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("early backstop did not start")
	}
	<-ctx.Done()
	if sn := v.Snapshot(); !sn.Complete || sn.Epoch != before.Epoch {
		t.Fatalf("step nudge changed complete view: complete=%v epoch=%d, want %d", sn.Complete, sn.Epoch, before.Epoch)
	}
	if scanErr != nil {
		t.Fatal(scanErr)
	}
	// A second scan can take scanMu while the worker's real store walk is blocked.
	if _, err := c.ScanPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(stalled.release)
	waitInventoryRound(t)
	if sn := v.Snapshot(); !sn.Complete || sn.Epoch != before.Epoch+1 {
		t.Fatalf("agent-lifetime walk did not finish complete: %+v", sn)
	}
}

func startInventoryBackstop(t *testing.T, v *provision.RecordView) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); recordViewBackstopLoop(ctx, v) }()
	t.Cleanup(func() { cancel(); <-done })
}

func waitInventoryRound(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !backstopFullDue.Swap(false) {
		if time.Now().After(deadline) {
			t.Fatal("early backstop did not request the full pass")
		}
		time.Sleep(time.Millisecond)
	}
}

func setInventoryNudgeTime(now time.Time) {
	n := departureInventoryNudges
	n.mu.Lock()
	defer n.mu.Unlock()
	n.now = func() time.Time { return now.Add(time.Millisecond) }
}

func TestDepartureInventoryNudgeGlobalBudget(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_walk=%v", failed), func(t *testing.T) { departureInventoryGlobalBudget(t, failed) })
	}
}

func departureInventoryGlobalBudget(t *testing.T, failed bool) {
	c, a, s, v, id := departureInventoryRig(t)
	d, err := a.Registry.Departure(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	s.(*departureInventoryStore).fail.Store(failed)
	ids := []string{id}
	c.evidence[id] = true
	for i := 1; i < 12; i++ {
		other := d
		other.Box.InstanceID = fmt.Sprintf("i-%017x", i)
		other.Box.Ref = groupReferenceOf(other.Box.Account, other.Box.InstanceID)
		other.ID = departureID(c.cfg.DeploymentBucket, other.Box)
		other.EdgesKey = "control/edges/" + other.Box.Ref + ".json"
		raw, err := json.Marshal(edgesfile.PlacementView{V: 1, Box: other.Box.Ref, BoxID: other.Box.Ref, Region: a.Self.Scope.CloudRegion, DataBucket: a.Self.Scope.DataBucket, SecretsKeyFP: a.Self.Scope.SecretsKeyFP})
		if err != nil {
			t.Fatal(err)
		}
		other.EdgesETag, err = s.Put(t.Context(), other.EdgesKey, raw, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = a.Registry.EnrollDeparture(t.Context(), other, ""); err != nil {
			t.Fatal(err)
		}
		c.evidence[other.ID] = true
		ids = append(ids, other.ID)
	}
	start := time.Now()
	now := start
	c.cfg.Now = func() time.Time { return now }
	epoch := v.Snapshot().Epoch
	for round := 0; round < 6; round++ {
		now = start.Add(time.Duration(round) * time.Minute)
		setInventoryNudgeTime(now)
		for _, id := range ids {
			if _, err := a.Registry.RetryDeparture(t.Context(), id, now, now, "reserve", false); err != nil {
				t.Fatal(err)
			}
		}
		for i := range ids {
			if _, err := c.ScanPass(t.Context()); err != nil {
				t.Fatal(err)
			}
			// Finish the shared round before the other eleven departures even ask.
			if i == 0 && round < 3 {
				waitInventoryRound(t)
				if failed && v.Snapshot().Complete {
					t.Fatal("failed listing did not invalidate the view")
				}
			}
		}
		if got, want := v.Snapshot().Epoch-epoch, uint64(min(round+1, 3)); got != want {
			t.Fatalf("round %d: twelve stuck departures caused %d rebuilds, want %d", round, got, want)
		}
		if len(departureInventoryNudges.wake) != 0 {
			t.Fatal("excess nudge queued")
		}
	}
	for _, id := range ids {
		row, err := a.Registry.Departure(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Get(t.Context(), row.EdgesKey); err != nil {
			t.Fatal("stale inventory deleted edges", err)
		}
	}
	// Later evidence gets a fresh budget; old evidence still cannot request work.
	now = now.Add(time.Minute)
	if err := a.Registry.ReobserveDeparture(t.Context(), id, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	setInventoryNudgeTime(now)
	if _, err := a.Registry.RetryDeparture(t.Context(), id, now, now, "reserve", false); err != nil {
		t.Fatal(err)
	}
	// Move the other rows out of this scan's page.
	for _, other := range ids[1:] {
		if _, err := a.Registry.RetryDeparture(t.Context(), other, now, now.Add(time.Hour), "reserve", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.ScanPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitInventoryRound(t)
	if got := v.Snapshot().Epoch - epoch; got != 4 {
		t.Fatalf("new evidence rebuilds=%d, want 4", got)
	}
}

func TestDepartureInventoryNudgeWithoutIndex(t *testing.T) {
	c, a, s, v, id := departureInventoryRig(t, true)
	if v != nil || armedChangeWatch.Load() != nil || armedRecordView.Load() != nil {
		t.Fatal("index still armed")
	}
	now := time.Now()
	c.cfg.Now = func() time.Time { return now }
	setInventoryNudgeTime(now)
	if _, err := c.ScanPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitInventoryRound(t)
	// fastConvergeLoop supplies fullDue independently of the change-index gate.
	// Exercise its real tick and reconcile with the directory store and registry.
	d, _, _, _ := ciFastDeps(t)
	d.watch = nil
	d.store = s
	d.reg = a.Registry
	d.fullDue = &backstopFullDue
	d.fullPass = func(context.Context) { departureInventoryReconcile(t, a, s) }
	backstopFullDue.Store(true)
	fastTick(t.Context(), d, now)
	if backstopFullDue.Load() {
		t.Fatal("unindexed fast tick did not consume fullDue")
	}
	row, err := a.Registry.Departure(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !c.cfg.Inventory().FreshAfter(row.ObservedAt) {
		t.Fatal("live-store pass did not refresh departure inventory")
	}
	for range 2 {
		now = now.Add(30 * time.Second)
		if err := c.step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	row, err = a.Registry.Departure(t.Context(), id)
	if err != nil || row.Phase != "complete" {
		t.Fatalf("unindexed retirement: %+v %v", row, err)
	}
	if _, _, err := s.Get(t.Context(), row.EdgesKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unindexed edges retained: %v", err)
	}
}

func TestDepartureInventoryNudgeCoalesces(t *testing.T) {
	c, a, s, v, id := departureInventoryRig(t)
	d, err := a.Registry.Departure(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	before := v.Snapshot().Epoch
	stalled := s.(*departureInventoryStore)
	stalled.block.Store(true)
	now := time.Now()
	setInventoryNudgeTime(now)
	c.cfg.RequestInventory(t.Context(), d.ObservedAt)
	select {
	case <-stalled.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("early round did not start")
	}
	// Many requests arrive while the first walk is still running. Their only
	// effect is one queued round, and none waits for the walk's mutex.
	setInventoryNudgeTime(now.Add(time.Minute))
	for range 1000 {
		c.cfg.RequestInventory(t.Context(), d.ObservedAt)
	}
	if got := len(departureInventoryNudges.wake); got != 1 {
		t.Fatalf("queued rounds=%d, want 1", got)
	}
	close(stalled.release)
	deadline := time.Now().Add(3 * time.Second)
	for v.Snapshot().Epoch != before+2 {
		if time.Now().After(deadline) {
			t.Fatalf("coalesced rounds: epoch=%d, want %d", v.Snapshot().Epoch, before+2)
		}
		time.Sleep(time.Millisecond)
	}
	if !v.Snapshot().Complete {
		t.Fatal("coalesced walk incomplete")
	}
}
