package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

// File seeds on a customer fleet (#1139 slice 3, plan Task 16): begin,
// upload, readiness, sweep, finish, delete and every retirement entrance.

const seedFleet = "pi"

// newFleetFileFixture is the file seed world with shop placed on bab's
// fleet pi: one active box pi-1, whose fresh, nested heartbeat reports the
// fleet protocol, and the seeds floor at the fleet protocol.
func newFleetFileFixture(t *testing.T) fromFixture {
	t.Helper()
	f := newImportFixture(t)
	if err := seeds.PublishFloor(context.Background(), f.fx.rel, seeds.Floor{Min: seeds.FleetFileSeedProtocol, MinRelease: "v0.27.0"}); err != nil {
		t.Fatal(err)
	}
	reg, err := openRegistry(f.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := reg.CreateFleet(registry.Fleet{Name: seedFleet, Account: "bab", Bucket: "pi-data"}); err != nil || !ok {
		t.Fatalf("create fleet: %v %v", ok, err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: seedFleet, Label: "pi-1", TokenHash: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	fleetSeedBeat(t, f.fx, "pi-1", nil)
	if err := f.fx.st.SetAppPlacement(OpsAccountID, fromApp, "fleet/"+seedFleet); err != nil {
		t.Fatal(err)
	}
	return f
}

// fleetSeedBeat writes label's heartbeat on fleet pi: fresh, nested, at the
// fleet protocol and the floor's min_release, then mut.
func fleetSeedBeat(t *testing.T, fx *consoleFixture, label string, mut func(*status.Box)) {
	t.Helper()
	b := status.Box{GeneratedAt: time.Now(), Label: label, Metrics: &status.BoxMetrics{
		Layout: &status.LayoutReport{Mode: "nested"}, Release: "v0.27.0", PrevRelease: "none",
		SeedsFloor: &status.SeedsFloorReport{Protocol: seeds.FleetFileSeedProtocol, MinRelease: "v0.27.0"}}}
	if mut != nil {
		mut(&b)
	}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+seedFleet+"/"), b); err != nil {
		t.Fatal(err)
	}
}

func fleetSnapshotOf(host, id string) string { return seeds.FleetSnapshotKey("bab", fromApp, host, id) }

func (f fromFixture) hasKey(t *testing.T, key string) bool {
	t.Helper()
	_, _, err := f.fx.srv.cfg.Releases.Get(context.Background(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// requireNoFleetSnapshot: nothing under shop's fleet seeds prefix.
func (f fromFixture) requireNoFleetSnapshot(t *testing.T) {
	t.Helper()
	if keys, err := f.fx.rel.List(context.Background(), seeds.FleetSnapshotsPrefix("bab", fromApp)); err != nil || len(keys) != 0 {
		t.Fatalf("fleet seeds = %v, %v; want none", keys, err)
	}
}

// fleetSeedRecord writes a fleet-placed record of shop on host whose file
// seed is in state, with reason and held, and puts its fleet snapshot. It
// answers the id.
func (f fromFixture) fleetSeedRecord(t *testing.T, host, state, reason, held string, at time.Time) string {
	t.Helper()
	id := newSeedID(t)
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: fromApp, Account: "bab",
		Channel: "stable", Region: "fleet/" + seedFleet, CreatedAt: time.Now().UTC(),
		Seed: &provision.SeedSource{ID: id, Kind: seeds.KindFile, State: state, Reason: reason, Held: held,
			SHA256: strings.Repeat("a", 64), Bytes: 4, By: "alice@keymail.dev", At: at}}
	if err := provision.CreateRecord(context.Background(), f.fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := f.fx.rel.Put(context.Background(), fleetSnapshotOf(host, id), []byte("snap"), ""); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f fromFixture) rawRecord(t *testing.T, host string) []byte {
	t.Helper()
	raw, _, err := f.fx.rel.Get(context.Background(), provision.RecordKey("bab", fromApp, host))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return raw
}

func TestFileSeedBeginFleetWritesDeploymentKey(t *testing.T) {
	f := newFleetFileFixture(t)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fileHost, body)
	// No replica assignment either (review P3-4): the seeds door refuses a
	// file seed's record that carries one, so the create must never write
	// one.
	if begun.Region != "fleet/"+seedFleet || begun.FleetBox != "" || begun.ReplicaAssignment != nil {
		t.Fatalf("record placed %q labelled %q assigned %+v; want fleet/pi, unlabelled, unassigned", begun.Region, begun.FleetBox, begun.ReplicaAssignment)
	}
	id := begun.Seed.ID
	requireFileState(t, begun, id, seeds.StateReserving, "")
	rec := f.uploaded(t, fileHost, body)
	requireFileState(t, rec, id, seeds.StateReady, "")
	if rec.ReplicaAssignment != nil {
		t.Fatalf("the upload assigned replicas: %+v", rec.ReplicaAssignment)
	}
	got, _, err := f.fx.rel.Get(context.Background(), seeds.FleetSnapshotKey("bab", fromApp, fileHost, id))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("fleet snapshot = %d bytes, %v; want the upload", len(got), err)
	}
	f.requireNothingUploaded(t) // nothing in the data bucket
	f.requireClean(t)
}

// R2-2: one storage prerequisite. Begin and upload agree for every kind and
// storage shape, and a fleet file seed needs nothing regional.
func TestSeedStoragePrereqBeginMatchesUpload(t *testing.T) {
	f := newImportFixture(t)
	s := f.fx.srv
	data, rel := s.cfg.SeedData, s.cfg.Releases
	for _, c := range []struct {
		kind, placement string
		data, bucket    bool
		want            bool // refused
	}{
		{seeds.KindImport, "", true, true, false},
		{seeds.KindImport, "", false, true, true},
		{seeds.KindImport, "", true, false, true},
		{seeds.KindFile, "", true, true, false},
		{seeds.KindFile, "", false, true, true},
		{seeds.KindFile, "", true, false, true},
		{seeds.KindFile, "fleet/pi", true, true, false},
		{seeds.KindFile, "fleet/pi", false, false, false},
		{seeds.KindImport, "fleet/pi", false, true, true},
	} {
		s.cfg.SeedData, s.cfg.HibernateBucket = nil, ""
		if c.data {
			s.cfg.SeedData = data
		}
		if c.bucket {
			s.cfg.HibernateBucket = "data-test"
		}
		// Begin and the upload both ask seedStorageRefusal, and nothing
		// else asks about storage: the same question, the same answer.
		ref := s.seedStorageRefusal(c.kind, c.placement)
		if (ref != nil) != c.want {
			t.Errorf("%s on %q (data %v, bucket %v): refused %v, want %v", c.kind, c.placement, c.data, c.bucket, ref != nil, c.want)
		}
		if ref != nil && *ref != *seedNoDataRefusal() {
			t.Errorf("%s on %q: %+v, want the import's refusal", c.kind, c.placement, ref)
		}
	}
	s.cfg.Releases = nil
	if s.seedStorageRefusal(seeds.KindFile, "fleet/pi") == nil {
		t.Error("a fleet file seed with no deployment bucket was admitted")
	}
	s.cfg.Releases, s.cfg.SeedData, s.cfg.HibernateBucket = rel, data, "data-test"

	// End to end: a fleet file seed goes from begin through its PUT to
	// ready with no data bucket at all.
	g := newFleetFileFixture(t)
	g.fx.srv.cfg.SeedData, g.fx.srv.cfg.HibernateBucket = nil, ""
	body, _ := sqliteBytes(t)
	begun := g.beginFile(t, fileHost, body)
	requireFileState(t, g.uploaded(t, fileHost, body), begun.Seed.ID, seeds.StateReady, "")
	if !g.hasKey(t, fleetSnapshotOf(fileHost, begun.Seed.ID)) {
		t.Fatal("no fleet snapshot")
	}
}

// R3-1: a claim-enabled console admits no fleet file seed, at begin or PUT.
func TestFileSeedFleetClaimConsoleRefuses(t *testing.T) {
	f := newFleetFileFixture(t)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fileHost, body)
	claim := seedClaimConsoleRefusal().Msg
	f.fx.srv.cfg.HostClaim = true
	if code, out := uploadImport(t, f, fileHost, body); code != http.StatusConflict || str(t, out, "error") != claim {
		t.Fatalf("PUT on a claim console = %d %v", code, out)
	}
	rec, _ := f.record(t, fileHost)
	requireFileState(t, rec, begun.Seed.ID, seeds.StateReserving, "")
	f.requireNoFleetSnapshot(t)
	// Asked first, before any fleet check: a fleet that is not ready at
	// all still gets the claim sentence.
	if ref := f.fx.srv.seedFleetReady(context.Background(), "nowhere"); ref == nil || ref.Msg != claim {
		t.Fatalf("seedFleetReady on a claim console = %+v", ref)
	}
	if code, out := f.create(t, fileSeedBody("other.shop.example.com", importSHA, 10)); code != http.StatusConflict || str(t, out, "error") != claim {
		t.Fatalf("begin on a claim console = %d %v", code, out)
	}
	f.requireNoRecord(t, "other.shop.example.com")
	f.requireNoFleetSnapshot(t)
}

func TestSeedFleetReadyNamesBoxes(t *testing.T) {
	f := newFleetFileFixture(t)
	ctx := context.Background()
	if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref != nil {
		t.Fatalf("a ready fleet: %+v", ref)
	}
	unconfirmed := fmt.Sprintf(fileSeedFleetUnconfirmedCopy, seedFleet)
	below := fmt.Sprintf(fileSeedFleetBelowFloorCopy, "pi-1", seedFleet)
	for _, c := range []struct {
		what   string
		mut    func(*status.Box)
		status int
		msg    string
	}{
		{"no seeds_floor", func(b *status.Box) { b.Metrics.SeedsFloor = nil }, http.StatusServiceUnavailable, unconfirmed},
		{"no layout", func(b *status.Box) { b.Metrics.Layout = nil }, http.StatusServiceUnavailable, unconfirmed},
		{"no metrics", func(b *status.Box) { b.Metrics = nil }, http.StatusServiceUnavailable, unconfirmed},
		{"protocol 3", func(b *status.Box) { b.Metrics.SeedsFloor.Protocol = seeds.FileSeedProtocol }, http.StatusConflict, below},
		{"another min_release", func(b *status.Box) { b.Metrics.SeedsFloor.MinRelease = "v0.26.0" }, http.StatusConflict, below},
		{"carlos.prev not vouched", func(b *status.Box) { b.Metrics.PrevRelease = "v0.20.0" }, http.StatusConflict, below},
		{"root floor refused", func(b *status.Box) { b.Metrics.SeedsFloor.FloorState = "refused" }, http.StatusConflict, below},
		{"flat", func(b *status.Box) { b.Metrics.Layout.Mode = "flat" }, http.StatusConflict, fmt.Sprintf(fileSeedFleetLayoutCopy, "pi-1", seedFleet)},
		{"layout unknown", func(b *status.Box) { b.Metrics.Layout.Mode = "" }, http.StatusConflict, fmt.Sprintf(fileSeedFleetLayoutCopy, "pi-1", seedFleet)},
	} {
		fleetSeedBeat(t, f.fx, "pi-1", c.mut)
		if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref == nil || ref.Status != c.status || ref.Msg != c.msg {
			t.Errorf("%s: %+v, want %d %q", c.what, ref, c.status, c.msg)
		}
	}
	// carlos.prev vouched for the floor's release is fine.
	fleetSeedBeat(t, f.fx, "pi-1", func(b *status.Box) { b.Metrics.PrevRelease, b.Metrics.SeedsFloor.PrevAllowedFor = "v0.20.0", "v0.27.0" })
	if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref != nil {
		t.Fatalf("a vouched carlos.prev: %+v", ref)
	}
	// A floor below the fleet protocol is FS-25.
	fleetSeedBeat(t, f.fx, "pi-1", nil)
	_, etag, err := f.fx.rel.Get(ctx, seeds.FloorKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.fx.rel.Put(ctx, seeds.FloorKey, []byte(`{"min":3,"min_release":"v0.27.0"}`), etag); err != nil {
		t.Fatal(err)
	}
	if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref == nil || ref.Status != http.StatusConflict || ref.Msg != fileSeedFloorCopy {
		t.Fatalf("a floor at the region file protocol: %+v", ref)
	}
}

func TestSeedFleetReadyStaleHeartbeat(t *testing.T) {
	f := newFleetFileFixture(t)
	fleetSeedBeat(t, f.fx, "pi-1", func(b *status.Box) { b.GeneratedAt = time.Now().Add(-time.Hour) })
	if ref := f.fx.srv.seedFleetReady(context.Background(), seedFleet); ref == nil || ref.Status != http.StatusServiceUnavailable ||
		ref.Msg != fmt.Sprintf(fileSeedFleetUnconfirmedCopy, seedFleet) {
		t.Fatalf("a stale heartbeat: %+v", ref)
	}
}

func TestSeedFleetReadyRefusesTwoActiveBoxes(t *testing.T) {
	f := newFleetFileFixture(t)
	reg, _ := openRegistry(f.fx.regPath)
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: seedFleet, Label: "pi-2", TokenHash: strings.Repeat("b", 64)}); err != nil {
		t.Fatal(err)
	}
	fleetSeedBeat(t, f.fx, "pi-2", nil)
	ctx := context.Background()
	if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref == nil || ref.Status != http.StatusConflict || ref.Msg != fmt.Sprintf(fileSeedFleetBoxesCopy, seedFleet) {
		t.Fatalf("two active boxes: %+v", ref)
	}
	// A detached box does not count; no active box at all is FS-22.
	if err := reg.SetFleetBoxStatus(seedFleet, "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref != nil {
		t.Fatalf("one active box and one detached: %+v", ref)
	}
	if err := reg.SetFleetBoxStatus(seedFleet, "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	if ref := f.fx.srv.seedFleetReady(ctx, seedFleet); ref == nil || ref.Status != http.StatusServiceUnavailable {
		t.Fatalf("no active box: %+v", ref)
	}
	// And the begin refuses before writing anything.
	if err := reg.SetFleetBoxStatus(seedFleet, "pi-1", "active"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus(seedFleet, "pi-2", "active"); err != nil {
		t.Fatal(err)
	}
	if code, out := f.create(t, fileSeedBody(fileHost, importSHA, 10)); code != http.StatusConflict || str(t, out, "error") != fmt.Sprintf(fileSeedFleetBoxesCopy, seedFleet) {
		t.Fatalf("begin on a two-box fleet = %d %v", code, out)
	}
	f.requireNoRecord(t, fileHost)
}

func TestSeedFleetReadyRefusesClaimControl(t *testing.T) {
	f := newFleetFileFixture(t)
	fleetSeedBeat(t, f.fx, "pi-1", func(b *status.Box) { b.Metrics.HostClaimEnabled = true })
	if ref := f.fx.srv.seedFleetReady(context.Background(), seedFleet); ref == nil || ref.Status != http.StatusConflict ||
		ref.Msg != fmt.Sprintf(fileSeedFleetClaimCopy, "pi-1", seedFleet) {
		t.Fatalf("a claim-control box: %+v", ref)
	}
}

// Decision D13: a flat fleet box takes no file seed. (The plan's
// TestSeedFleetReadyAdmitsFlat predates D13; this is its replacement.)
func TestSeedFleetReadyRefusesFlat(t *testing.T) {
	f := newFleetFileFixture(t)
	fleetSeedBeat(t, f.fx, "pi-1", func(b *status.Box) { b.Metrics.Layout.Mode = "flat" })
	if code, out := f.create(t, fileSeedBody(fileHost, importSHA, 10)); code != http.StatusConflict ||
		str(t, out, "error") != fmt.Sprintf(fileSeedFleetLayoutCopy, "pi-1", seedFleet) {
		t.Fatalf("begin on a flat box = %d %v", code, out)
	}
	f.requireNoRecord(t, fileHost)
}

// D9: a delete before placement aborts; then, while the record holds the
// hostname, every delete is refused.
func TestDeleteFleetFileSeedBeforePlacementAborts(t *testing.T) {
	for _, ready := range []bool{false, true} {
		f := newFleetFileFixture(t)
		body, _ := sqliteBytes(t)
		begun := f.beginFile(t, fileHost, body)
		if ready {
			f.uploaded(t, fileHost, body)
		}
		code, out := deleteInstance(t, f, fileHost)
		if code != http.StatusAccepted || out["state"] != "aborting" || out["message"] != fmt.Sprintf(fileSeedDeletingCopy, fileHost) {
			t.Fatalf("ready %v: delete = %d %v, want 202 FS-13", ready, code, out)
		}
		rec, err := f.record(t, fileHost)
		if err != nil {
			t.Fatalf("ready %v: the record went: %v", ready, err)
		}
		requireFileState(t, rec, begun.Seed.ID, seeds.StateAborted, "")
		before := f.rawRecord(t, fileHost)
		if code, out := deleteInstance(t, f, fileHost); code != http.StatusConflict || str(t, out, "error") != fmt.Sprintf(fileSeedHeldCopy, fileHost) {
			t.Fatalf("ready %v: second delete = %d %v, want 409 FS-33", ready, code, out)
		}
		if !bytes.Equal(before, f.rawRecord(t, fileHost)) {
			t.Fatalf("ready %v: the second delete changed the record", ready)
		}
	}
}

func TestDeleteHeldFleetFileSeedRefuses(t *testing.T) {
	f := newFleetFileFixture(t)
	held := func(where string) string {
		return fmt.Sprintf(fileSeedHeldInStorageCopy, fileHost, where)
	}
	replica := fmt.Sprintf(fileSeedHeldReplicaCopy, fileHost)
	staging := fmt.Sprintf(fileSeedHeldStagingCopy, fileHost)
	for _, c := range []struct {
		what, reason, held, want string
	}{
		{"no reason", "", "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"FS-27", fileSeedBoxMismatchCopy, "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"FS-28", fileSeedBoxIntegrityCopy, "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"FS-29", fileSeedCopyExistsCopy, "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"FS-30 replica", fileSeedCopyInStorageCopy, provision.SeedHeldReplica, held(replica)},
		{"FS-30 staging", fileSeedCopyInStorageCopy, provision.SeedHeldStaging, held(staging)},
		{"FS-30 both", fileSeedCopyInStorageCopy, provision.SeedHeldBoth, held(fmt.Sprintf(fileSeedHeldBothCopy, replica, staging))},
		{"FS-30 with no held", fileSeedCopyInStorageCopy, "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"an upload failure", importNotADB, "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"FS-17", fileSeedMismatchCopy, "", fmt.Sprintf(fileSeedHeldCopy, fileHost)},
		{"FS-17 with a held copy", fileSeedMismatchCopy, provision.SeedHeldReplica, held(replica)},
		{"an upload failure with a held copy", importNotADB, provision.SeedHeldBoth, held(fmt.Sprintf(fileSeedHeldBothCopy, replica, staging))},
	} {
		f.fleetSeedRecord(t, fileHost, seeds.StateAborted, c.reason, c.held, time.Now())
		before := f.rawRecord(t, fileHost)
		if code, out := deleteInstance(t, f, fileHost); code != http.StatusConflict || str(t, out, "error") != c.want {
			t.Errorf("%s: delete = %d %v, want 409 %q", c.what, code, out, c.want)
		}
		if !bytes.Equal(before, f.rawRecord(t, fileHost)) {
			t.Errorf("%s: the record changed", c.what)
		}
		if err := f.fx.rel.Delete(context.Background(), provision.RecordKey("bab", fromApp, fileHost)); err != nil {
			t.Fatal(err)
		}
	}
	// The examples' wording, end to end, for the reviewer's eye.
	if got := held(replica); got != "push.shop.example.com keeps its hostname while a copy of its data is still in the fleet’s storage, under push.shop.example.com/ (after the box’s CARLOS_HIBERNATE_PREFIX, if set). Remove everything there, and the hostname is free again after the box’s next pass." {
		t.Fatalf("FS-34 with FS-36 = %q", got)
	}
}

// Rolled back (the door's word, after the box's proof) the delete finishes
// it; placed, it is the ordinary delete.
func TestDeleteFleetFileSeedRolledBackFinishesPlacedIsOrdinary(t *testing.T) {
	f := newFleetFileFixture(t)
	f.fx.srv.cfg.SeedData = nil
	id := f.fleetSeedRecord(t, fileHost, seeds.StateRolledBack, "", "", time.Now())
	if code, out := deleteInstance(t, f, fileHost); code != http.StatusOK || out["result"] != "deleted" {
		t.Fatalf("rolled back: delete = %d %v", code, out)
	}
	f.requireNoRecord(t, fileHost)
	if f.hasKey(t, fleetSnapshotOf(fileHost, id)) {
		t.Fatal("the finish left the fleet snapshot")
	}
	f.fleetSeedRecord(t, "placed.shop.example.com", seeds.StatePlaced, "", "", time.Now())
	if code, out := deleteInstance(t, f, "placed.shop.example.com"); code != http.StatusOK || out["result"] != "deleted" {
		t.Fatalf("placed: delete = %d %v", code, out)
	}
	f.requireNoRecord(t, "placed.shop.example.com")
}

func TestDeleteRegionFileSeedIsOrdinary(t *testing.T) {
	f := newFileSeedFixture(t)
	body, _ := sqliteBytes(t)
	f.beginFile(t, fileHost, body)
	f.uploaded(t, fileHost, body)
	if code, out := deleteInstance(t, f, fileHost); code != http.StatusOK || out["result"] != "deleted" {
		t.Fatalf("delete = %d %v, want the ordinary 200", code, out)
	}
	f.requireNoRecord(t, fileHost)
}

func TestFinishFleetFileSeedUsesDeploymentKey(t *testing.T) {
	f := newFleetFileFixture(t)
	f.fx.srv.cfg.SeedData, f.fx.srv.cfg.HibernateBucket = nil, ""
	id := f.fleetSeedRecord(t, fileHost, seeds.StateRolledBack, "", "", time.Now())
	if err := f.fx.srv.finishSeed(context.Background(), testSigninHold(f.fx.srv), "bab", fromApp, fileHost, id); err != nil {
		t.Fatal(err)
	}
	f.requireNoRecord(t, fileHost)
	if f.hasKey(t, fleetSnapshotOf(fileHost, id)) {
		t.Fatal("the fleet snapshot survived the finish")
	}
}

// ---- the sweep ----------------------------------------------------------

// modReleases gives the fixture's deployment store last-modified listings:
// every key is as old as mods says, or new.
type modReleases struct {
	release.Store
	mu   sync.Mutex
	mods map[string]time.Time
}

func (m *modReleases) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	keys, err := m.Store.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]release.KeyMod, 0, len(keys))
	for _, k := range keys {
		mod, ok := m.mods[k]
		if !ok {
			mod = time.Now()
		}
		out = append(out, release.KeyMod{Key: k, Mod: mod})
	}
	return out, nil
}

// sweepable arms the fixture's deployment store for the sweep's fleet half.
func (f fromFixture) sweepable() {
	f.fx.srv.cfg.Releases = &modReleases{Store: f.fx.srv.cfg.Releases, mods: map[string]time.Time{}}
}

func (f fromFixture) state(t *testing.T, host string) string {
	t.Helper()
	rec, err := f.record(t, host)
	if errors.Is(err, os.ErrNotExist) {
		return "gone"
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec.Seed.State
}

// R3-3: the snapshot goes on abandonment, the record stays.
func TestSeedsPassDeletesAbortedFleetFileSnapshotKeepsRecord(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	id := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, fileSeedCopyInStorageCopy, provision.SeedHeldReplica, time.Now())
	f.fx.srv.seedsPass(context.Background(), time.Now())
	if f.hasKey(t, fleetSnapshotOf(fileHost, id)) {
		t.Fatal("an aborted fleet file seed's snapshot survived the sweep")
	}
	if got := f.state(t, fileHost); got != seeds.StateAborted {
		t.Fatalf("record = %s, want it kept aborted", got)
	}
}

// R1-4: a trashed app's snapshots are swept too.
func TestSeedsPassDeletesAbortedFleetFileSnapshotInTrashedApp(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	id := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, "", "", time.Now())
	if err := release.TrashApp(context.Background(), f.fx.rel, "bab", fromApp, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.fx.st.TrashAppRow(OpsAccountID, fromApp, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.fx.srv.seedsPass(context.Background(), time.Now())
	if f.hasKey(t, fleetSnapshotOf(fileHost, id)) {
		t.Fatal("a trashed app's aborted fleet snapshot survived the sweep")
	}
	if got := f.state(t, fileHost); got != seeds.StateAborted {
		t.Fatalf("record = %s, want it kept aborted", got)
	}
}

func TestSeedsPassAbortsStuckFleetFileReservation(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	now := time.Now()
	stuck := f.fleetSeedRecord(t, fileHost, seeds.StateReserving, "", "", now.Add(-seedFileReserveTTL-time.Minute))
	live := f.fleetSeedRecord(t, "live.shop.example.com", seeds.StateReserving, "", "", now.Add(-time.Minute))
	f.fx.srv.seedsPass(context.Background(), now)
	if got := f.state(t, fileHost); got != seeds.StateAborted || f.hasKey(t, fleetSnapshotOf(fileHost, stuck)) {
		t.Fatalf("a stuck fleet reservation = %s, snapshot kept %v", got, f.hasKey(t, fleetSnapshotOf(fileHost, stuck)))
	}
	if got := f.state(t, "live.shop.example.com"); got != seeds.StateReserving || !f.hasKey(t, fleetSnapshotOf("live.shop.example.com", live)) {
		t.Fatalf("a live fleet reservation = %s", got)
	}
	// The sweep never rolls a fleet file seed back: only the door does.
	f.fx.srv.seedsPass(context.Background(), now.Add(time.Hour))
	if got := f.state(t, fileHost); got != seeds.StateAborted {
		t.Fatalf("after a second pass = %s, want aborted", got)
	}
}

func TestSeedsPassDeletesOrphanFleetSnapshotAfterAnHour(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	id := newSeedID(t)
	key := fleetSnapshotOf(fileHost, id)
	if _, err := f.fx.rel.Put(context.Background(), key, []byte("snap"), ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.fx.srv.seedsPass(context.Background(), now)
	if !f.hasKey(t, key) {
		t.Fatal("a fresh orphan was deleted")
	}
	f.fx.srv.seedsPass(context.Background(), now.Add(2*time.Hour))
	if f.hasKey(t, key) {
		t.Fatal("an orphan past the hour survived")
	}
}

func TestSeedsPassFleetHalfRunsWithoutSeedData(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	f.fx.srv.cfg.SeedData = nil
	id := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, "", "", time.Now())
	f.fx.srv.seedsPass(context.Background(), time.Now())
	if f.hasKey(t, fleetSnapshotOf(fileHost, id)) {
		t.Fatal("the fleet half did not run without a data bucket")
	}
}

// An aborted fleet file seed whose fleet has no active box: nothing proves
// it gone, so nothing finishes it and the hostname stays held.
func TestFleetFileSeedNoOwnerNeverFinished(t *testing.T) {
	f := newFleetFileFixture(t)
	f.sweepable()
	reg, _ := openRegistry(f.fx.regPath)
	if err := reg.SetFleetBoxStatus(seedFleet, "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	id := f.fleetSeedRecord(t, fileHost, seeds.StateAborted, "", "", time.Now())
	now := time.Now()
	for i := 0; i < 2; i++ {
		f.fx.srv.seedsPass(context.Background(), now.Add(time.Duration(i)*2*time.Hour))
	}
	if err := f.fx.srv.finishSeed(context.Background(), testSigninHold(f.fx.srv), "bab", fromApp, fileHost, id); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, fileHost); got != seeds.StateAborted {
		t.Fatalf("record = %s, want it kept aborted", got)
	}
	if code, _ := deleteInstance(t, f, fileHost); code != http.StatusConflict {
		t.Fatalf("delete = %d, want 409", code)
	}
}
