//go:build linux

package provision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// fleetSeedBox is a fleet box's rollback hooks over a real data directory,
// with the fleet's bucket as two listings. It records the steps in order,
// and its Report refuses to hear rolledback while either local location
// still holds seed data: the invariant, checked where it is reported.
type fleetSeedBox struct {
	t           *testing.T
	dataDir     string
	host        string
	steps       []string
	proceed     bool
	fenceErr    error
	onFence     func()
	gen         uint64
	fenced      map[string]uint64
	purgeErr    map[string]error // by the location's directory
	beforePurge func(dir string) // runs before a location's purge-and-prove
	keys        map[string][]string
	listErr     map[string]error
	reports     []string
	reportErr   error
}

func newFleetSeedBox(t *testing.T, host string) *fleetSeedBox {
	return &fleetSeedBox{t: t, host: host, proceed: true, fenced: map[string]uint64{},
		purgeErr: map[string]error{}, keys: map[string][]string{}, listErr: map[string]error{}}
}

func (b *fleetSeedBox) replicaPrefix() string { return "instances/" + b.host + "/" }
func (b *fleetSeedBox) stagingPrefix() string { return "moves/" + b.host + "/" }

func (b *fleetSeedBox) hooks(h *SeedHooks) {
	h.NextFenceGen = func() (uint64, error) { b.gen++; return b.gen, nil }
	h.FenceForRollback = func(_ context.Context, host string, gen uint64) (bool, error) {
		b.steps = append(b.steps, "fence")
		if b.fenceErr != nil || !b.proceed {
			return false, b.fenceErr
		}
		b.fenced[host] = gen
		if b.onFence != nil {
			b.onFence()
		}
		return true, nil
	}
	h.LiftFence = func(host string, gen uint64) {
		b.steps = append(b.steps, "lift")
		if b.fenced[host] == gen {
			delete(b.fenced, host)
		}
	}
	h.LocalSeedID = func(string) (string, error) {
		b.t.Error("the fleet rollback read a seed marker: its purge does not depend on one")
		return "", nil
	}
	h.DeleteReplica = func(context.Context, string) error {
		b.t.Error("the fleet rollback deleted a replica")
		return nil
	}
	h.RetireKey = func(string, string, string) error {
		b.t.Error("the fleet rollback retired an instance key")
		return nil
	}
	h.RemoveLocal = func(rt registry.Route) error {
		b.t.Errorf("the fleet rollback used the path-based purge hook for %s", rt.DBPath)
		return nil
	}
	// The real purge-and-prove, recorded, and failing where a test says.
	real := fleetSeedPurge
	b.t.Cleanup(func() { fleetSeedPurge = real })
	fleetSeedPurge = func(root, rel string, match func(string) bool) error {
		dir := filepath.Join(root, rel)
		b.steps = append(b.steps, "purge "+dir)
		if len(b.fenced) == 0 {
			b.t.Errorf("purged %s while the host was not fenced and stopped", dir)
		}
		if err := b.purgeErr[dir]; err != nil {
			return err
		}
		if b.beforePurge != nil {
			b.beforePurge(dir)
		}
		return real(root, rel, match)
	}
	h.Fleet = &FleetSeedHooks{
		ReplicaPrefix: "instances",
		ListPrefix: func(_ context.Context, prefix string) ([]string, error) {
			b.steps = append(b.steps, "list "+prefix)
			if len(b.fenced) == 0 {
				b.t.Errorf("listed %s while the host was not fenced", prefix)
			}
			return b.keys[prefix], b.listErr[prefix]
		},
		Report: func(_ context.Context, acct, app, host, id, op, code, held string) error {
			b.steps = append(b.steps, "report "+op)
			b.reports = append(b.reports, strings.TrimSpace(op+" "+code+" "+held))
			if op == FleetSeedRolledBack {
				if len(b.fenced) == 0 {
					b.t.Error("rolledback was reported with the fence lifted")
				}
				if left := b.localLeft(); len(left) != 0 {
					b.t.Errorf("rolledback was reported while seed data is still on the box: %v", left)
				}
				if len(b.keys[b.replicaPrefix()])+len(b.keys[b.stagingPrefix()]) != 0 {
					b.t.Error("rolledback was reported while the fleet's bucket holds a copy")
				}
			}
			return b.reportErr
		},
	}
}

// localLeft is the seed data at either supported location.
func (b *fleetSeedBox) localLeft() []string {
	var left []string
	for _, db := range []string{NestedDBPath(b.dataDir, b.host), DefaultDBPath(b.dataDir, b.host)} {
		left = append(left, seedDataAt(db)...)
	}
	return left
}

// seedDataAt is what of a seed exists at db: the database, its WAL and SHM,
// its marker, and its own fetch temps.
func seedDataAt(db string) []string {
	var got []string
	for _, p := range []string{db, db + "-wal", db + "-shm", db + ".seed"} {
		if _, err := os.Lstat(p); err == nil {
			got = append(got, p)
		}
	}
	temps, _ := filepath.Glob(filepath.Join(filepath.Dir(db), ".seed-"+filepath.Base(db)+"-sd_*"))
	return append(got, temps...)
}

// placeFleetSeedData leaves at db what a placement, or one cut short,
// leaves: the database, WAL, SHM, marker and a fetch temp.
func placeFleetSeedData(t *testing.T, db, id string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(filepath.Dir(db), ".seed-"+filepath.Base(db)+"-"+id+".tmp")
	if !strings.HasPrefix(id, "sd_") {
		t.Fatalf("seed id %q", id)
	}
	for p, body := range map[string]string{db: "the seed's data", db + "-wal": "wal", db + "-shm": "shm", db + ".seed": id, temp: "half a fetch"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	layoutFlat   = release.LayoutModeFlat
	layoutNested = release.LayoutModeNested
)

// fleetSeedCfg is box pi-1 of fleet pi, with the rollback and fleet hooks.
// layout is what the layout reader answers now; "!" is a reader that fails.
func fleetSeedCfg(t *testing.T, box *fleetSeedBox, layout string) ReconcileConfig {
	t.Helper()
	h := &SeedHooks{Data: dirStore(t)}
	box.hooks(h)
	box.dataDir = t.TempDir()
	return ReconcileConfig{Region: "fleet/pi", FleetBox: "pi-1", Pools: []string{"tito"}, DataDir: box.dataDir, Seeds: h,
		Layout: func(context.Context, release.Store) (string, error) {
			if layout == "!" {
				return "", errors.New("layout intent unreadable")
			}
			return layout, nil
		}}
}

func fleetFileSeedRecord(t *testing.T, s release.Store, sqid, state, label string) Record {
	t.Helper()
	rec := acmeRecord(sqid)
	rec.Region = "fleet/pi"
	if label != "" {
		rec.FleetBox, rec.FleetBoxAt = label, "2026-10-30T09:00:00Z"
	}
	id, _ := seeds.NewID()
	rec.Seed = &SeedSource{ID: id, Kind: seeds.KindFile, State: state, SHA256: "a", Bytes: 1, By: "t", At: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// abortedFleetSeed is an aborted fleet file seed with no row on the box,
// its snapshot in the box's Data store (where a region seed's would be, so
// a delete through the region path would show).
func abortedFleetSeed(t *testing.T, layout string) (release.Store, Record, *fleetSeedBox, ReconcileConfig, *registry.Registry) {
	t.Helper()
	s, sqid := setup(t)
	rec := fleetFileSeedRecord(t, s, sqid, seeds.StateAborted, "")
	box := newFleetSeedBox(t, rec.Host)
	cfg := fleetSeedCfg(t, box, layout)
	if _, err := cfg.Seeds.Data.Put(ctx, seeds.SnapshotKey(rec.Host, rec.Seed.ID), []byte("db"), ""); err != nil {
		t.Fatal(err)
	}
	return s, rec, box, cfg, regWith(t)
}

// requireUntouchedByBox: the fleet rollback writes no record and deletes no
// snapshot. Both are the console's, after the door hears rolledback.
func requireUntouchedByBox(t *testing.T, s release.Store, cfg ReconcileConfig, rec Record) {
	t.Helper()
	requireSeedState(t, s, rec, seeds.StateAborted)
	if _, _, err := cfg.Seeds.Data.Get(ctx, seeds.SnapshotKey(rec.Host, rec.Seed.ID)); err != nil {
		t.Fatalf("the box touched the snapshot: %v", err)
	}
}

func TestFleetFileSeedRollbackReportsRolledBackWhenEmpty(t *testing.T) {
	s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
	nested, flat := InstanceDir(cfg.DataDir, rec.Host), cfg.DataDir
	placeFleetSeedData(t, DefaultDBPath(cfg.DataDir, rec.Host), rec.Seed.ID)
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	want := []string{"fence", "purge " + nested, "purge " + flat, "list " + box.replicaPrefix(), "list " + box.stagingPrefix(), "report rolledback", "lift"}
	if !reflect.DeepEqual(box.steps, want) {
		t.Fatalf("steps = %q\n want %q", box.steps, want)
	}
	if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
		t.Fatalf("reports = %q", box.reports)
	}
	if len(box.fenced) != 0 {
		t.Fatalf("a fence was left: %v", box.fenced)
	}
	requireUntouchedByBox(t, s, cfg, rec)
	// Slice 2 review P3-3: a rollback the console's record refuses (409) is
	// logged as not accepted, never as rolled back.
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	box.reportErr = fmt.Errorf("door: %w", ErrFleetSeedNotAccepted)
	err := Reconcile(ctx, s, reg, cfg)
	log.SetOutput(prev)
	if err != nil {
		t.Fatal(err)
	}
	if out := logged.String(); !strings.Contains(out, "did not accept the rollback") || strings.Contains(out, "reported rolled back") {
		t.Fatalf("a refused rollback logged:\n%s", out)
	}
	box.reports = nil
	// A report the door did not hear is sent again by the next pass.
	box.reportErr = errors.New("door unreachable")
	box.reports = nil
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
		t.Fatalf("second pass reports = %q", box.reports)
	}
}

func TestFleetFileSeedRollbackListingErrorReportsNothing(t *testing.T) {
	for _, which := range []string{"replica", "staging"} {
		t.Run(which, func(t *testing.T) {
			s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
			prefix := box.replicaPrefix()
			if which == "staging" {
				prefix = box.stagingPrefix()
			}
			box.listErr[prefix] = errors.New("throttled")
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			if len(box.reports) != 0 {
				t.Fatalf("a listing that failed was reported as %q", box.reports)
			}
			requireUntouchedByBox(t, s, cfg, rec)
			// The same when the failed listing also returned keys, or none.
			box.listErr[prefix] = nil
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
				t.Fatalf("once it lists: reports = %q", box.reports)
			}
		})
	}
}

// R3-1: head.json is gone and a generation is left, so lease.HasReplica
// would answer false. The exhaustive listing still finds it.
func TestFleetFileSeedRollbackOrphanedGenerationHolds(t *testing.T) {
	s, rec, box, cfg, reg := abortedFleetSeed(t, layoutNested)
	box.keys[box.replicaPrefix()] = []string{box.replicaPrefix() + "g-0001/0000/0000000000000001-0000000000000001.ltx"}
	for pass := 0; pass < 2; pass++ {
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"failed copy-in-storage replica", "failed copy-in-storage replica"}; !reflect.DeepEqual(box.reports, want) {
		t.Fatalf("reports = %q, want %q", box.reports, want)
	}
	requireUntouchedByBox(t, s, cfg, rec)
	// A lock.json kept by an abandoned lease holds it too (gap G10).
	box.keys[box.replicaPrefix()] = []string{box.replicaPrefix() + "lock.json"}
	box.reports = nil
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(box.reports, []string{"failed copy-in-storage replica"}) {
		t.Fatalf("lock.json alone: reports = %q", box.reports)
	}
}

// R3-2: objects under moves/<host>/ hold the hostname as a replica does.
func TestFleetFileSeedRollbackWithStagedObjectsHolds(t *testing.T) {
	s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
	box.keys[box.stagingPrefix()] = []string{box.stagingPrefix() + "generations/a/snapshot"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	box.keys[box.replicaPrefix()] = []string{box.replicaPrefix() + "head.json"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if want := []string{"failed copy-in-storage staging", "failed copy-in-storage both"}; !reflect.DeepEqual(box.reports, want) {
		t.Fatalf("reports = %q, want %q", box.reports, want)
	}
	requireUntouchedByBox(t, s, cfg, rec)
}

func TestFleetFileSeedRollbackFenceDeclinedDoesNothing(t *testing.T) {
	for name, decline := range map[string]func(*fleetSeedBox){
		"deferred": func(b *fleetSeedBox) { b.proceed = false },
		"failed":   func(b *fleetSeedBox) { b.fenceErr = errors.New("stop unproven") },
	} {
		t.Run(name, func(t *testing.T) {
			s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
			flat := DefaultDBPath(cfg.DataDir, rec.Host)
			placeFleetSeedData(t, flat, rec.Seed.ID)
			decline(box)
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			if want := []string{"fence", "lift"}; !reflect.DeepEqual(box.steps, want) {
				t.Fatalf("steps = %q, want %q", box.steps, want)
			}
			if len(seedDataAt(flat)) != 5 {
				t.Fatalf("local data was removed without the fence: %v", seedDataAt(flat))
			}
			requireUntouchedByBox(t, s, cfg, rec)
		})
	}
}

func TestFleetFileSeedRollbackRowAppearedUnderFence(t *testing.T) {
	_, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
	flat := DefaultDBPath(cfg.DataDir, rec.Host)
	placeFleetSeedData(t, flat, rec.Seed.ID)
	box.onFence = func() {
		if err := reg.Upsert(registry.Route{Host: rec.Host, Kind: "instance", Socket: DefaultSocket(rec.Host), DBPath: flat}); err != nil {
			t.Fatal(err)
		}
	}
	// Called directly: a pass that already saw no row is the caller.
	rollbackFleetFileSeed(ctx, reg, cfg, rec)
	if want := []string{"fence", "lift"}; !reflect.DeepEqual(box.steps, want) {
		t.Fatalf("steps = %q, want %q", box.steps, want)
	}
	if len(seedDataAt(flat)) != 5 {
		t.Fatalf("a row's local data was removed: %v", seedDataAt(flat))
	}
}

// A flat directory holds every instance on the box. The rollback purges
// DefaultDBPath for its own host, and another instance's database and fetch
// temp neither go nor hold this seed's hostname.
func TestFleetFileSeedRollbackPurgesFlatPath(t *testing.T) {
	s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
	flat := DefaultDBPath(cfg.DataDir, rec.Host)
	placeFleetSeedData(t, flat, rec.Seed.ID)
	other := DefaultDBPath(cfg.DataDir, "other.go.tito.io")
	otherID, _ := seeds.NewID()
	placeFleetSeedData(t, other, otherID)
	// An old-style temp names no instance: in a flat directory it may be
	// another instance's, so it is left and holds nothing.
	legacy := filepath.Join(cfg.DataDir, ".seed-sd_aaaaaaaaaaaaaaaaaaaaaaaaaa.tmp")
	// And a host whose name begins with this database's name is another's.
	lookalike := filepath.Join(cfg.DataDir, ".seed-"+filepath.Base(flat)+"-x.go.tito.io.db-sd_aaaaaaaaaaaaaaaaaaaaaaaaaa.tmp")
	for _, p := range []string{legacy, lookalike} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if want := []string{"purge " + InstanceDir(cfg.DataDir, rec.Host), "purge " + cfg.DataDir}; !reflect.DeepEqual(box.steps[1:3], want) {
		t.Fatalf("purged %q, want %q", box.steps[1:3], want)
	}
	for _, p := range []string{legacy, lookalike} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s went with the rollback: %v", p, err)
		}
	}
	if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
		t.Fatalf("reports = %q; another instance's files must not hold this hostname", box.reports)
	}
	if len(seedDataAt(other)) != 5 {
		t.Fatalf("another instance's data went with the rollback: %v", seedDataAt(other))
	}
}

func TestFleetFileSeedRollbackNotOwnerDoesNothing(t *testing.T) {
	s, sqid := setup(t)
	rec := fleetFileSeedRecord(t, s, sqid, seeds.StateAborted, "pi-2")
	box := newFleetSeedBox(t, rec.Host)
	cfg := fleetSeedCfg(t, box, layoutFlat)
	reg := regWith(t)
	placeFleetSeedData(t, DefaultDBPath(cfg.DataDir, rec.Host), rec.Seed.ID)
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rollbackFleetFileSeed(ctx, reg, cfg, rec) // and past the scan, by its own check
	if len(box.steps) != 0 {
		t.Fatalf("another box's seed: steps = %q", box.steps)
	}
	requireSeedState(t, s, rec, seeds.StateAborted)
}

// On a fleet box a file seed never takes the region path, armed or not: a
// box missing a hook reports nothing, writes no record, deletes no snapshot.
func TestFleetFileSeedRollbackUnarmedDoesNothing(t *testing.T) {
	for name, disarm := range map[string]func(*SeedHooks){
		"no fleet hooks": func(h *SeedHooks) { h.Fleet = nil },
		"no fence":       func(h *SeedHooks) { h.FenceForRollback = nil },
		"no lister":      func(h *SeedHooks) { h.Fleet.ListPrefix = nil },
		"no reporter":    func(h *SeedHooks) { h.Fleet.Report = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
			placeFleetSeedData(t, DefaultDBPath(cfg.DataDir, rec.Host), rec.Seed.ID)
			disarm(cfg.Seeds)
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			if len(box.steps) != 0 {
				t.Fatalf("steps = %q", box.steps)
			}
			requireUntouchedByBox(t, s, cfg, rec)
		})
	}
}

// Plan R2-1, decision D5: the layout reader is no evidence of where the
// seed's data is. Both supported locations are purged and then proved empty
// under the fence, whatever the reader says now, and rolledback is never
// reported while either holds seed data (fleetSeedBox.Report checks that on
// every report). Each row runs a pass with its fault, then one without.
func TestFleetFileSeedRollbackLayoutChangedHolds(t *testing.T) {
	type fix struct {
		box  *fleetSeedBox
		cfg  ReconcileConfig
		rec  Record
		flat string
		nest string
	}
	for _, c := range []struct {
		name   string
		layout string // what the layout reader answers at rollback
		at     string // where the seed's data was left: flat, nested, both
		fault  func(t *testing.T, f fix) (clear func())
		// held: the faulted pass must purge nothing more, list nothing and
		// report nothing.
		held bool
	}{
		{name: "left flat, reader now says nested", layout: layoutNested, at: "flat"},
		{name: "left nested, reader now says flat", layout: layoutFlat, at: "nested"},
		{name: "left in both, reader cannot be read", layout: "!", at: "both"},
		{name: "left flat, no layout intent", layout: release.LayoutModeNone, at: "flat"},
		{name: "the flat location's purge fails", layout: layoutNested, at: "both", held: true,
			fault: func(t *testing.T, f fix) func() {
				f.box.purgeErr[f.cfg.DataDir] = &fs.PathError{Op: "unlinkat", Path: f.flat, Err: syscall.EROFS}
				return func() { delete(f.box.purgeErr, f.cfg.DataDir) }
			}},
		{name: "the nested location's purge fails", layout: layoutFlat, at: "both", held: true,
			fault: func(t *testing.T, f fix) func() {
				f.box.purgeErr[filepath.Dir(f.nest)] = &fs.PathError{Op: "openat2", Path: f.nest, Err: syscall.EACCES}
				return func() { delete(f.box.purgeErr, filepath.Dir(f.nest)) }
			}},
		{name: "the flat marker is back before the proof", layout: layoutFlat, at: "flat", held: true,
			fault: func(t *testing.T, f fix) func() {
				calls := 0
				restore := instancefs.SetPurgeHookForTest(func(stage string) {
					if stage != "removed" {
						return
					}
					if calls++; calls == 2 { // the flat location is the second
						if err := os.WriteFile(f.flat+".seed", []byte(f.rec.Seed.ID), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				})
				t.Cleanup(restore)
				return restore
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, rec, box, cfg, reg := abortedFleetSeed(t, c.layout)
			f := fix{box: box, cfg: cfg, rec: rec, flat: DefaultDBPath(cfg.DataDir, rec.Host), nest: NestedDBPath(cfg.DataDir, rec.Host)}
			if c.at == "flat" || c.at == "both" {
				placeFleetSeedData(t, f.flat, rec.Seed.ID)
			}
			if c.at == "nested" || c.at == "both" {
				placeFleetSeedData(t, f.nest, rec.Seed.ID)
			}
			if c.fault != nil {
				clear := c.fault(t, f)
				if err := Reconcile(ctx, s, reg, cfg); err != nil {
					t.Fatal(err)
				}
				if len(box.reports) != 0 {
					t.Fatalf("with the fault: reports = %q, want none", box.reports)
				}
				for _, st := range box.steps {
					if strings.HasPrefix(st, "list ") {
						t.Fatalf("with the fault the bucket was listed before the local proof: %q", box.steps)
					}
				}
				requireUntouchedByBox(t, s, cfg, rec)
				clear()
			}
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
				t.Fatalf("reports = %q, want one rolledback", box.reports)
			}
			if left := box.localLeft(); len(left) != 0 {
				t.Fatalf("seed data left on the box: %v", left)
			}
			requireUntouchedByBox(t, s, cfg, rec)
		})
	}
}

// swapAside renames path to path+".real" and leaves in its place a symlink
// to target, or (target "") an empty real directory.
func swapAside(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if target == "" {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// putBack undoes swapAside.
func putBack(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".real", path); err != nil {
		t.Fatal(err)
	}
}

// swapCases are the directories a same-uid process can replace: the
// location that holds the seed's data, and each component above it. real
// is where the data is once path is renamed aside.
type swapCase struct {
	name string
	at   func(dataDir, host string) string // the database's path
	path func(dataDir, host string) string // the component replaced
}

var swapCases = []swapCase{
	{"the instance directory", NestedDBPath, InstanceDir},
	{"the instances directory above it", NestedDBPath, func(dataDir, _ string) string { return filepath.Join(dataDir, "instances") }},
	{"the data directory itself", DefaultDBPath, func(dataDir, _ string) string { return dataDir }},
}

// Round 1 review, P1: the local proof must not follow a symlinked directory
// component. Under the fence, before the location that holds the seed's
// data is purged, one of its components is swapped for a link to an empty
// directory (a same-uid process, or the tenant's own). By path, through the
// link, the location looks empty. The purge and proof open with no symlink
// followed, so the hostname is held: the bucket is not listed, nothing is
// reported, and the data behind the link is untouched. With the real
// directory back, the next pass purges it and reports rolledback.
func TestFleetFileSeedRollbackSwappedDirectoryHolds(t *testing.T) {
	for _, c := range swapCases {
		t.Run(c.name, func(t *testing.T) {
			s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
			db, path := c.at(cfg.DataDir, rec.Host), c.path(cfg.DataDir, rec.Host)
			placeFleetSeedData(t, db, rec.Seed.ID)
			empty := t.TempDir()
			if err := os.MkdirAll(filepath.Join(empty, InstanceID(rec.Host)), 0o700); err != nil {
				t.Fatal(err)
			}
			target := empty
			if path == filepath.Dir(db) && path != cfg.DataDir {
				target = filepath.Join(empty, InstanceID(rec.Host))
			}
			swapped := false
			box.beforePurge = func(dir string) {
				if dir == filepath.Dir(db) && !swapped {
					swapped = true
					swapAside(t, path, target)
				}
			}
			for pass := 0; pass < 2; pass++ { // and the same while the link stays
				if err := Reconcile(ctx, s, reg, cfg); err != nil {
					t.Fatal(err)
				}
				if !swapped {
					t.Fatal("the swap never ran")
				}
				if left := seedDataAt(db); len(left) != 0 {
					t.Fatalf("the swap did not hide the data: %v", left)
				}
				if len(box.reports) != 0 {
					t.Fatalf("with a component swapped for a link: reports = %q, want none", box.reports)
				}
				for _, st := range box.steps {
					if strings.HasPrefix(st, "list ") {
						t.Fatalf("the bucket was listed without a local proof: %q", box.steps)
					}
				}
				real := strings.Replace(db, path, path+".real", 1)
				if len(seedDataAt(real)) != 5 {
					t.Fatalf("the hidden data at %s: %v", real, seedDataAt(real))
				}
			}
			putBack(t, path)
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
				t.Fatalf("with the directory back: reports = %q", box.reports)
			}
		})
	}
}

// Round 2 review, the invariant: the cleanup proof covers the same storage
// identity that held the seed. While the rollback works on the location
// that holds the data, a same-uid process renames a directory aside and
// puts an empty real directory in its place: between the listing and the
// removals, or between the removals and the proof. A purge or a proof that
// reopened by path would then find the empty replacement and call it
// clean. The one function that owns the location (instancefs.PurgeProven)
// holds its descriptors, so its removals follow the directory it opened,
// and it refuses to prove a path that no longer names that directory:
// nothing is reported. The data moved aside is never counted as gone while
// it exists: by the time anything is reported, it has been removed.
func TestFleetFileSeedRollbackHoldsItsDirectories(t *testing.T) {
	for _, c := range swapCases {
		for _, stage := range []string{"listed", "removed"} {
			t.Run(c.name+", after "+stage, func(t *testing.T) {
				s, rec, box, cfg, reg := abortedFleetSeed(t, layoutFlat)
				db, path := c.at(cfg.DataDir, rec.Host), c.path(cfg.DataDir, rec.Host)
				placeFleetSeedData(t, db, rec.Seed.ID)
				aside := strings.Replace(db, path, path+".real", 1)
				// The hook fires in both locations' calls; the swap is for
				// the one the rollback is in when it holds the data.
				in, swapped := "", false
				box.beforePurge = func(dir string) { in = dir }
				restore := instancefs.SetPurgeHookForTest(func(got string) {
					if got != stage || in != filepath.Dir(db) || swapped {
						return
					}
					swapped = true
					if stage == "listed" && len(seedDataAt(db)) != 5 {
						t.Errorf("at the swap the data was already gone: %v", seedDataAt(db))
					}
					swapAside(t, path, "")
					if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
						t.Error(err)
					}
				})
				defer restore()
				// The invariant, checked at the report: no rolledback while
				// the storage that held the seed still holds any of it.
				report := cfg.Seeds.Fleet.Report
				cfg.Seeds.Fleet.Report = func(ctx context.Context, acct, app, host, id, op, code, held string) error {
					if left := seedDataAt(aside); op == FleetSeedRolledBack && len(left) != 0 {
						t.Errorf("rolledback was reported while the directory moved aside holds %v", left)
					}
					return report(ctx, acct, app, host, id, op, code, held)
				}
				if err := Reconcile(ctx, s, reg, cfg); err != nil {
					t.Fatal(err)
				}
				if !swapped {
					t.Fatal("the swap never ran")
				}
				if len(box.reports) != 0 {
					t.Fatalf("with the directory replaced after %s: reports = %q, want none", stage, box.reports)
				}
				for _, st := range box.steps {
					if strings.HasPrefix(st, "list ") {
						t.Fatalf("the bucket was listed without a local proof: %q", box.steps)
					}
				}
				// The removals followed the directory that was opened.
				if left := seedDataAt(aside); len(left) != 0 {
					t.Fatalf("the directory moved aside still holds %v: the removals ran on the replacement", left)
				}
				requireUntouchedByBox(t, s, cfg, rec)
				// The next pass opens what the path names now, purges and
				// proves that, and reports.
				if err := Reconcile(ctx, s, reg, cfg); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
					t.Fatalf("the next pass: reports = %q", box.reports)
				}
			})
		}
	}
}

// The row goes first, as for --from: the pass that finds a row retires it
// and leaves everything else, and a later pass with no row rolls back.
func TestFleetFileSeedRowRetiredBeforeRollback(t *testing.T) {
	s, sqid := setup(t)
	rec := fleetFileSeedRecord(t, s, sqid, seeds.StateReady, "")
	box := newFleetSeedBox(t, rec.Host)
	cfg := fleetSeedCfg(t, box, layoutNested)
	reg := regWith(t)
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	row := mustGet(t, reg, rec.Host)
	if row.DBPath != NestedDBPath(cfg.DataDir, rec.Host) || row.Seed != "" || row.SeedSource != SeedColumn(rec) {
		t.Fatalf("nested fleet mint = db %q seed %q col %q", row.DBPath, row.Seed, row.SeedSource)
	}
	placeFleetSeedData(t, row.DBPath, rec.Seed.ID)
	if _, err := SetRecordSeed(ctx, s, rec.Account, rec.App, rec.Host, SeedAbort(rec.Seed.ID)); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, _ := reg.Get(rec.Host); rt != nil {
		t.Fatalf("the aborted seed's row is still up: %+v", rt)
	}
	if len(box.steps) != 0 || len(seedDataAt(row.DBPath)) != 5 {
		t.Fatalf("the row's pass did more than retire it: steps %q", box.steps)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(box.reports, []string{"rolledback"}) {
		t.Fatalf("reports = %q", box.reports)
	}
	requireSeedState(t, s, rec, seeds.StateAborted)
}

// Rule 1, as Paul ruled after review round 3: a fleet file seed needs a
// nested box. A flat customer-fleet box mints nothing for it, as no box
// mints any seed flat; the record is left ready and untouched. Claim
// control and a box that cannot report still refuse.
func TestFleetFileSeedMintLayout(t *testing.T) {
	for _, c := range []struct {
		name   string
		kind   string
		layout string
		tweak  func(*ReconcileConfig)
		mints  bool
	}{
		{name: "flat fleet box, file seed", kind: seeds.KindFile, layout: layoutFlat},
		{name: "fleet box with no layout intent, file seed", kind: seeds.KindFile, layout: release.LayoutModeNone},
		{name: "nested fleet box, file seed", kind: seeds.KindFile, layout: layoutNested, mints: true},
		{name: "flat fleet box, --from seed", kind: seeds.KindReplica, layout: layoutFlat},
		{name: "layout unreadable", kind: seeds.KindFile, layout: "!"},
		{name: "claim control", kind: seeds.KindFile, layout: layoutNested, tweak: func(c *ReconcileConfig) { c.ClaimEnabled = true }},
		{name: "no fleet hooks, nested", kind: seeds.KindFile, layout: layoutNested, tweak: func(c *ReconcileConfig) { c.Seeds.Fleet = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, sqid := setup(t)
			rec := acmeRecord(sqid)
			rec.Region = "fleet/pi"
			id, _ := seeds.NewID()
			rec.Seed = &SeedSource{ID: id, Kind: c.kind, State: seeds.StateReady, SHA256: "a", Bytes: 1, By: "t", At: time.Now()}
			if err := CreateRecord(ctx, s, rec); err != nil {
				t.Fatal(err)
			}
			box := newFleetSeedBox(t, rec.Host)
			cfg := fleetSeedCfg(t, box, c.layout)
			if c.tweak != nil {
				c.tweak(&cfg)
			}
			reg := regWith(t)
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			rt, _ := reg.Get(rec.Host)
			if (rt != nil) != c.mints {
				t.Fatalf("row = %+v; want minted %v", rt, c.mints)
			}
			if rt != nil && (rt.Seed != "" || rt.DBPath != NestedDBPath(cfg.DataDir, rec.Host)) {
				t.Fatalf("the seeded row = seed command %q, db %q; want none, nested", rt.Seed, rt.DBPath)
			}
			if !c.mints {
				// Refused, and left exactly as it was: nothing reported,
				// nothing purged, the record still ready.
				if len(box.steps) != 0 {
					t.Fatalf("a refused mint did %q", box.steps)
				}
				requireSeedState(t, s, rec, seeds.StateReady)
			}
		})
	}
}

// Off a fleet nothing changes: a flat region box mints no file seed, and an
// aborted one takes Task 4's path (the snapshot's delete and the record's
// CAS to rolled-back), with no report, even with fleet hooks present.
func TestRegionFileSeedRollbackUnchanged(t *testing.T) {
	s, sqid := setup(t)
	rec := seededRecord(t, s, sqid, seeds.KindFile, seeds.StateAborted)
	fbox := newFleetSeedBox(t, rec.Host)
	stray := fleetSeedCfg(t, fbox, layoutNested)
	box := newDiskBox(t, s, rec)
	data := dirStore(t)
	cfg := diskSeedCfg(t, data, box)
	cfg.Seeds.Fleet = stray.Seeds.Fleet
	snap := seeds.SnapshotKey(rec.Host, rec.Seed.ID)
	if _, err := data.Put(ctx, snap, []byte("db"), ""); err != nil {
		t.Fatal(err)
	}
	db := NestedDBPath(cfg.DataDir, rec.Host)
	placeLocal(t, db, rec.Seed.ID)
	if err := Reconcile(ctx, s, regWith(t), cfg); err != nil {
		t.Fatal(err)
	}
	requireSeedState(t, s, rec, seeds.StateRolledBack)
	if want := []string{"read-marker", "fence", "read-marker", "remove-local", "lift"}; !reflect.DeepEqual(box.steps, want) {
		t.Fatalf("steps = %q, want %q", box.steps, want)
	}
	if _, _, err := data.Get(ctx, snap); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot: %v; want it deleted", err)
	}
	if len(fbox.steps) != 0 {
		t.Fatalf("a region box used the fleet hooks: %q", fbox.steps)
	}

	t.Run("flat region box mints no file seed", func(t *testing.T) {
		s, sqid := setup(t)
		rec := seededRecord(t, s, sqid, seeds.KindFile, seeds.StateReady)
		cfg := nestedSeedCfg(dirStore(t))
		cfg.Layout = func(context.Context, release.Store) (string, error) { return release.LayoutModeFlat, nil }
		cfg.Seeds.Fleet = stray.Seeds.Fleet
		reg := regWith(t)
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if rt, _ := reg.Get(rec.Host); rt != nil {
			t.Fatalf("a flat region box minted a file seed: %+v", rt)
		}
	})
}

// The two restore-capable prefixes, spelled once here for the rollback and
// pinned against the activator's own in its tests.
func TestFleetSeedPrefixes(t *testing.T) {
	for _, c := range []struct{ prefix, host, replica string }{
		{"instances", "shop.example.com", "instances/shop.example.com/"},
		{"", "shop.example.com", "shop.example.com/"},
		{"a/b/", "shop.example.com", "a/b/shop.example.com/"},
	} {
		if got := FleetSeedReplicaPrefix(c.prefix, c.host); got != c.replica {
			t.Errorf("replica prefix (%q, %q) = %q, want %q", c.prefix, c.host, got, c.replica)
		}
	}
	if got := FleetSeedStagingPrefix("shop.example.com"); got != "moves/shop.example.com/" {
		t.Errorf("staging prefix = %q", got)
	}
}
