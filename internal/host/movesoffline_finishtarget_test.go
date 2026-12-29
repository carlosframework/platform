//go:build linux

package host

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/archive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// amadan #2197: an aborted move used to end without asking the target box. A
// target that was landing, or was away, then kept what it had landed, since a
// box undoes a landing only while the record carries the move. Now the target
// reports before it lands anything, and the move ends once it has gone back
// or is no longer up.

// landedPaths are the paths a landing writes on b.
func landedPaths(b *offBox) []string {
	return []string{filepath.Join(b.dd, offHost), filepath.Join(b.dd, offHost+".env"), filepath.Join(b.dd, offHost+".config.env")}
}

func requireNothingLanded(t *testing.T, b *offBox, when string) {
	t.Helper()
	for _, p := range landedPaths(b) {
		if lexists(p) {
			t.Fatalf("%s: %s is on %s", when, p, b.name)
		}
	}
}

// The report comes first: while it cannot be written, nothing lands. Then one
// pass lands everything, and the report names the paths.
func TestALandingReportsBeforeItWrites(t *testing.T) {
	lw := newLandWorld(t)
	key := moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name)
	fs := lw.faultStore()
	tried := 0
	fs.putFails = func(k string) bool {
		if k == key {
			tried++
		}
		return k == key
	}
	lw.flipAndLand(1)
	if tried == 0 {
		t.Fatal("fixture: the pass never wrote its report")
	}
	requireNothingLanded(t, lw.uk, "with no report written")
	fs.putFails = nil
	lw.uk.tick()
	lw.requireLanded()
	r := lw.report()
	for _, p := range landedPaths(lw.uk) {
		if !lexists(p) || !slices.Contains(r.Lands, p) {
			t.Fatalf("%s: there %v, named in the report %v", p, lexists(p), r.Lands)
		}
	}
	// An extraction or a render cut off part way leaves its own names beside them.
	if p := filepath.Join(lw.uk.dd, offHost+".config.env.tmp"); !slices.Contains(r.Lands, p) {
		t.Fatalf("%s is not named in the report %v", p, r.Lands)
	}
	for _, left := range []string{archive.FilesStagingPrefix(offHost), archive.EnvStagingPrefix(offHost + ".env")} {
		if p := filepath.Join(lw.uk.dd, left+"*"); !slices.Contains(r.Lands, p) {
			t.Fatalf("%s is not named in the report %v", p, r.Lands)
		}
	}
}

// An abort that comes while the target writes that first report, too late for
// the abort to see it: the landing reads the record again and writes nothing.
func TestAnAbortDuringTheFirstReportLandsNothing(t *testing.T) {
	lw := newLandWorld(t)
	key := moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name)
	fs := lw.faultStore()
	aborted := false
	fs.putFails = func(k string) bool {
		if k == key && !aborted {
			aborted = true
			if _, err := provision.SetRecordMove(context.Background(), fs.Store, lw.wd.acct, "app", offHost, provision.OfflineAbort(offID)); err != nil {
				t.Fatal(err)
			}
		}
		return false
	}
	lw.flipAndLand(1)
	if !aborted || lw.state() != provision.OfflineReverting {
		t.Fatalf("fixture: aborted %v, state %q", aborted, lw.state())
	}
	requireNothingLanded(t, lw.uk, "after the abort")
	lw.uk.tick()
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("the target reports %s", r.Phase)
	}
	requireNothingLanded(t, lw.uk, "after going back")
}

// heartbeat is b's status report as last written at at.
func (w *e2eWorld) heartbeat(b *offBox, at time.Time) {
	w.t.Helper()
	if err := status.WriteBox(context.Background(), w.rs, status.Box{Label: b.name, GeneratedAt: at,
		Metrics: &status.BoxMetrics{OfflineMove: &status.OfflineMoveFacts{}}}); err != nil {
		w.t.Fatal(err)
	}
}

// sourceBack aborts a landed move and runs the source until it has gone back,
// with the target yet to run.
func (w *e2eWorld) sourceBack() {
	w.t.Helper()
	w.accept("abort", "", provision.OfflineReverting)
	for range 6 {
		w.tick(w.ie)
	}
	if r := w.wd.reportFor(w.id, moves.OfflineRoleSource, w.ie.name); r.Phase != moves.OfflinePhaseReverted {
		w.t.Fatalf("fixture: the source reports %s", r.Phase)
	}
}

// The target is up but late: the move waits for it, so it undoes the landing.
func TestAnAbortedMoveEndsAfterItsTargetGoesBack(t *testing.T) {
	w := newE2EWorld(t, landOpts{})
	w.begin()
	w.seal()
	w.flipAndLand()
	w.sourceBack()
	if code, out := w.door("finish", ""); code != http.StatusConflict {
		t.Fatalf("finish before the target went back = %d %s", code, out)
	}
	w.until("the target's revert", nextIs("finish"))
	w.finish("aborted")
	requireNothingLanded(t, w.uk, "after the end")
	if rt := w.uk.row(offHost); rt != nil {
		t.Fatalf("uk-box keeps a row: %+v", rt)
	}
}

// The target held the row and never got as far as its first report, as after a
// crash between the two: going back still removes the row.
func TestATargetThatNeverReportedGoesBack(t *testing.T) {
	lw := newLandWorld(t)
	key := moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name)
	fs := lw.faultStore()
	fs.putFails = func(k string) bool { return k == key }
	lw.flipAndLand(1)
	fs.putFails = nil
	if _, ok := lw.wd.reportIf(moves.OfflineRoleTarget, lw.uk.name); ok || lw.uk.row(offHost) == nil {
		t.Fatal("fixture: want a held row and no report")
	}
	lw.wd.abort()
	lw.restart()
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt != nil {
		t.Fatalf("the row is still here: %+v", rt)
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("the target reports %s", r.Phase)
	}
}

// The record cannot be read again after the first report: nothing lands until
// it can.
func TestALandingWaitsForTheRecordItReadsAgain(t *testing.T) {
	lw := newLandWorld(t)
	key := moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name)
	fs := lw.faultStore()
	reported := false
	fs.putFails = func(k string) bool { reported = reported || k == key; return false }
	fs.getFails = func(k string) bool { return reported && k == provision.RecordKey(lw.wd.acct, "app", offHost) }
	lw.flipAndLand(1)
	if !reported {
		t.Fatal("fixture: no report")
	}
	requireNothingLanded(t, lw.uk, "with the record unread")
	lw.requireOnlyAnnounced()
	fs.putFails, fs.getFails = nil, nil
	lw.uk.tick()
	lw.requireLanded()
}

// A later pass that finds the row no longer the move's does not forget what an
// earlier one said it would write.
func TestATargetKeepsNamingWhatItLanded(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	want := lw.report().Lands
	if err := lw.uk.reg.Delete(offHost); err != nil {
		t.Fatal(err)
	}
	lw.uk.pass()
	r := lw.report()
	if r.RowPresent || !slices.Equal(r.Lands, want) || len(want) == 0 {
		t.Fatalf("row %v, names %v, want %v", r.RowPresent, r.Lands, want)
	}
}

// The target's row is another operation's for the whole move, so the move
// lands nothing: going back says so and leaves the row, rather than hold the
// abort for a landing there never was. One that landed and lost its row to
// another operation still waits for a person.
func TestATargetWhoseRowWasNeverTheMovesGoesBack(t *testing.T) {
	for _, landed := range []bool{false, true} {
		lw := newLandWorld(t)
		if landed {
			lw.flipAndLand(1)
			lw.requireLanded()
			if err := lw.uk.reg.Delete(offHost); err != nil {
				t.Fatal(err)
			}
		}
		if err := lw.uk.reg.Upsert(lw.otherRow()); err != nil {
			t.Fatal(err)
		}
		if !landed {
			lw.flipAndLand(1)
			if r := lw.report(); r.Held || len(r.Lands) != 0 {
				t.Fatalf("fixture: %+v", r)
			}
			requireNothingLanded(t, lw.uk, "with another operation's row")
		}
		lw.wd.abort()
		lw.uk.pass()
		if rt := lw.uk.row(offHost); rt == nil || rt.HoldOp != "mv_other" {
			t.Fatalf("landed %v: the row is %+v", landed, rt)
		}
		if r := lw.report(); (r.Phase == moves.OfflinePhaseReverted) == landed {
			t.Fatalf("landed %v: the target reports %s", landed, r.Phase)
		}
	}
}

// Before the flip the target keeps no row for the move: there is none of its
// own to keep. From the flip until the move is cleared it does.
func TestTheTargetKeepsItsRowFromTheFlip(t *testing.T) {
	v := newOfflineView(moveCfg{Region: "uk"}, nil)
	for state, want := range map[string]bool{
		provision.OfflineStaging: false, provision.OfflineStopping: false, provision.OfflineSealing: false, provision.OfflineSealed: false,
		provision.OfflineLanding: true, provision.OfflineLanded: true, provision.OfflineOpen: true, provision.OfflineFinishing: true,
		provision.OfflineReverting: true, "offline-unheard-of": true,
	} {
		v.snap.Store(&offlineSnapshot{moves: map[string]provision.MoveState{offHost: {From: "ie", To: "uk", State: state}}})
		if got := v.keep(offHost); got != want {
			t.Errorf("%s: keep %v, want %v", state, got, want)
		}
	}
}

// otherRow is a row of offHost held by another operation.
func (lw *landWorld) otherRow() registry.Route {
	return registry.Route{Host: offHost, Kind: "instance", App: "app", Account: lw.wd.acct, Status: "landing", HoldOp: "mv_other",
		Hibernate: true, Provisioned: true, DBPath: provision.DefaultDBPath(lw.uk.dd, offHost), Socket: provision.DefaultSocket(offHost)}
}

// The row goes to another operation part way through the very pass that said
// what it lands: the report that pass ends with still names it.
func TestALandingThatLosesItsRowKeepsNamingWhatItLanded(t *testing.T) {
	lw := newLandWorld(t)
	swapped := false
	lw.uk.w.cfg.landFault = func(p string) error {
		if p != "offline-timers" || swapped {
			return nil
		}
		swapped = true
		if err := lw.uk.reg.Delete(offHost); err != nil {
			return err
		}
		return lw.uk.reg.Upsert(lw.otherRow())
	}
	lw.flipAndLand(1)
	r := lw.report()
	if !swapped || r.Held {
		t.Fatalf("fixture: swapped %v, held %v", swapped, r.Held)
	}
	for _, p := range landedPaths(lw.uk) {
		if !slices.Contains(r.Lands, p) {
			t.Fatalf("%s is not named in the report %v", p, r.Lands)
		}
	}
}

// The same for a move an agent landed before reports named their paths: the
// row goes to another operation, and the next pass writes the first report
// that could name them. Going back still waits for a person.
func TestAnOlderLandingThatLosesItsRowIsStillNamed(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	if r := lw.report(); !r.Held || len(r.Lands) != 0 {
		t.Fatalf("fixture: %+v", r)
	}
	if err := lw.uk.reg.Delete(offHost); err != nil {
		t.Fatal(err)
	}
	if err := lw.uk.reg.Upsert(lw.otherRow()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		lw.uk.pass()
		r := lw.report()
		if r.Held {
			t.Fatalf("fixture: %+v", r)
		}
		for _, p := range landedPaths(lw.uk) {
			if !slices.Contains(r.Lands, p) {
				t.Fatalf("%s is not named in the report %v", p, r.Lands)
			}
		}
	}
	lw.wd.abort()
	lw.uk.pass()
	if r := lw.report(); r.Phase == moves.OfflinePhaseReverted {
		t.Fatal("the target says it went back, with what it landed still there")
	}
}

// A report this box cannot read back stands for a whole landing: going back
// undoes it, row or no row, and replaces the report.
func TestATargetWithADamagedReportGoesBack(t *testing.T) {
	for _, row := range []bool{true, false} {
		lw := newLandWorld(t)
		lw.flipAndLand(1)
		lw.requireLanded()
		if !row {
			if err := lw.uk.reg.Delete(offHost); err != nil {
				t.Fatal(err)
			}
		}
		lw.spoil(moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name))
		lw.wd.abort()
		lw.uk.pass()
		if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
			t.Fatalf("row %v: the target reports %s", row, r.Phase)
		}
		requireNothingLanded(t, lw.uk, "after going back")
	}
}

// A staging name or a half-written config that cannot be parked holds the
// revert: the box says it has gone back only once nothing is left.
func TestATargetGoesBackOnlyWithNothingLeft(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	dd := lw.uk.dd
	stage := filepath.Join(dd, archive.EnvStagingPrefix(filepath.Join(dd, offHost+".env"))+"7")
	render := filepath.Join(dd, offHost+".config.env.tmp")
	writeFile(t, stage, "staged\n")
	writeFile(t, render, "rendered\n")
	lw.wd.abort()
	prev := envLstat
	t.Cleanup(func() { envLstat = prev })
	for _, stuck := range []string{render, stage} {
		envLstat = func(p string) (os.FileInfo, error) {
			if p == stuck {
				return nil, errors.New("input/output error")
			}
			return prev(p)
		}
		lw.uk.pass()
		if r := lw.report(); r.Phase == moves.OfflinePhaseReverted || !lexists(stuck) || lw.uk.row(offHost) == nil {
			t.Fatalf("%s stuck: the target reports %s, row %+v", stuck, r.Phase, lw.uk.row(offHost))
		}
	}
	envLstat = prev
	lw.uk.pass()
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted || lexists(stage) || lexists(render) {
		t.Fatalf("the target reports %s, staging name there %v, render there %v", r.Phase, lexists(stage), lexists(render))
	}
	requireNothingLanded(t, lw.uk, "after going back")
}
