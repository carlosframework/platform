package host

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// DR-2 (dev rehearsal 2026-11-07): a retired group member's status snapshot
// stays fresh for 3 x status.SnapshotPeriod after its last write, while the
// departure deletes its edges file within minutes. edgesfile.JoinLive reads a
// fresh snapshot with no edges file as incomplete evidence (ruling (A)), so
// every automatic non-home create was refused until the snapshot aged out.
// The departure that deletes the edges file must take the snapshot with it.

// dr2Finalize drives the departure to "complete" with the dead box's status
// snapshot written lastWrite before the finalize, and returns the store's
// snapshot read the console joins on, one minute after the finalize.
func dr2Finalize(t *testing.T, x *g3Departure, lastWrite time.Duration) edgesfile.Snapshot {
	t.Helper()
	ctx := t.Context()
	for _, b := range []struct {
		ref string
		at  time.Time
	}{{x.dead.Ref, x.now.Add(-lastWrite)}, {x.peer.Ref, x.now}} {
		if err := status.WriteBox(ctx, x.store, status.Box{Label: b.ref, GeneratedAt: b.at}); err != nil {
			t.Fatal(err)
		}
	}
	// The live peer publishes its own edges file: the read below must still
	// see one fresh, published box, so a pass that deleted everything fails.
	peer := x.dead
	x.dead = x.peer
	key, tag := x.edgesKey, x.edgesTag
	x.edgesKey, x.edgesTag = edgesfile.Key(x.peer.Ref), ""
	x.writeEdges(t)
	x.dead, x.edgesKey, x.edgesTag = peer, key, tag

	entry, _ := provision.LifetimeEntryOf(x.records[0])
	raw, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: x.dead.Ref, IID: x.dead.InstanceID, Lifetime: entry.ID})
	x.fx.PutLock("instances/"+x.records[0].Host, raw)
	for i := 0; i < 6 && x.row(t).Phase != "complete"; i++ {
		if err := x.c.step(ctx); err != nil {
			t.Fatal(err)
		}
		x.now = x.now.Add(31 * time.Second)
	}
	if d := x.row(t); d.Phase != "complete" {
		t.Fatalf("departure never finalized: %+v", d)
	}
	if _, _, err := x.store.Get(ctx, x.edgesKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("edges file survived the departure: %v", err)
	}
	snap, err := edgesfile.ReadLiveSnapshot(ctx, x.store, x.now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestDepartureDR2RetiredSnapshotGoesWithEdges(t *testing.T) {
	x := newG3Departure(t, 1)
	// The rehearsal's shape: last snapshot about four minutes before the
	// edges delete, so it stays fresh for another eleven.
	snap := dr2Finalize(t, x, 4*time.Minute)
	if !snap.BoxesComplete {
		t.Fatal("DR-2: a retired member's fresh status snapshot leaves the live read incomplete after its departure finalized")
	}
	if _, _, err := x.store.Get(t.Context(), "status/boxes/"+x.dead.Ref+".json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired member's status snapshot survived: %v", err)
	}
	if _, _, err := x.store.Get(t.Context(), "status/boxes/"+x.peer.Ref+".json"); err != nil {
		t.Fatalf("live peer's status snapshot was touched: %v", err)
	}
	fresh := 0
	for _, f := range snap.Files {
		if f.Fresh {
			fresh++
		}
	}
	if fresh != 1 || !snap.EvidenceComplete() {
		t.Fatalf("live read after departure: %d fresh, complete %v", fresh, snap.EvidenceComplete())
	}
}

// statusDeleteRefused fails every delete of a status snapshot.
type statusDeleteRefused struct {
	release.Store
	tries int
}

func (s *statusDeleteRefused) refuse(key string) error {
	if strings.HasPrefix(key, "status/boxes/") {
		s.tries++
		return errors.New("AccessDenied")
	}
	return nil
}
func (s *statusDeleteRefused) Delete(ctx context.Context, key string) error {
	if err := s.refuse(key); err != nil {
		return err
	}
	return s.Store.Delete(ctx, key)
}
func (s *statusDeleteRefused) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if err := s.refuse(key); err != nil {
		return err
	}
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}
func (s *statusDeleteRefused) DeleteRevision(ctx context.Context, key, etag string) error {
	if err := s.refuse(key); err != nil {
		return err
	}
	return s.Store.(release.IndexedDeleter).DeleteRevision(ctx, key, etag)
}
func (s *statusDeleteRefused) IndexDeletion(ctx context.Context, key string) error {
	return s.Store.(release.IndexedDeleter).IndexDeletion(ctx, key)
}

// The snapshot delete is a cleanup: refusing it must not hold the departure
// (its duties are recovered and its edges file is gone), so the worst case is
// the pre-fix window, never a stuck departure or a page.
func TestDepartureDR2SnapshotDeleteFailureDoesNotBlock(t *testing.T) {
	x := newG3Departure(t, 1)
	refused := &statusDeleteRefused{Store: x.store}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return refused, nil }
	snap := dr2Finalize(t, x, 4*time.Minute)
	if refused.tries == 0 {
		t.Fatal("the departure never tried to delete the retired snapshot")
	}
	if x.pages != 0 {
		t.Fatalf("a refused snapshot delete paged %d times", x.pages)
	}
	if snap.BoxesComplete {
		t.Fatal("the refused delete left no snapshot, so this test proves nothing")
	}
	if _, _, acks := x.queue.counts(); acks != 1 {
		t.Fatal("departure not acknowledged", acks)
	}
}

// A fixed reference is reused by the box that replaces it, so its departure
// must leave the snapshot under that label alone: it may be the new box's.
func TestDepartureDR2FixedReferenceKeepsSnapshot(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	if err := status.WriteBox(t.Context(), store, status.Box{Label: "fixed", GeneratedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	c := &Controller{cfg: DepartureConfig{Logf: func(string, ...any) {}}}
	d := registry.HADeparture{}
	d.Box.Ref, d.Box.Account, d.Box.InstanceID = "fixed", "111122223333", "i-1123456789abcdef0"
	c.retireStatusSnapshot(t.Context(), store, d)
	if _, _, err := store.Get(t.Context(), "status/boxes/fixed.json"); err != nil {
		t.Fatalf("a fixed reference's departure took the snapshot under its label: %v", err)
	}
}

// statusReadHangs answers every status snapshot read only when its context
// ends: a store that has stopped answering.
type statusReadHangs struct{ statusDeleteRefused }

func (s *statusReadHangs) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, "status/boxes/") {
		s.tries++
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	return s.Store.Get(ctx, key)
}

// Astra R1 P2: the cleanup must not spend the time the departure needs to
// record that it is complete. A hung status read near the end of a step's
// budget would otherwise fail save("complete") and page for a departure
// whose duties and edges file are already settled.
func TestDepartureDR2HungSnapshotReadDoesNotPage(t *testing.T) {
	x := newG3Departure(t, 1)
	hung := &statusReadHangs{statusDeleteRefused{Store: x.store}}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return hung, nil }
	entry, _ := provision.LifetimeEntryOf(x.records[0])
	raw, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: x.dead.Ref, IID: x.dead.InstanceID, Lifetime: entry.ID})
	x.fx.PutLock("instances/"+x.records[0].Host, raw)
	for i := 0; i < 6 && x.row(t).Phase != "complete"; i++ {
		ctx, cancel := context.WithTimeout(t.Context(), snapshotRetireReserve+time.Second)
		_ = x.c.step(ctx)
		cancel()
		x.now = x.now.Add(31 * time.Second)
	}
	if d := x.row(t); d.Phase != "complete" {
		t.Fatalf("a hung snapshot read held the departure: %+v", d)
	}
	if x.pages != 0 {
		t.Fatalf("a hung snapshot read paged %d times", x.pages)
	}
	if hung.tries == 0 {
		t.Fatal("the cleanup never ran, so this test proves nothing")
	}
}
