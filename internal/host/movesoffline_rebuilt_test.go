//go:build linux

package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
)

// A target box that loses its registry, its data directory or both, at each
// point around the open, with the builds kept (they are on another volume),
// and one whose registry goes back to before the release. The world is
// movesoffline_place_test.go's.

const notOpened = "this box did not open the move. it may have been rebuilt since the landing"

// swapRegistry closes the target's registry, replaces its file with what put
// writes there (nil: nothing), and restarts the agent over it.
func (lw *landWorld) swapRegistry(put func(path string)) {
	t := lw.t
	t.Helper()
	uk, path := lw.uk, filepath.Join(lw.uk.dd, "registry.db")
	if err := uk.reg.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	if put != nil {
		put(path)
	}
	fresh, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fresh.Close() })
	uk.reg = fresh
	lw.restart()
}

// lose removes the target's registry, everything else in its data directory,
// or both, and restarts the agent. The paths stay the same, as they do when a
// box is built again under its own name.
func (lw *landWorld) lose(reg, data bool) {
	t := lw.t
	t.Helper()
	uk := lw.uk
	if data {
		ents, err := os.ReadDir(uk.dd)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if !strings.HasPrefix(e.Name(), "registry.db") {
				if err := os.RemoveAll(filepath.Join(uk.dd, e.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if uk.nested {
		uk.mountInstances()
	}
	if reg {
		lw.swapRegistry(nil)
	} else {
		lw.restart()
	}
}

// registryCopy is the target's registry as it is now, as the snapshot loop
// keeps it in the bucket. The returned func puts it back.
func (lw *landWorld) registryCopy() (putBack func()) {
	lw.t.Helper()
	file := filepath.Join(lw.t.TempDir(), "copy.db")
	if err := lw.uk.reg.SnapshotTo(file); err != nil {
		lw.t.Fatal(err)
	}
	return func() {
		lw.t.Helper()
		lw.swapRegistry(func(path string) {
			body, err := os.ReadFile(file)
			if err == nil {
				err = os.WriteFile(path, body, 0o600)
			}
			if err != nil {
				lw.t.Fatal(err)
			}
		})
	}
}

// migrateTarget runs the layout pass over the opened row, and returns the
// instance directory.
func (lw *landWorld) migrateTarget() string {
	lw.t.Helper()
	raw := lw.sw.migrate(lw.uk)
	rt := lw.uk.row(offHost)
	if err := lw.uk.reg.SetInstancePaths(offHost, rt.DBPath, rt.Socket, rt.DBPath, provision.NestedSocket(offHost)); err != nil {
		lw.t.Fatal(err)
	}
	return raw
}

// localDB is where the instance's database is on the target's disk.
func (lw *landWorld) localDB() string {
	if provision.NestedPaths(lw.uk.dd, *lw.uk.row(offHost)) {
		return filepath.Join(layout.RawInstanceDir(lw.uk.dd, offHost), offHost+".db")
	}
	return lw.uk.row(offHost).DBPath
}

// serveMore wakes the instance and writes rows 20 to 30, to the bucket too
// when replicate is set.
func (lw *landWorld) serveMore(replicate bool) {
	lw.t.Helper()
	if n := lw.wake(); n != 20 {
		lw.t.Fatalf("the first wake has %d rows, want the 20 the source had", n)
	}
	lw.sw.writeRows(lw.uk, lw.localDB(), 20, 30, false)
	if replicate {
		lw.replicate(lw.localDB())
	}
}

func (lw *landWorld) archiveThere() bool {
	lw.t.Helper()
	return len(lw.s3.current(lw.t, sealUK, moves.OfflineArchivePrefix(offHost, offID)+offlineArchiveSealed)) > 0
}

// lifted runs the source until the sealer reports lifted, with the archive
// gone.
func (lw *landWorld) lifted() {
	t := lw.t
	t.Helper()
	for range 3 {
		if err := lw.sourcePass(); err != nil {
			t.Fatal(err)
		}
	}
	if r := lw.wd.report(moves.OfflineRoleSealer, "ie-a"); r.Phase != moves.OfflinePhaseLifted || lw.archiveThere() {
		t.Fatalf("the sealer reports %s, archive there %v", r.Phase, lw.archiveThere())
	}
}

func TestATargetThatLosesItsDisks(t *testing.T) {
	opened := func(lw *landWorld) {
		lw.landAndOpen()
		lw.uk.tick()
		lw.requireOpened()
		if lw.uk.nested {
			lw.migrateTarget()
		}
	}
	crash := func(point string) func(lw *landWorld) {
		return func(lw *landWorld) {
			lw.landAndOpen()
			crashed := lw.crashAt(point)
			lw.uk.tick()
			if *crashed != 1 {
				lw.t.Fatal("fixture: not reached")
			}
		}
	}
	// want is whether the box reports the move opened, the rows the instance
	// has at its next wake, and whether the app's files are on the box.
	//
	// What the box did before a landing kept the archive until finish (run on
	// 5bccea5aa, over the same losses): it always reported opened, and the
	// instance had the same rows as here. The comment on each line is the one
	// thing that differs. "no files" is a move reported opened with the app's
	// files lost, and the archive already deleted.
	type want struct {
		opened bool
		rows   int
		files  bool
	}
	points := []struct {
		name  string
		reach func(lw *landWorld)
		// By what is lost: the registry, the data directory, both.
		reg, data, both want
	}{
		{"before the promotion", crash("offline-promoting"),
			want{true, 20, true}, want{true, 20, true}, want{true, 20, true}}, // both: no files
		{"between the promotion and the release", crash("offline-marked"),
			want{true, 20, true}, want{true, 20, true}, want{false, 20, false}}, // both: no files
		{"after open", opened,
			want{true, 20, true}, want{false, 20, false}, want{false, 20, false}}, // data, both: no files
		{"after open, with writes not yet replicated", func(lw *landWorld) { opened(lw); lw.serveMore(false) },
			want{true, 30, true}, want{false, 20, false}, want{false, 20, false}}, // data, both: no files
		{"after open, with the channel moved on", func(lw *landWorld) {
			opened(lw)
			lw.serveMore(true)
			lw.promote("v2")
			lw.stageLive("v2")
		}, want{true, 30, true}, want{false, 30, false}, want{false, 30, false}}, // data, both: no files
		{"after open, with a setting changed", func(lw *landWorld) {
			opened(lw)
			lw.serveMore(true)
			lw.bundle("shop-store-elsewhere")
		}, want{true, 30, true}, want{false, 30, false}, want{false, 30, false}}, // data, both: no files
		{"after finish is accepted", func(lw *landWorld) { opened(lw); lw.serveMore(true); lw.finishing() },
			want{true, 30, true}, want{true, 30, false}, want{true, 30, false}}, // the same
	}
	for _, p := range points {
		for _, lost := range []struct {
			name      string
			reg, data bool
			want      want
		}{{"the registry", true, false, p.reg}, {"the data directory", false, true, p.data}, {"both", true, true, p.both}} {
			for _, nested := range []bool{false, true} {
				box := map[bool]string{false: "flat", true: "nested"}[nested]
				t.Run(p.name+"/"+lost.name+"/"+box, func(t *testing.T) {
					lw := newLandWorld(t)
					// The box judges the record before it releases a row, as it
					// does in production with claims off.
					lw.wd.judge = provision.NewLifetimeJudge()
					lw.uk.nested = nested
					if nested {
						lw.uk.mountInstances()
					}
					lw.restart()
					p.reach(lw)
					_, promoted := lw.promoted()
					served := lw.uk.row(offHost).Status == "ready"
					before := lw.s3.current(t, sealUK, ownLoc())
					lw.lose(lost.reg, lost.data)
					for range 3 {
						lw.uk.reconcile()
						if _, now := lw.promoted(); !now && !registry.IsHold(lw.uk.row(offHost).Status) {
							t.Fatal("the row is ready with no promoted record")
						}
						lw.uk.pass()
						if served && len(lw.parked(moves.OfflineParkTargetBefore)) != 0 {
							t.Fatal("a box that has served parked its data")
						}
					}

					rt, r := lw.uk.row(offHost), lw.report()
					if rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
						t.Fatalf("the row is %+v, items %+v", rt, r.Items)
					}
					if got := r.Phase == moves.OfflinePhaseOpened; got != lost.want.opened {
						t.Fatalf("phase %s, want opened %v (%+v)", r.Phase, lost.want.opened, r.Items["row"])
					}
					if !lost.want.opened && r.Items["row"].Reason != notOpened {
						t.Fatalf("row %+v", r.Items["row"])
					}
					files := isDir(filepath.Join(lw.uk.dd, offHost)) || isDir(filepath.Join(layout.RawInstanceDir(lw.uk.dd, offHost), offHost))
					if files != lost.want.files {
						t.Fatalf("the app's files are there: %v", files)
					}
					if promoted {
						after := lw.s3.current(t, sealUK, ownLoc())
						for k, v := range before {
							if !strings.HasSuffix(k, "/lock.json") && !reflect.DeepEqual(after[k], v) {
								t.Fatalf("%s was changed or deleted after the location was promoted", k)
							}
						}
					}
					if n := lw.wake(); n != lost.want.rows {
						t.Fatalf("the wake has %d rows, want %d", n, lost.want.rows)
					}
					if !lost.want.opened {
						if !lw.archiveThere() {
							t.Fatal("the archive is gone")
						}
						return
					}
					if lw.state() == provision.OfflineOpen {
						lw.finishing()
					}
					lw.lifted()
				})
			}
		}
	}
}

// --- the registry goes back to before the release ------------------------------------

// removeRow is `carlos remove <host>` on the target: its one write. The
// offline move runbook rules it out while a move is open (15.3): the tests
// that call it show what the box does then, not what an operator should do. A
// held row is for an operator, with section 15.7.
func (lw *landWorld) removeRow() {
	lw.t.Helper()
	if err := lw.uk.reg.Delete(offHost); err != nil {
		lw.t.Fatal(err)
	}
}

// The row comes back held on a disk that has the only copy of the last ten
// rows. Nothing there is touched, finish is refused (the console wants an
// opened report; TestE2EARowHeldAgainWaitsForAPerson drives its door), until
// an operator has been through section 15.7 of the runbook. The end, where the
// row is removed, is outside the operating rule (removeRow).
func TestARowHeldAgainAfterItOpenedIsLeftForAPerson(t *testing.T) {
	for _, c := range []struct {
		name            string
		nested, migrate bool
		change, undo    func(lw *landWorld)
	}{
		{name: "the same label"},
		{name: "a changed label", change: func(lw *landWorld) { lw.uk.name = "uk-box-2"; lw.restart() }},
		{name: "a changed prefix", change: func(lw *landWorld) { lw.uk.w.cfg.OwnPrefix = "elsewhere" },
			undo: func(lw *landWorld) { lw.uk.w.cfg.OwnPrefix = sealPrefix }},
		{name: "a nested box after the layout pass", nested: true, migrate: true},
		{name: "a nested box before the layout pass", nested: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.wd.judge = provision.NewLifetimeJudge()
			lw.uk.nested = c.nested
			if c.nested {
				lw.uk.mountInstances()
			}
			lw.restart()
			lw.landAndOpen()
			putBack := lw.registryCopy()
			lw.uk.tick()
			lw.requireOpened()
			if c.migrate {
				lw.migrateTarget()
			}
			lw.serveMore(false)
			db := lw.localDB()
			putBack()
			if c.change != nil {
				c.change(lw)
			}
			before, location := tree(t, lw.uk.dd), lw.s3.current(t, sealUK, ownLoc())
			for range 3 {
				lw.uk.reconcile()
				err := lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
				if err == nil {
					t.Fatal("no error")
				}
				if rt := lw.uk.row(offHost); rt.Status != "landing" || rt.HoldOp != offID {
					t.Fatalf("the row is %+v", rt)
				}
				r := lw.wd.report(moves.OfflineRoleTarget, lw.uk.name)
				_, bad := r.ItemsOK(moves.OfflineOwnerLanding)
				if r.Phase != moves.OfflinePhaseFailed || !slices.Equal(bad, []string{"warm-cache"}) || r.Items["warm-cache"].Reason != "a path the target held for the host is still there" {
					t.Fatalf("phase %s, not OK %v: %+v", r.Phase, bad, r.Items["warm-cache"])
				}
			}
			if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, before) {
				t.Fatalf("the data directory was changed:\n%v\nwas\n%v", got, before)
			}
			if got := lw.s3.current(t, sealUK, ownLoc()); !reflect.DeepEqual(got, location) {
				t.Fatal("the location was changed")
			}

			// Not a way out for an operator (removeRow): what the box does with
			// a removed row. Where the files are still flat and the box mints
			// nested, they are put in the instance directory first, while the
			// held row keeps the instance down.
			if c.nested && !c.migrate {
				lw.filesIntoInstanceDir()
			}
			lw.removeRow()
			lw.uk.tick()
			if c.undo != nil {
				if rt := lw.uk.row(offHost); rt != nil {
					t.Fatalf("minted at another prefix: %+v", rt)
				}
				c.undo(lw)
				lw.uk.tick()
			}
			if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" || provision.NestedPaths(lw.uk.dd, *rt) != c.nested {
				t.Fatalf("after the row was removed: %+v", rt)
			}
			if r := lw.wd.report(moves.OfflineRoleTarget, lw.uk.name); r.Phase != moves.OfflinePhaseOpened {
				t.Fatalf("phase %s", r.Phase)
			}
			if !c.nested || c.migrate {
				if lw.localDB() != db {
					t.Fatalf("the database was at %s, the row's is at %s", db, lw.localDB())
				}
			}
			if n := lw.wake(); n != 30 {
				t.Fatalf("the wake has %d rows, want the 30 on this disk", n)
			}
		})
	}
}

// The registry goes back to before the release while the marker still says
// placed: the agent stopped, or could not write opened, and the app served
// ten rows that are only on this disk. The row opens again over them, and
// nothing on the disk is moved.
func TestADiskMarkedPlacedIsNeverLandedOnAgain(t *testing.T) {
	stop := func(lw *landWorld) {
		crashed := lw.crashAt("offline-released")
		lw.uk.tick()
		if *crashed != 1 {
			lw.t.Fatal("fixture: not reached")
		}
	}
	unwritten := func(lw *landWorld) {
		dir := filepath.Dir(placedMarker(lw.uk.dd, offHost, offID))
		real := syncMarkerDir
		lw.t.Cleanup(func() { syncMarkerDir = real })
		// After the first sync of placed, the directory takes no new file.
		syncMarkerDir = func(d string) error {
			if err := real(d); err != nil {
				return err
			}
			return os.Chmod(dir, 0o500)
		}
		lw.uk.tick()
		syncMarkerDir = real
		if err := os.Chmod(dir, 0o700); err != nil {
			lw.t.Fatal(err)
		}
	}
	for name, reach := range map[string]func(lw *landWorld){"the agent stopped": stop, "opened could not be written": unwritten} {
		for _, migrated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the layout pass ran %v", name, migrated), func(t *testing.T) {
				lw := newLandWorld(t)
				lw.wd.judge = provision.NewLifetimeJudge()
				lw.uk.nested = migrated
				if migrated {
					lw.uk.mountInstances()
				}
				lw.restart()
				lw.landAndOpen()
				putBack := lw.registryCopy()
				reach(lw)
				if mark, err := readPlacedMarker(lw.uk.dd, offHost, offID); mark != markPlaced || err != nil || lw.uk.row(offHost).Status != "ready" {
					t.Fatalf("fixture: the marker says %q (%v), row %+v", mark, err, lw.uk.row(offHost))
				}
				if migrated {
					lw.migrateTarget()
				}
				lw.serveMore(false)
				db := lw.localDB()
				putBack()
				for range 2 {
					lw.uk.tick()
				}
				if parked := lw.parked(moves.OfflineParkTargetBefore); len(parked) != 0 {
					t.Fatalf("parked %v", keysOf(parked))
				}
				if n := countRows(t, db); n != 30 {
					t.Fatalf("%d rows at %s, want 30", n, db)
				}
				if !migrated {
					lw.requireOpened()
				} else {
					// The held row's path is not where the database is. That is
					// for an operator, with section 15.7 of the runbook. The
					// removal only shows that the rows are all there (removeRow).
					r := lw.report()
					if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || r.Phase != moves.OfflinePhaseFailed || r.Items["warm-cache"].Reason != pathStillThere {
						t.Fatalf("row %+v, phase %s, %+v", rt, r.Phase, r.Items["warm-cache"])
					}
					lw.removeRow()
					lw.uk.tick()
				}
				if n := lw.wake(); n != 30 {
					t.Fatalf("the wake has %d rows, want 30", n)
				}
			})
		}
	}
}

// A disk marked placed whose row is still held opens only against the
// location that was filled, and only once the record says so.
func TestADiskMarkedPlacedOpensOnlyTheLocationThatWasFilled(t *testing.T) {
	key := moves.OfflinePromotedKey(offHost, offID)
	for name, c := range map[string]struct{ wrong, right func(lw *landWorld) }{
		"another location": {
			func(lw *landWorld) { lw.uk.w.cfg.OwnPrefix = "elsewhere" },
			func(lw *landWorld) { lw.uk.w.cfg.OwnPrefix = sealPrefix },
		},
		"an unreadable record": {
			func(lw *landWorld) { lw.wd.s = &blindStore{Store: lw.wd.s, key: key} },
			func(lw *landWorld) { lw.wd.s = lw.wd.s.(*blindStore).Store },
		},
		"no record": {
			func(lw *landWorld) {
				if err := lw.wd.s.Delete(context.Background(), key); err != nil {
					lw.t.Fatal(err)
				}
				if _, ok := lw.promoted(); ok {
					lw.t.Fatal("fixture: the record is still there")
				}
			},
			func(lw *landWorld) { lw.putPromoted(lw.promotedHere()) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			crashed := lw.crashAt("offline-marked")
			lw.uk.tick()
			if *crashed != 1 {
				t.Fatal("fixture: not reached")
			}
			lw.restart()
			c.wrong(lw)
			before := tree(t, lw.uk.dd)
			for range 2 {
				err := lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
				if !registry.IsHold(lw.uk.row(offHost).Status) {
					rows, fresh := lw.wakeAny()
					t.Fatalf("opened: the wake has %d rows, an empty start %v", rows, fresh)
				}
				if err == nil {
					t.Fatal("no error")
				}
				r := lw.report()
				_, bad := r.ItemsOK(moves.OfflineOwnerLanding)
				if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || r.Phase != moves.OfflinePhaseLanded || !slices.Equal(bad, []string{"db"}) || r.Items["db"].Reason != "the staged replica could not be verified this pass" {
					t.Fatalf("row %+v, phase %s, not OK %v", rt, r.Phase, bad)
				}
			}
			if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, before) {
				t.Fatal("the data directory was changed")
			}
			c.right(lw)
			lw.uk.tick()
			lw.requireOpened()
			if n := lw.wake(); n != 20 {
				t.Fatalf("the wake has %d rows, want 20", n)
			}
		})
	}
}

// The wake helper goes where the target's worker points, so a test that
// changes the worker's prefix sees the wake that box would make: here the
// other prefix has another database, and the disk has none.
func TestAWakeReadsTheWorkersOwnPrefix(t *testing.T) {
	const other = "elsewhere"
	lw := newLandWorld(t)
	lw.landAndOpen()
	lw.uk.tick()
	lw.requireOpened()
	db := filepath.Join(t.TempDir(), offHost+".db")
	lw.sw.writeRows(lw.uk, db, 0, 5, false)
	lw.replicateTo(db, activator.HibernatePrefix(other, offHost)+"/")
	for _, c := range []struct {
		prefix string
		rows   int
	}{{other, 5}, {sealPrefix, 20}} {
		for _, p := range dbArtifacts(lw.localDB()) {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
		lw.uk.w.cfg.OwnPrefix = c.prefix
		if n := lw.wake(); n != c.rows {
			t.Fatalf("the wake with prefix %q has %d rows, want %d", c.prefix, n, c.rows)
		}
	}
}

// The other way round from the migrated case above: the held row is nested,
// and the database that open put in place is at the flat path. A release would
// wake the instance on a path with no file. Nothing on the disk is changed,
// and the row opens once the files are where the row says.
func TestANestedHeldRowIsNotReleasedOverAFlatDatabase(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	crashed := lw.crashAt("offline-marked")
	lw.uk.tick()
	flat := provision.DefaultDBPath(lw.uk.dd, offHost)
	rt := lw.uk.row(offHost)
	if *crashed != 1 || rt.DBPath != flat || countRows(t, flat) != 20 {
		t.Fatalf("fixture: crashed %d, row %+v", *crashed, rt)
	}
	lw.uk.nested = true
	lw.uk.mountInstances()
	if err := lw.uk.reg.SetInstancePaths(offHost, rt.DBPath, rt.Socket, provision.NestedDBPath(lw.uk.dd, offHost), provision.NestedSocket(offHost)); err != nil {
		t.Fatal(err)
	}
	lw.restart()
	before := tree(t, lw.uk.dd)
	for range 2 {
		err := lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
		rt, r := lw.uk.row(offHost), lw.report()
		if !registry.IsHold(rt.Status) || r.Phase != moves.OfflinePhaseFailed || r.Items["warm-cache"].Reason != pathStillThere {
			t.Fatalf("row %+v, phase %s, %+v", rt, r.Phase, r.Items["warm-cache"])
		}
		if err == nil {
			t.Fatal("no error")
		}
	}
	if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, before) {
		t.Fatal("the data directory was changed")
	}
	if n := countRows(t, flat); n != 20 {
		t.Fatalf("%d rows at %s, want 20", n, flat)
	}
	lw.filesIntoInstanceDir()
	lw.uk.tick()
	if rt, r := lw.uk.row(offHost), lw.report(); rt.Status != "ready" || rt.HoldOp != "" || r.Phase != moves.OfflinePhaseOpened {
		t.Fatalf("row %+v, phase %s", rt, r.Phase)
	}
	if n := countRows(t, lw.localDB()); n != 20 {
		t.Fatalf("%d rows at %s, want 20", n, lw.localDB())
	}
}

// filesIntoInstanceDir is the operator's step for flat files on a box that
// mints nested: each of these names, where it is there, from the data
// directory into <data>/.instances/<host>/. They are the names the layout
// pass moves.
func (lw *landWorld) filesIntoInstanceDir() {
	t := lw.t
	t.Helper()
	raw := layout.RawInstanceDir(lw.uk.dd, offHost)
	if err := os.MkdirAll(raw, 0o755); err != nil {
		t.Fatal(err)
	}
	names := []string{offHost, offHost + ".env", offHost + ".config.env", offHost + "-sidecar.env", offHost + instancekey.AdoptionSuffix}
	for _, p := range dbArtifacts(provision.DefaultDBPath(lw.uk.dd, offHost)) {
		names = append(names, filepath.Base(p))
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(lw.uk.dd, name), filepath.Join(raw, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	for name := range tree(t, lw.uk.dd) {
		if strings.HasPrefix(name, offHost) || strings.HasPrefix(name, ".activator-") {
			t.Fatalf("%s is left in the data directory", name)
		}
	}
}

// The same on a move that is finishing or cleared: the target has no step
// there, so nothing changes. That too is for an operator, with section 15.7 of
// the runbook. The removal shows what the box does, and is outside the
// operating rule (removeRow).
func TestARowHeldAgainAfterOpenIsBroughtBackByRemovingIt(t *testing.T) {
	for _, cleared := range []bool{false, true} {
		t.Run(fmt.Sprintf("cleared %v", cleared), func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			putBack := lw.registryCopy()
			lw.uk.tick()
			lw.requireOpened()
			lw.finishing()
			if cleared {
				lw.lifted()
				lw.wd.move(provision.OfflineFinish(offID, lw.wd.clock()))
			}
			lw.serveMore(false)
			putBack()
			for range 3 {
				lw.uk.tick()
			}
			if rt := lw.uk.row(offHost); rt == nil || rt.Status != "landing" || len(lw.parked(moves.OfflineParkTargetBefore)) != 0 {
				t.Fatalf("row %+v, parked %v", rt, lw.parked(moves.OfflineParkTargetBefore))
			}
			lw.removeRow()
			lw.uk.tick()
			if n := lw.wake(); n != 30 {
				t.Fatalf("the wake has %d rows, want 30", n)
			}
		})
	}
}

// The two waits that need a person, through the console's own finish door,
// up to a finished move. The held row is for an operator, with section 15.7 of
// the runbook; the test removes it only to end the move (removeRow).
func e2eFinishRefused(w *e2eWorld) {
	w.t.Helper()
	w.requireRefused("finish", "this move is offline-open. run carlos move offline status --host "+offHost+" to see what it waits for")
}

func TestE2EARowHeldAgainWaitsForAPerson(t *testing.T) {
	w := newE2EWorld(t, landOpts{})
	w.begin()
	w.seal()
	w.flipAndLand()
	putBack := w.registryCopy()
	w.open()
	if n := w.wake(); n != w.rows {
		t.Fatalf("the first wake has %d rows, want %d", n, w.rows)
	}
	w.sw.writeRows(w.uk, w.localDB(), w.rows, w.rows+10, false)
	putBack()
	for range 2 {
		w.tickAll()
	}
	e2eFinishRefused(w)
	w.removeRow()
	w.tickAll()
	w.finish("done")
	if n := w.wake(); n != w.rows+10 {
		t.Fatalf("the wake has %d rows, want %d", n, w.rows+10)
	}
}

// A target whose data directory was lost after open, and whose instance was
// woken on the new disk since. The operator does section 15.2 of the runbook,
// in its order: copy the app's files and env file from where the source parked
// them, settle what was there already, prove what the move filled and look at
// the database, and only then write the marker. The copy, the comparison and
// the marker are the runbook's commands.
func TestE2EFilesPutBackByHandFinishTheMove(t *testing.T) {
	short := offHost
	t.Cleanup(func() { offHost = short })
	const long = "a-shop-with-a-rather-long-name.example.com"
	if provision.InstanceID(long) == long {
		t.Fatal("fixture: the long hostname is its own directory name")
	}
	for _, host := range []string{short, long} {
		for _, layouts := range [][2]string{{"flat", "flat"}, {"flat", "nested"}, {"nested", "flat"}, {"nested", "nested"}} {
			source, target := layouts[0], layouts[1]
			if host == long && layouts != [2]string{"flat", "nested"} {
				continue
			}
			t.Run(source+" to "+target+" "+host, func(t *testing.T) {
				offHost = host
				w := newE2EWorld(t, landOpts{nested: source == "nested"})
				want := tree(t, w.srcFiles)
				env, err := os.ReadFile(w.srcEnv)
				if err != nil {
					t.Fatal(err)
				}
				w.uk.nested = target == "nested"
				w.begin()
				w.seal()
				w.flipAndLand()
				w.open()
				w.lose(true, true)
				w.tickAll()
				if r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, "uk-box"); r.Items["row"].Reason != notOpened {
					t.Fatalf("phase %s, row %+v", r.Phase, r.Items["row"])
				}
				e2eFinishRefused(w)

				// The new disk is in use: the database is back from its
				// location, and the app has made a file under a name that the
				// parked files have too.
				if n := w.wake(); n != w.rows {
					t.Fatalf("the wake on the new disk has %d rows, want %d", n, w.rows)
				}
				parked, to := filepath.Join(w.ie.dd, ".offline-moves", offHost, w.id, "source"), w.uk.dd
				if source == "nested" {
					parked = filepath.Join(parked, "instance")
				}
				if target == "nested" {
					to = filepath.Join(to, ".instances", provision.InstanceID(offHost))
				}
				const newer = "made on the new disk"
				from, twice := filepath.Join(t.TempDir(), "from-source"), filepath.Join(offHost, "uploads", "a.png")
				writeFile(t, filepath.Join(to, twice), newer)

				// Step 3: copy without replacing, and list what was kept.
				run := func(line string, args ...string) string {
					t.Helper()
					cmd := exec.Command("sh", append([]string{"-c", line, "sh"}, args...)...)
					cmd.Env = append(os.Environ(), "LC_ALL=C")
					// Some versions of cp warn about -n on stderr, so only
					// stdout is the answer.
					var stderr strings.Builder
					cmd.Stderr = &stderr
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("%s %q: %v\n%s%s\nin the park directory: %v", line, args, err, out, stderr.String(), keysOf(tree(t, parked)))
					}
					return string(out)
				}
				run(`mkdir "$1" && cp -a "$2" "$3" "$1/"`, from, filepath.Join(parked, offHost), filepath.Join(parked, offHost+".env"))
				run(`mkdir -p "$1"`, to)
				left := run(`cp -a -n "$1/$3" "$1/$3.env" "$2/"
diff -rq --no-dereference "$1" "$2" | grep -v -F "Only in $2"`, from, to, offHost)
				if want := fmt.Sprintf("Files %s and %s differ\n", filepath.Join(from, twice), filepath.Join(to, twice)); left != want {
					t.Fatalf("left over: %q, want %q", left, want)
				}
				if got, err := os.ReadFile(filepath.Join(to, twice)); err != nil || string(got) != newer {
					t.Fatalf("the file that was there is %q (%v)", got, err)
				}
				// It is settled by keeping the new disk's file.

				// Step 4: the move filled this box's location, and the row's
				// database is the move's.
				raw, _, err := w.rs.Get(context.Background(), moves.OfflinePromotedKey(offHost, w.id))
				if err != nil {
					t.Fatal(err)
				}
				var filled moves.OfflinePromoted
				if err := json.Unmarshal(raw, &filled); err != nil {
					t.Fatal(err)
				}
				if cfg := w.uk.w.cfg; filled.Op != w.id || filled.Host != offHost || filled.Bucket != cfg.OwnBucket || filled.Location != activator.HibernatePrefix(cfg.OwnPrefix, offHost) {
					t.Fatalf("the move filled another place than this box's: %+v", filled)
				}
				db := w.uk.row(offHost).DBPath
				if err := lease.CheckDB(db); err != nil {
					t.Fatal(err)
				}
				w.requireRows(db, "the row's database")
				w.requireRows(filepath.Join(to, offHost+".db"), "the database beside the files")

				// Step 5: nothing has said yet that this disk has everything.
				mark := filepath.Join(w.uk.dd, ".offline-moves", offHost, w.id, "target")
				if lexists(filepath.Join(mark, "placed")) {
					t.Fatal("marked before the operator did it")
				}
				w.tickAll()
				e2eFinishRefused(w)
				run(`mkdir -p -m 700 "$1" && echo opened > "$1/placed"`, mark)
				w.tickAll()
				w.finish("done")
				if rt := w.uk.row(offHost); provision.NestedPaths(w.uk.dd, *rt) != w.uk.nested {
					t.Fatalf("fixture: the row is %+v", rt)
				}
				if got, err := os.ReadFile(filepath.Join(to, twice)); err != nil || string(got) != newer {
					t.Fatalf("the file that was there is %q (%v)", got, err)
				}
				got := tree(t, filepath.Join(to, offHost))
				delete(got, filepath.Join("uploads", "a.png"))
				delete(want, filepath.Join("uploads", "a.png"))
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("the files are %v, want %v", got, want)
				}
				if got, err := os.ReadFile(filepath.Join(to, offHost+".env")); err != nil || string(got) != string(env) {
					t.Fatalf("the env file is %q (%v)", got, err)
				}
				if n := w.wake(); n != w.rows {
					t.Fatalf("the wake has %d rows, want %d", n, w.rows)
				}
			})
		}
	}
}

// --- the marker ---------------------------------------------------------------------

// An agent that stops on either side of the release needs nobody.
func TestAnAgentThatStopsAroundTheReleaseOpensByItself(t *testing.T) {
	for _, point := range []string{"offline-marked", "offline-released"} {
		t.Run(point, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			crashed := lw.crashAt(point)
			lw.uk.tick()
			if got, err := readPlacedMarker(lw.uk.dd, offHost, offID); *crashed != 1 || got != markPlaced || err != nil {
				t.Fatalf("fixture: crashed %d, the marker says %q (%v)", *crashed, got, err)
			}
			if lw.report().Phase == moves.OfflinePhaseOpened {
				t.Fatal("reported before the marker said opened")
			}
			lw.restart()
			lw.uk.tick()
			lw.requireOpened()
			if got, err := readPlacedMarker(lw.uk.dd, offHost, offID); got != markOpened || err != nil {
				t.Fatalf("the marker says %q (%v)", got, err)
			}
			// The database that open put in place is still the one there.
			if parked := lw.parked(moves.OfflineParkTargetBefore); len(parked) != 0 || !lexists(lw.localDB()) {
				t.Fatalf("parked %v", keysOf(parked))
			}
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
		})
	}
}

// registrySQL runs stmt on the target's registry, from outside the agent.
func (lw *landWorld) registrySQL(stmt string, args ...any) {
	lw.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(lw.uk.dd, "registry.db"))
	if err == nil {
		_, err = db.Exec(stmt, args...)
		err = errors.Join(err, db.Close())
	}
	if err != nil {
		lw.t.Fatal(err)
	}
}

// generation is the last fence generation the target's registry handed out,
// 0 for none: each synced commit before a marker takes one.
func (lw *landWorld) generation() (last int64) {
	lw.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(lw.uk.dd, "registry.db"))
	if err != nil {
		lw.t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT coalesce(max(last), 0) FROM fence_generation`).Scan(&last); err != nil {
		lw.t.Fatal(err)
	}
	return last
}

// The registry's own writes are not synced one by one and the marker is, so a
// power cut could keep the marker and lose the timers. The synced commit comes
// after all three of them are in and before there is a marker.
func TestTheRegistryIsOnDiskBeforeTheMarker(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	// Undone, so that the opening pass is the one that writes them.
	if err := errors.Join(lw.uk.reg.ReplaceTimers(offHost, nil), lw.uk.reg.SetNextDue(offHost, 5), lw.uk.reg.SetReplication(offHost, registry.ReplicationDaily)); err != nil {
		t.Fatal(err)
	}
	lw.registrySQL(fmt.Sprintf(`CREATE TRIGGER after_the_writes BEFORE INSERT ON fence_generation WHEN
  (SELECT synchronous FROM pragma_synchronous) != 2 OR
  (SELECT count(*) FROM timers WHERE host = '%[1]s') < 2 OR
  NOT EXISTS (SELECT 1 FROM routes WHERE host = '%[1]s' AND hold_op = '%[2]s' AND next_due = %[3]d AND replication = '%[4]s')
BEGIN SELECT RAISE(ABORT, 'too early, or not at FULL'); END`, offHost, offID, lw.seal.NextDue, lw.seal.Replication))
	before, atMarker := lw.generation(), int64(-1)
	real := syncMarkerDir
	t.Cleanup(func() { syncMarkerDir = real })
	syncMarkerDir = func(d string) error {
		if atMarker < 0 {
			atMarker = lw.generation()
		}
		return real(d)
	}
	lw.uk.tick()
	lw.requireOpened()
	if atMarker <= before {
		t.Fatalf("the marker was written before the registry was synced: generation %d, before the pass %d", atMarker, before)
	}
}

// Without the synced commit there is no marker and no release, and the next
// pass makes it again. So it is on a disk that is marked already.
func TestARegistryThatDoesNotSyncStopsTheOpen(t *testing.T) {
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked already %v", marked), func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			want := ""
			if marked {
				want = markPlaced
				crashed := lw.crashAt("offline-marked")
				lw.uk.tick()
				if *crashed != 1 {
					t.Fatal("fixture: not reached")
				}
				lw.restart()
			}
			lw.registrySQL(`CREATE TRIGGER no_sync BEFORE INSERT ON fence_generation BEGIN SELECT RAISE(ABORT, 'injected'); END`)
			for range 2 {
				err := lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
				if err == nil || !strings.Contains(err.Error(), "injected") {
					t.Fatalf("the pass ended with %v", err)
				}
				if mark, err := readPlacedMarker(lw.uk.dd, offHost, offID); mark != want || err != nil {
					t.Fatalf("the marker says %q (%v), want %q", mark, err, want)
				}
				if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || lw.report().Phase == moves.OfflinePhaseOpened {
					t.Fatalf("row %+v, phase %s", rt, lw.report().Phase)
				}
			}
			lw.registrySQL(`DROP TRIGGER no_sync`)
			lw.uk.tick()
			lw.requireOpened()
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
		})
	}
}

// The converger goes on writing a held row's declared schedules, so between
// the marker and the release the timers may stop being the seal's. That is no
// reason to refuse: the row opens, with what the converger wrote.
func TestAConvergePassBetweenTheMarkerAndTheReleaseStillOpens(t *testing.T) {
	for _, run := range []bool{false, true} {
		t.Run(fmt.Sprintf("a run signal %v", run), func(t *testing.T) {
			ctx := context.Background()
			lw := newLandWorld(t)
			sd := newScheduleDeps(lw.uk.reg, lw.wd.s, nil, nil, lw.uk.dd)
			armScheduleHolds(sd, armedHoldView())
			declare := func(every string) {
				t.Helper()
				_, err := schedule.UpsertSchedule(ctx, lw.wd.s, lw.sw.acct, "app", schedule.Schedule{Name: "sync", Every: every, Path: "/jobs/sync"}, time.Now())
				if err := errors.Join(err, sd.conv.Pass(ctx)); err != nil {
					t.Fatal(err)
				}
			}
			lw.landAndOpen()
			crashed := lw.crashAt("offline-marked")
			lw.uk.tick()
			if *crashed != 1 || !registry.IsHold(lw.uk.row(offHost).Status) {
				t.Fatal("fixture: not reached")
			}
			declare("6h")
			before, err := lw.uk.reg.GetTimer(offHost, "sync")
			if err != nil {
				t.Fatal(err)
			}
			if run {
				if err := errors.Join(schedule.TouchRun(ctx, lw.wd.s, lw.sw.acct, "app", "sync", time.Now()), sd.conv.Pass(ctx)); err != nil {
					t.Fatal(err)
				}
			} else {
				declare("12h")
			}
			wrote, err := lw.uk.reg.GetTimer(offHost, "sync")
			if err != nil || wrote.Registration == before.Registration || !registry.IsHold(lw.uk.row(offHost).Status) {
				t.Fatalf("fixture: %+v then %+v (%v), row %+v", before, wrote, err, lw.uk.row(offHost))
			}
			lw.restart()
			lw.uk.tick()
			lw.requireOpened()
			if after, err := lw.uk.reg.GetTimer(offHost, "sync"); err != nil || !reflect.DeepEqual(after, wrote) {
				t.Fatalf("the open changed the timer: %+v, was %+v (%v)", after, wrote, err)
			}
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
		})
	}
}

// readHook runs do once, inside the first read of key.
type readHook struct {
	release.Store
	key string
	do  func()
}

func (s *readHook) Get(ctx context.Context, key string) ([]byte, string, error) {
	if do := s.do; key == s.key && do != nil {
		s.do = nil
		do()
	}
	return s.Store.Get(ctx, key)
}

// A converge pass that listed its routes before the move arrived ends after
// the marker, with the release still to come. The retry does not put the
// timers back, so the pass must leave them: the app's once-timer from the seal
// has no other copy on this box.
func TestALateConvergePassLeavesAMarkedMovesTimers(t *testing.T) {
	ctx := context.Background()
	lw := newLandWorld(t)
	const gone = "gone.example.com"
	if err := errors.Join(
		lw.uk.reg.Upsert(registry.Route{Host: "other.example.com", Kind: "instance", Account: lw.sw.acct, App: "other", Status: "ready"}),
		lw.uk.reg.UpsertTimer(registry.Timer{Host: gone, Name: "reminder", Kind: schedule.KindOnce, Spec: "at 1800000200", Path: "/r", NextAt: 1_800_000_200}),
	); err != nil {
		t.Fatal(err)
	}
	var sealed *registry.Timer
	hook := &readHook{Store: lw.wd.s, key: schedule.DeclarationKey(lw.sw.acct, "other"), do: func() {
		lw.landAndOpen()
		lw.uk.w.cfg.RefreshBuildState = func(context.Context, string) error { return errors.New("injected") }
		lw.uk.tick()
		mark, err := readPlacedMarker(lw.uk.dd, offHost, offID)
		if rt := lw.uk.row(offHost); err != nil || mark != markPlaced || rt == nil || !registry.IsHold(rt.Status) {
			t.Fatalf("fixture: the marker says %q (%v), row %+v", mark, err, rt)
		}
		if sealed, err = lw.uk.reg.GetTimer(offHost, "reminder"); err != nil || sealed.NextAt == 0 {
			t.Fatalf("fixture: the seal's once-timer is %+v (%v)", sealed, err)
		}
	}}
	sd := newScheduleDeps(lw.uk.reg, hook, nil, nil, lw.uk.dd)
	armScheduleHolds(sd, armedHoldView())
	if err := sd.conv.Pass(ctx); err != nil || sealed == nil {
		t.Fatalf("the pass: %v, the move arrived %v", err, sealed != nil)
	}
	if _, err := lw.uk.reg.GetTimer(gone, "reminder"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture: the pass did not prune: %v", err)
	}
	lw.restart()
	lw.uk.tick()
	lw.requireOpened()
	if got, err := lw.uk.reg.GetTimer(offHost, "reminder"); err != nil || !reflect.DeepEqual(got, sealed) {
		t.Fatalf("the once-timer is %+v (%v), the seal's is %+v", got, err, sealed)
	}
}

// A sync that failed is made again before the box goes on, for either word.
func TestAFailedMarkerSyncIsMadeAgain(t *testing.T) {
	for _, mark := range []string{markPlaced, markOpened} {
		t.Run(mark, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			real, failed, synced, held := syncMarkerDir, false, 0, false
			t.Cleanup(func() { syncMarkerDir = real })
			syncMarkerDir = func(d string) error {
				if got, _ := readPlacedMarker(lw.uk.dd, offHost, offID); got == mark && !failed {
					failed = true
					return errors.New("injected")
				}
				if failed {
					synced++
					held = held || registry.IsHold(lw.uk.row(offHost).Status)
				}
				return real(d)
			}
			lw.uk.tick()
			if rt := lw.uk.row(offHost); !failed || registry.IsHold(rt.Status) != (mark == markPlaced) {
				t.Fatalf("failed %v, row %+v", failed, rt)
			}
			if lw.report().Phase == moves.OfflinePhaseOpened || synced != 0 {
				t.Fatalf("went on past the failed sync: phase %s", lw.report().Phase)
			}
			lw.uk.tick()
			lw.requireOpened()
			if synced == 0 || held != (mark == markPlaced) {
				t.Fatalf("synced %d times again, before the release %v", synced, held)
			}
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
			// Once reported, a pass writes no marker.
			synced = 0
			lw.uk.tick()
			if synced != 0 {
				t.Fatal("the marker is written on every pass")
			}
		})
	}
}

// A marker that cannot be read, or that says something else, is never taken
// for none: that would land the move over a disk that has served.
func TestAMarkerTheBoxCannotReadLandsNothing(t *testing.T) {
	marker := func(lw *landWorld) string { return placedMarker(lw.uk.dd, offHost, offID) }
	for name, spoil := range map[string]func(t *testing.T, lw *landWorld){
		"another word": func(t *testing.T, lw *landWorld) { writeFile(t, marker(lw), offID+"\n") },
		"empty":        func(t *testing.T, lw *landWorld) { writeFile(t, marker(lw), "") },
		"a fifo": func(t *testing.T, lw *landWorld) {
			if err := errors.Join(os.Remove(marker(lw)), syscall.Mkfifo(marker(lw), 0o600)); err != nil {
				t.Fatal(err)
			}
		},
		"a link": func(t *testing.T, lw *landWorld) {
			if err := errors.Join(os.Remove(marker(lw)), os.Symlink("nowhere", marker(lw))); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			putBack := lw.registryCopy()
			lw.uk.tick()
			lw.requireOpened()
			lw.serveMore(false)
			spoil(t, lw)
			step := func() error {
				return lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
			}
			if err := step(); err == nil || lw.uk.row(offHost).Status != "ready" {
				t.Fatalf("a ready row: %v, %+v", err, lw.uk.row(offHost))
			}
			putBack()
			db := lw.localDB()
			if err := step(); err == nil || lw.report().Phase != moves.OfflinePhaseFailed {
				t.Fatalf("a held row: %v, phase %s", err, lw.report().Phase)
			}
			if items := lw.report().Items; len(items) != 1 || items["warm-cache"].Reason != pathStillThere {
				t.Fatalf("a box that cannot tell reports %+v", items)
			}
			if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || len(lw.parked(moves.OfflineParkTargetBefore)) != 0 || countRows(t, db) != 30 {
				t.Fatalf("row %+v, parked %v", rt, lw.parked(moves.OfflineParkTargetBefore))
			}
		})
	}
}

// --- finish --------------------------------------------------------------------------

// failPut fails the first write of key whose body holds want.
type failPut struct {
	release.Store
	key, want string
	failed    bool
}

func (s *failPut) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if key == s.key && strings.Contains(string(body), s.want) && !s.failed {
		s.failed = true
		return "", errors.New("injected")
	}
	return s.Store.Put(ctx, key, body, etag)
}

// The archive is deleted, the sealer cannot say so, and the target is lost
// before it tries again. The move still finishes.
func TestFinishCompletesWhenTheLiftedReportFailsAndTheTargetIsLost(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	lw.uk.tick()
	lw.serveMore(true)
	lw.finishing()
	fs := &failPut{Store: lw.wd.s, key: moves.OfflineReportKey(offHost, offID, moves.OfflineRoleSealer, "ie-a"), want: `"lifted"`}
	lw.wd.s = fs
	for i := 0; i < 3 && !fs.failed; i++ {
		_ = lw.sourcePass()
	}
	if !fs.failed || lw.archiveThere() {
		t.Fatalf("fixture: the report failed %v, archive there %v", fs.failed, lw.archiveThere())
	}
	lw.lose(true, true)
	lw.uk.tick()
	lw.lifted()
	if n := lw.wake(); n != 30 {
		t.Fatalf("the wake has %d rows, want the 30 replicated", n)
	}
}

// --- what the listing alone condemns ---------------------------------------------

func TestLandingFailsWhenTheSealedTransactionIsNotThere(t *testing.T) {
	lw := newLandWorld(t)
	var newest string
	for rel := range lw.seal.Staged {
		if strings.HasSuffix(rel, ".ltx") && filepath.Base(rel) > filepath.Base(newest) {
			newest = rel
		}
	}
	// Every file but the newest: the replica ends where the seal says, and
	// nothing leads there.
	for rel := range lw.seal.Staged {
		if strings.HasSuffix(rel, ".ltx") && rel != newest {
			lw.s3.f.BareDelete(sealUK, stagedLoc()+rel)
		}
	}
	if strings.HasPrefix(filepath.Base(newest), "0000000000000001-") {
		body, _ := lw.s3.f.Current(sealUK, stagedLoc()+newest)
		lw.s3.f.BareDelete(sealUK, stagedLoc()+newest)
		lw.s3.f.Put(sealUK, stagedLoc()+"0000/"+fmt.Sprintf("%016x-%016x.ltx", lw.seal.FinalTXID, lw.seal.FinalTXID), body)
	}
	lw.reseal()
	lw.flipAndLand(1)
	if r := lw.report(); r.Phase != moves.OfflinePhaseFailed || r.Items["db"].Reason != "the staged replica does not restore clean" {
		t.Fatalf("phase %s, db %+v", r.Phase, r.Items["db"])
	}
}

// --- the promoted record names the place it filled ---------------------------------

// A box built again with another hibernate prefix would look in a location the
// move never filled, and one that cannot read the record cannot tell. Neither
// mints a row, held or ready, until the answer is there.
func TestALostRowIsNotMintedWithoutAnAnswer(t *testing.T) {
	for name, c := range map[string]struct{ wrong, right func(lw *landWorld) }{
		"another location": {
			func(lw *landWorld) { lw.uk.w.cfg.OwnPrefix = "elsewhere" },
			func(lw *landWorld) { lw.uk.w.cfg.OwnPrefix = sealPrefix },
		},
		"an unreadable record": {
			func(lw *landWorld) {
				lw.wd.s = &blindStore{Store: lw.wd.s, key: moves.OfflinePromotedKey(offHost, offID)}
			},
			func(lw *landWorld) { lw.wd.s = lw.wd.s.(*blindStore).Store },
		},
	} {
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			lw.uk.tick()
			lw.serve()
			lw.lose(true, false)
			c.wrong(lw)
			before := tree(t, lw.uk.dd)
			for range 3 {
				lw.uk.tick()
			}
			if rt := lw.uk.row(offHost); rt != nil {
				t.Fatalf("minted %+v", rt)
			}
			if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, before) {
				t.Fatal("the data directory was changed")
			}
			if got := lw.s3.current(t, sealUK, activator.HibernatePrefix("elsewhere", offHost)); len(got) != 0 {
				t.Fatalf("written elsewhere: %v", keysOf(got))
			}
			c.right(lw)
			lw.uk.tick()
			lw.requireOpened()
			if n := lw.wake(); n != 30 {
				t.Fatalf("the wake has %d rows, want 30", n)
			}
		})
	}
}

// promotedHere is the record this box's own pass would write.
func (lw *landWorld) promotedHere() moves.OfflinePromoted {
	return moves.OfflinePromoted{V: moves.OfflinePromotedVersion, Op: offID, Host: offHost, Box: "uk-box",
		Bucket: sealUK, Location: strings.TrimSuffix(ownLoc(), "/"), FinalTXID: lw.seal.FinalTXID, At: lw.wd.clock()}
}

func (lw *landWorld) putPromoted(p moves.OfflinePromoted) {
	if _, _, err := putOfflineCreateOnly(context.Background(), lw.wd.s, moves.OfflinePromotedKey(offHost, offID), mustJSON(lw.t, p)); err != nil {
		lw.t.Error(err)
	}
}

func TestAPromotedRecordCountsOnlyWhenEveryFieldMatches(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	want := lw.promotedHere()
	read := func(p moves.OfflinePromoted) (bool, error) {
		raw := mustJSON(t, p)
		if err := moves.PutReplace(context.Background(), lw.wd.s, moves.OfflinePromotedKey(offHost, offID), raw); err != nil {
			t.Fatal(err)
		}
		return offlinePromoted(context.Background(), lw.wd.s, want)
	}
	other := want
	other.Box, other.At = "uk-box-2", want.At.Add(time.Hour)
	if ok, err := read(other); !ok || err != nil {
		t.Fatalf("the same place filled by another box: %v %v", ok, err)
	}
	for name, change := range map[string]func(p *moves.OfflinePromoted){
		"version":  func(p *moves.OfflinePromoted) { p.V++ },
		"op":       func(p *moves.OfflinePromoted) { p.Op = offID2 },
		"host":     func(p *moves.OfflinePromoted) { p.Host = "other.example.com" },
		"bucket":   func(p *moves.OfflinePromoted) { p.Bucket = sealIE },
		"location": func(p *moves.OfflinePromoted) { p.Location = "" },
		"position": func(p *moves.OfflinePromoted) { p.FinalTXID-- },
	} {
		p := want
		change(&p)
		if ok, err := read(p); ok || err == nil {
			t.Errorf("another %s: %v %v", name, ok, err)
		}
	}
}

// A record that appears between the copy and the create, naming another
// place, stops the pass.
func TestAConflictingPromotedRecordStopsTheOpen(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	lw.uk.w.cfg.landFault = func(p string) error {
		if p == "offline-promoting" {
			rec := lw.promotedHere()
			rec.Location = "elsewhere/" + offHost
			lw.putPromoted(rec)
		}
		return nil
	}
	lw.uk.pass()
	if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || lexists(rt.DBPath) || lexists(placedMarker(lw.uk.dd, offHost, offID)) {
		t.Fatalf("went on past another place's record: %+v", rt)
	}
}

// answerLost makes the first create of key succeed and lose its answer.
type answerLost struct {
	release.Store
	key  string
	lost bool
}

func (s *answerLost) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	tag, err := s.Store.Put(ctx, key, body, etag)
	if err == nil && key == s.key && !s.lost {
		s.lost = true
		return "", errors.New("the connection was reset")
	}
	return tag, err
}

func TestALostAnswerToThePromotedRecordIsStillAPromotion(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	ctx := context.Background()
	s := &answerLost{Store: lw.wd.s, key: moves.OfflinePromotedKey(offHost, offID)}
	if err := lw.uk.w.offlineTargetStep(ctx, s, lw.wd.record()); err == nil || !s.lost {
		t.Fatalf("fixture: %v, lost %v", err, s.lost)
	}
	lw.s3.f.Put(sealUK, ownLoc()+"newer.bin", []byte("written since"))
	log := lw.watchS3(nil)
	if err := lw.uk.w.offlineTargetStep(ctx, s, lw.wd.record()); err != nil {
		t.Fatal(err)
	}
	for _, op := range log.take() {
		if strings.HasPrefix(op, "copy ") || strings.HasPrefix(op, "put "+ownLoc()) && !strings.HasSuffix(op, "/lock.json") {
			t.Fatalf("the retry made the request %q", op)
		}
	}
	if _, ok := lw.s3.f.Current(sealUK, ownLoc()+"newer.bin"); !ok {
		t.Fatal("the retry copied over the promoted location")
	}
	if lexists(lw.uk.row(offHost).DBPath) {
		t.Fatal("the retry placed a file it did not promote")
	}
	lw.requireOpened()
}

// --- finish and abort delete where the seal staged -----------------------------------

func TestTheMovesObjectsAreDeletedWhereTheSealPutThem(t *testing.T) {
	t.Run("finish", func(t *testing.T) {
		lw := newLandWorld(t)
		lw.landAndOpen()
		lw.uk.tick()
		lw.finishing()
		for range 3 {
			lw.sw.publishTarget(sealIE, sealIERegion)
			if err := lw.sw.pass(lw.ie); err != nil {
				t.Fatal(err)
			}
		}
		if r := lw.wd.report(moves.OfflineRoleSealer, "ie-a"); r.Phase != moves.OfflinePhaseLifted {
			t.Fatalf("fixture: %s", r.Phase)
		}
		if lw.archiveThere() {
			t.Fatal("reported lifted with the archive still where the seal put it")
		}
	})
	t.Run("abort", func(t *testing.T) {
		lw := newLandWorld(t)
		lw.wd.abort()
		lw.sw.publishTarget(sealIE, sealIERegion)
		if err := lw.sw.pass(lw.ie); err != nil {
			t.Fatal(err)
		}
		if r := lw.wd.report(moves.OfflineRoleSealer, "ie-a"); r.Phase != moves.OfflinePhaseReverted || len(lw.sw.stagedRel()) != 0 || !lw.archiveThere() {
			t.Fatalf("the sealer reports %s, %d staged, archive there %v", r.Phase, len(lw.sw.stagedRel()), lw.archiveThere())
		}
	})
}

// A staged move's objects are where the record says it staged, whatever its
// seal says or whether it can be read. A move never staged goes by the seal,
// then by what the target publishes.
func TestWhereTheMovesObjectsAre(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{staged: true})
	lw.sw.publishTarget(sealIE, sealIERegion)
	ctx, key := context.Background(), moves.OfflineSealKey(offHost, offID)
	where := func(rec provision.Record) string {
		t.Helper()
		bucket, region, err := lw.ie.w.offlineObjectsAt(ctx, lw.wd.s, rec)
		if err != nil {
			t.Fatal(err)
		}
		return bucket + " " + region
	}
	rec := lw.wd.record()
	if lw.seal.TargetBucket != sealUK || lw.seal.TargetRegion != sealUKRegion {
		t.Fatalf("the seal names %q %q", lw.seal.TargetBucket, lw.seal.TargetRegion)
	}
	unstaged := rec
	move := *rec.Move
	move.StageBucket, move.StageRegion = "", ""
	unstaged.Move = &move
	uk, ie := sealUK+" "+sealUKRegion, sealIE+" "+sealIERegion
	if got := where(unstaged); got != uk {
		t.Errorf("with the seal: %s", got)
	}
	old := lw.seal
	old.TargetBucket, old.TargetRegion = "", ""
	for name, raw := range map[string][]byte{"an older seal": mustJSON(t, old), "a seal that does not parse": []byte("{")} {
		if err := moves.PutReplace(ctx, lw.wd.s, key, raw); err != nil {
			t.Fatal(err)
		}
		if got := where(rec); got != uk {
			t.Errorf("%s, a staged move: %s", name, got)
		}
		if got := where(unstaged); got != ie {
			t.Errorf("%s, a move never staged: %s", name, got)
		}
	}
	blind := &blindStore{Store: lw.wd.s, key: key}
	if _, _, err := lw.ie.w.offlineObjectsAt(ctx, blind, unstaged); err == nil {
		t.Error("a seal that could not be read was taken for none")
	}
	if bucket, region, err := lw.ie.w.offlineObjectsAt(ctx, blind, rec); err != nil || bucket+" "+region != uk {
		t.Errorf("a staged move with a seal that cannot be read: %s %s, %v", bucket, region, err)
	}
}

// A staged move put nothing in the sealing box's own bucket. If the record
// says it did (the box was given another bucket since), nothing is deleted
// there, by finish or by an abort, as the stager refuses too. A move that was
// never staged is not refused.
func TestTheSealerDeletesNothingFromItsOwnBucketForAStagedMove(t *testing.T) {
	for _, verb := range []string{"finish", "abort"} {
		for _, staged := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/staged %v", verb, staged), func(t *testing.T) {
				lw := newLandWorldWith(t, landOpts{staged: staged})
				if verb == "finish" {
					lw.landAndOpen()
					lw.uk.tick()
					lw.finishing()
				} else {
					lw.wd.abort()
				}
				lw.ie.w.cfg.OwnBucket, lw.ie.w.cfg.OwnBucketRegion = sealUK, sealUKRegion
				rec := lw.wd.record()
				step := lw.ie.w.offlineSealRevert
				if verb == "finish" {
					step = lw.ie.w.deleteOfflineObjects
				}
				err := step(context.Background(), lw.wd.s, rec)
				left := len(lw.sw.stagedRel()) != 0
				if (err != nil) != staged || left != staged || lw.archiveThere() != (staged || verb == "abort") {
					t.Fatalf("%v, the replica there %v, the archive %v", err, left, lw.archiveThere())
				}
			})
		}
	}
}

// --- the first wake, through the held wake check ---------------------------------------

// The wake of an instance whose build is held (manual updates, or a major
// version) asks for its build state first (agent.go's HeldTarget). It is
// told the sealed build, and finds its database in place.
func TestFirstWakeOfAHeldInstanceRunsTheSealedBuild(t *testing.T) {
	for name, c := range map[string]struct{ settings, reason string }{
		"manual updates":       {`{"updates":"manual","channel":"stable"}`, string(release.ReasonManual)},
		"a held major version": {`{"updates":"auto","channel":"stable","major":42}`, string(release.ReasonMajor)},
	} {
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.s3.f.Put(sealUK, stagedLoc()+"build-state.json", []byte(`{"schema":1,"host":"`+offHost+`","last_executed":"`+sealVersion+`"}`))
			lw.reseal()
			store, err := lease.ExecutionStore(context.Background(), sealUK, sealUKRegion)
			if err != nil {
				t.Fatal(err)
			}
			bs := &buildStates{hibBucket: sealUK, prefix: func(h string) string { return activator.HibernatePrefix(sealPrefix, h) }, staged: activator.MovesPrefix,
				storeFor: storesOf(map[string]release.Store{sealUK: store}), reg: lw.uk.reg, optDir: lw.uk.opt, bakeDir: lw.uk.dd, now: time.Now}
			lw.uk.w.cfg.RefreshBuildState = bs.refresh
			lw.landAndOpen()
			lw.uk.tick()
			lw.requireOpened()
			lw.promote("v2") // what an instance that is not held would run
			if err := lw.uk.reg.SetUpdateSettings(offHost, c.settings); err != nil {
				t.Fatal(err)
			}
			if err := release.WriteConsumed(lw.uk.opt, release.Consumed{Host: offHost, Reason: c.reason, Settings: release.SettingsDigest(c.settings)}); err != nil {
				t.Fatal(err)
			}
			log := lw.watchS3(nil)
			if h := bs.wakeTarget(context.Background(), offHost); !h.Held || h.Target != sealVersion || h.Unknown || h.Unread || h.AskRoot || h.Failed {
				t.Fatalf("the held wake is told %+v", h)
			}
			// The check looks for a legacy move's staging first, then
			// reads the instance's own location, as it does today.
			want := []string{"list " + activator.MovesPrefix(offHost), "get " + ownLoc() + "build-state.json", "list " + ownLoc()}
			if got := log.take(); !slices.Equal(got, want) {
				t.Fatalf("the held wake check asked for\n%q, want\n%q", got, want)
			}
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
			for _, op := range log.take() {
				if strings.HasSuffix(op, ".ltx") || strings.Contains(op, " moves/") {
					t.Fatalf("the first wake made the request %q", op)
				}
			}
		})
	}
}

// The seal and the reports keep their shape when the new fields are empty.
func TestNewReportFieldsAreLeftOutWhenEmpty(t *testing.T) {
	raw, err := json.Marshal(moves.OfflineReport{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"target_bucket", "target_region"} {
		if strings.Contains(string(raw), f) {
			t.Errorf("%s in %s", f, raw)
		}
	}
}
