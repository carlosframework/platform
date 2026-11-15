package console

import (
	"context"
	"crypto/rand"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The pre-copy door (offline-staging), in-process against the offline
// doors' console fixture: the boxes' side is played by the reports they
// write, the record moves only through provision's offline transitions.

func msgO179(to string) string {
	return offlineHost + " is staged for " + to + ". abort the move to move it to another region"
}

func msgO180(box string) string {
	return box + " cannot stage an offline move. it runs an older release"
}

// stage runs the stage door on a record at rest and keeps the id.
func (w *offlineWorld) stage() offlineView {
	w.t.Helper()
	before := serialBytes(w.t, w.fx.rel)
	v := w.ok("/stage", `{"region":"uk"}`, provision.OfflineStaging)
	if v.ID == "" {
		w.t.Fatalf("stage answered no id: %+v", v)
	}
	if serialBytes(w.t, w.fx.rel) == before {
		w.t.Fatal("stage did not bump the serial")
	}
	w.id = v.ID
	return v
}

// staged writes the stager's report as the stager writes it after a round.
func (w *offlineWorld) staged(box string, edit func(*moves.OfflineReport)) {
	w.t.Helper()
	w.report(moves.OfflineRoleStager, box, moves.OfflinePhaseStaged, func(r *moves.OfflineReport) {
		r.Held, r.Fenced, r.Quiesced = false, false, false
		r.ReplicaObjects, r.ReplicaBytes, r.StagedObjects, r.StagedBytes, r.RoundObjects, r.RoundBytes = 305, 1_580_000_000, 300, 1_570_000_000, 12, 9_000_000
		if edit != nil {
			edit(r)
		}
	})
}

func TestOfflineStageThenStartThenSeal(t *testing.T) {
	us := offlineBox{Box: "us-box", Placement: "us", Bucket: "data-us"}
	w := newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"), us)
	v := w.stage()
	rec := w.record()
	if rec.Region != "ie" || rec.Move.State != provision.OfflineStaging || rec.Move.To != "uk" || rec.Move.StagedAt == nil || rec.Move.Stager != "ie-box" {
		t.Fatalf("staged record: %q %+v", rec.Region, rec.Move)
	}
	if !v.CanAbort || v.Next != offlineVerbStart || v.Stage != nil {
		t.Fatalf("staged view: next %q, can abort %v, stage %+v", v.Next, v.CanAbort, v.Stage)
	}
	if l, ok := w.lock(); !ok || l.Host != offlineHost || l.Op != w.id {
		t.Fatalf("lock %+v %v, want this move's", l, ok)
	}

	if !v.NeverOffline || v.StagedAt != rec.Move.StagedAt.UnixNano() {
		t.Fatalf("staged view: never offline %v, staged at %d (record %v)", v.NeverOffline, v.StagedAt, rec.Move.StagedAt)
	}

	// Again: one more round. The request moves forward, the rest of the
	// move does not, and the serial moves.
	serial := serialBytes(t, w.fx.rel)
	again := w.ok("/stage", `{"region":"uk"}`, provision.OfflineStaging)
	if again.ID != w.id || again.StagedAt <= v.StagedAt {
		t.Fatalf("a second stage answered move %s staged at %d, want %s after %d", again.ID, again.StagedAt, w.id, v.StagedAt)
	}
	if serialBytes(t, w.fx.rel) == serial {
		t.Fatal("a second stage did not bump the serial")
	}
	if after := w.record(); after.Move.State != provision.OfflineStaging || !after.Move.RequestedAt.Equal(rec.Move.RequestedAt) || after.Move.ID != w.id {
		t.Fatalf("a second stage changed the move: %+v", after.Move)
	}
	v = again

	// Another region: refused for stage and for start, nothing written.
	w.refused(http.MethodPost, "/stage", `{"region":"us"}`, http.StatusConflict, msgO179("uk"))
	w.refused(http.MethodPost, "", `{"region":"us"}`, http.StatusConflict, msgO179("uk"))
	// The other verbs wait for start.
	for _, verb := range []string{"/seal", "/flip", "/open", "/finish"} {
		w.refused(http.MethodPost, verb, "", http.StatusConflict, msgO25(provision.OfflineStaging))
	}

	// The status shows the stager's progress, and which request it answered.
	w.staged("ie-box", func(r *moves.OfflineReport) { r.StageRequest = time.Unix(0, v.StagedAt).UTC() })
	st := w.status()
	if st.Stage == nil || st.Stage.Box != "ie-box" || st.Stage.Phase != moves.OfflinePhaseStaged || st.Stage.StagedObjects != 300 ||
		st.Stage.ReplicaObjects != 305 || st.Stage.StagedBytes != 1_570_000_000 || st.Stage.RoundBytes != 9_000_000 || st.Stage.At == 0 ||
		st.Stage.Request != v.StagedAt {
		t.Fatalf("stage view %+v (request %d)", st.Stage, v.StagedAt)
	}

	// Start: staging to stopping, the same move and lock, offline from now.
	started := w.ok("", `{"region":"uk"}`, provision.OfflineStopping)
	if started.ID != w.id {
		t.Fatalf("start answered move %s, want the staged %s", started.ID, w.id)
	}
	rec = w.record()
	if !rec.Move.RequestedAt.After(*rec.Move.StagedAt) || rec.Move.RequestedBy == "" || started.NeverOffline {
		t.Fatalf("started record %+v (never offline %v)", rec.Move, started.NeverOffline)
	}
	if l, _ := w.lock(); l.Op != w.id {
		t.Fatalf("lock %+v after start", l)
	}
	if st := w.status(); st.Stage == nil || st.Stage.StagedObjects != 300 {
		t.Fatalf("the stage's progress is gone from the status after start: %+v", st.Stage)
	}
	// From here it is the ordinary move: stage and start cannot be posted
	// again, and seal follows the stop.
	w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, "a move to uk is already "+provision.OfflineStopping)
	w.stopped(nil, "ie-box")
	w.stagerStopped("ie-box", time.Now())
	w.ok("/seal", "", provision.OfflineSealing)
}

// The stage door's own rule: every box in both regions can stage. A box
// that does not publish offline-stage-1 would leave a staging record to
// nobody, so the door refuses before anything is written. The start door
// does not ask it.
func TestOfflineStageRefusesABoxThatCannotStage(t *testing.T) {
	for _, c := range []struct {
		name  string
		boxes []offlineBox
		box   string
	}{
		{"source", []offlineBox{{Box: "ie-box", Placement: "ie", Bucket: "data-ie", NoStageCap: true}, ukOff("uk-box")}, "ie-box"},
		{"target", []offlineBox{ieOff("ie-box"), {Box: "uk-box", Placement: "uk", Bucket: "data-uk", NoStageCap: true}}, "uk-box"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOfflineWorld(t, c.boxes...)
			w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgO180(c.box))
			if rec := w.record(); rec.Move != nil {
				t.Fatalf("a refused stage wrote %+v", rec.Move)
			}
			if _, ok := w.lock(); ok {
				t.Fatal("a refused stage took the lock")
			}
			w.start()
		})
	}
	// The start door's refusals hold for stage too (one of them here).
	w := newOfflineWorld(t, ieOff("ie-box"), offlineBox{Box: "uk-box", Placement: "uk", Bucket: "data-uk", NoCap: true})
	w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgO21("uk-box"))
}

// amadan #413: a box that serves only a named pool is never where a move
// goes. A region holding nothing else is refused at stage, before anything
// is written or locked; beside a box that serves the shared pool it is
// stepped over (it need not even be able to stage), and the staged move
// starts.
func TestOfflineStageCountsOnlyBoxesThatCanHoldTheRow(t *testing.T) {
	poolOnly := func() offlineBox { b := poolOff(ukOff("uk-pool")); b.NoStageCap = true; return b }
	w := newOfflineWorld(t, ieOff("ie-box"), poolOnly())
	w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgNoTarget("uk"))
	if rec := w.record(); rec.Move != nil {
		t.Fatalf("a refused stage wrote %+v", rec.Move)
	}
	if _, ok := w.lock(); ok {
		t.Fatal("a refused stage took the lock")
	}

	w = newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"), poolOnly())
	w.stage()
	if rec := w.record(); rec.Move.StageBucket != "data-uk" {
		t.Fatalf("staged to %q", rec.Move.StageBucket)
	}
	w.ok("", `{"region":"uk"}`, provision.OfflineStopping)
}

// Abort from staging: reverting, the region untouched; finish waits for
// every source box's reverted (the stager's comes after it has deleted the
// staged copy), then ends a move that was never offline and frees the lock.
func TestOfflineAbortFromStagingDoor(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.stage()
	w.staged("ie-box", nil)
	if v := w.ok("/abort", "", provision.OfflineReverting); !v.NeverOffline || len(v.Items) != 0 {
		t.Fatalf("an abort from staging: never offline %v, items %v", v.NeverOffline, v.Items)
	}
	// Nothing of the manifest was ever checked, so the status lists no
	// item as waiting (#339, item 2).
	if st := w.status(); len(st.Items) != 0 {
		t.Fatalf("the status of an abort from staging lists %d items", len(st.Items))
	}
	if rec := w.record(); rec.Region != "ie" || rec.Move.State != provision.OfflineReverting {
		t.Fatalf("after abort: %q %+v", rec.Region, rec.Move)
	}
	w.refused(http.MethodPost, "/finish", "", http.StatusConflict, msgO25(provision.OfflineReverting))
	w.report(moves.OfflineRoleSource, "ie-box", moves.OfflinePhaseReverted, nil)
	// Every source box has reverted, but the pinned stager has not said
	// the staged copy is gone (Astra round 1, findings 1 and 2): no finish,
	// whatever its last round reported, or another box's stager report.
	w.refused(http.MethodPost, "/finish", "", http.StatusConflict, msgO25(provision.OfflineReverting))
	w.report(moves.OfflineRoleStager, "ie-other", moves.OfflinePhaseReverted, nil)
	w.refused(http.MethodPost, "/finish", "", http.StatusConflict, msgO25(provision.OfflineReverting))
	w.report(moves.OfflineRoleStager, "ie-box", moves.OfflinePhaseReverted, nil)
	v := w.ok("/finish", "", "none")
	if v.Last == nil || v.Last.Outcome != provision.OfflineOutcomeAborted || v.Last.OfflineS != 0 {
		t.Fatalf("last = %+v", v.Last)
	}
	if _, ok := w.lock(); ok {
		t.Fatal("the lock outlived the aborted stage")
	}
	// The instance can be staged again.
	w.stage()
}

// A failed round shows in the status with the box's own diagnostic.
func TestOfflineStageViewShowsAFailedRound(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.stage()
	w.staged("ie-box", func(r *moves.OfflineReport) {
		r.Phase, r.StageError, r.At = moves.OfflinePhaseFailed, "mirror: copy instances/x: boom", time.Now().UTC()
	})
	st := w.status()
	if st.Stage == nil || st.Stage.Phase != moves.OfflinePhaseFailed || st.Stage.Error != "mirror: copy instances/x: boom" || st.Stage.StagedObjects != 300 {
		t.Fatalf("stage view %+v", st.Stage)
	}
}

// The stage door pins the stager: the lexically first eligible source box,
// whatever order the fleet lists them in.
func TestOfflineStagePinsTheStager(t *testing.T) {
	w := newOfflineWorld(t, ieOff("ie-c"), ieOff("ie-a"), ukOff("uk-box"))
	v := w.stage()
	if rec := w.record(); rec.Move.Stager != "ie-a" || v.Stager != "ie-a" {
		t.Fatalf("stager %q (view %q), want ie-a", rec.Move.Stager, v.Stager)
	}
}

// ---- Astra round 2 ----

func msgO190(box string) string {
	return box + ", which staged " + offlineHost + ", no longer publishes an edges file in ie. bring it back or abort the move"
}

const (
	msgO191 = "uk publishes the same data bucket as ie. a staged copy there would replace the serving one"
	msgO192 = "uk now publishes a different data bucket or region from what was recorded when " + offlineHost + " was staged. abort the move and stage it again"
)

// unpublish removes a box from the fleet's evidence, its edges file and
// its status report: the box left the fleet (it may still be running).
func (w *offlineWorld) unpublish(box string) {
	w.t.Helper()
	for _, key := range []string{edgesFilePrefix + box + ".json", "status/boxes/" + box + ".json"} {
		if err := w.fx.rel.Delete(context.Background(), key); err != nil {
			w.t.Fatal(err)
		}
	}
}

// stagerStopped writes the pinned stager's stop acknowledgement.
func (w *offlineWorld) stagerStopped(box string, at time.Time) {
	w.t.Helper()
	w.report(moves.OfflineRoleStager, box, moves.OfflinePhaseStopped, func(r *moves.OfflineReport) {
		r.Held, r.Fenced, r.Quiesced, r.At = false, false, false, at
	})
}

// Finding 1: seal waits for the pinned stager's fresh acknowledgement that
// no round is in flight and none will start, beside every box's stop, and
// names the stager among the boxes it captures.
func TestOfflineSealWaitsForThePinnedStager(t *testing.T) {
	w := newOfflineWorld(t, ieOff("ie-a"), ieOff("ie-b"), ukOff("uk-box"))
	w.stage()
	w.ok("", `{"region":"uk"}`, provision.OfflineStopping)
	w.stopped(nil, "ie-a", "ie-b")
	w.refused(http.MethodPost, "/seal", "", http.StatusConflict, "Waiting for ie-a in ie to confirm it has stopped "+offlineHost+". "+offlineHost+" is offline.")
	w.stagerStopped("ie-a", time.Now().Add(-10*time.Minute))
	w.refused(http.MethodPost, "/seal", "", http.StatusConflict, msgO178("ie-a"))
	w.stagerStopped("ie-a", time.Now())
	w.ok("/seal", "", provision.OfflineSealing)
	if rec := w.record(); !slices.Contains(rec.Move.Boxes, "ie-a") {
		t.Fatalf("the seal's boxes %v leave out the stager", rec.Move.Boxes)
	}
}

// Finding 1: a pinned stager that no longer publishes an edges file is never
// taken to have stopped. start and seal refuse with MV-O190.
func TestOfflineStagedMoveRefusesAMissingStager(t *testing.T) {
	w := newOfflineWorld(t, ieOff("ie-a"), ieOff("ie-b"), ukOff("uk-box"))
	w.stage()
	w.unpublish("ie-a")
	w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, msgO190("ie-a"))
	if st := w.status(); st.Next != "" || st.Waiting != msgO190("ie-a") {
		t.Fatalf("status next %q waiting %q", st.Next, st.Waiting)
	}

	w2 := newOfflineWorld(t, ieOff("ie-a"), ieOff("ie-b"), ukOff("uk-box"))
	w2.stage()
	w2.ok("", `{"region":"uk"}`, provision.OfflineStopping)
	w2.stopped(nil, "ie-a", "ie-b")
	w2.stagerStopped("ie-a", time.Now())
	w2.unpublish("ie-a")
	w2.refused(http.MethodPost, "/seal", "", http.StatusConflict, msgO190("ie-a"))
}

// Finding 2: the stage fixes its destination on the record, and refuses a
// target that publishes a source box's own bucket.
func TestOfflineStageFixesItsDestination(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.stage()
	if m := w.record().Move; m.StageBucket != "data-uk" || m.StageRegion != "eu-west-2" {
		t.Fatalf("staging destination %q %q", m.StageBucket, m.StageRegion)
	}
	w2 := newOfflineWorld(t, ieOff("ie-box"), offlineBox{Box: "uk-box", Placement: "uk", Bucket: "data-ie"})
	w2.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgO191)
}

// Finding 2: once staged, a target that publishes other coordinates is
// refused by stage, start and seal, never followed.
func TestOfflineStagedMoveRefusesChangedCoordinates(t *testing.T) {
	for _, c := range []struct {
		name   string
		target offlineBox
	}{
		{"another bucket", offlineBox{Box: "uk-box", Placement: "uk", Bucket: "data-uk-new"}},
		{"another box", offlineBox{Box: "uk-new", Placement: "uk", Bucket: "data-uk-new"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOfflineWorld(t, oneEach...)
			w.stage()
			if c.target.Box != "uk-box" {
				w.unpublish("uk-box")
			}
			w.fleet(c.target)
			w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgO192)
			w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, msgO192)

			w2 := newOfflineWorld(t, oneEach...)
			w2.stage()
			w2.ok("", `{"region":"uk"}`, provision.OfflineStopping)
			w2.stopped(nil, "ie-box")
			w2.stagerStopped("ie-box", time.Now())
			if c.target.Box != "uk-box" {
				w2.unpublish("uk-box")
			}
			w2.fleet(c.target)
			w2.refused(http.MethodPost, "/seal", "", http.StatusConflict, msgO192)
		})
	}
}

// ---- #339: refused while the instance still serves ----

func msgO200(box string) string {
	return box + " still holds a live link for " + offlineHost + " from when it last ran there. stage and start refuse until it is cleared, since a mismatched link fails the move only after " + offlineHost + " is offline. see the offline move runbook"
}

func msgO204(box string) string {
	return box + " holds more live links than it can report, so stage and start cannot tell whether one is for " + offlineHost + ". see the offline move runbook"
}

// A target box that reports a live link for the host, left from an earlier
// time the instance ran there, would fail the landing's release item at
// flip, with the instance offline. Stage and start refuse it before
// anything is written, and so does a box that could not report its links
// whole. A link that appears after the stage refuses the start, the status
// no longer offers start, and the move stays staging until it is gone.
func TestOfflineStageAndStartRefuseAStaleLiveLinkOnTheTarget(t *testing.T) {
	stale := offlineBox{Box: "uk-box", Placement: "uk", Bucket: "data-uk", LiveLinks: []string{"other.shop.example.com", offlineHost}}
	w := newOfflineWorld(t, ieOff("ie-box"), stale)
	w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgO200("uk-box"))
	w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, msgO200("uk-box"))
	if rec := w.record(); rec.Move != nil {
		t.Fatalf("a refused door wrote %+v", rec.Move)
	}
	if _, ok := w.lock(); ok {
		t.Fatal("a refused door took the lock")
	}

	// A list the box could not report whole refuses too, the host in it
	// or not.
	full := offlineBox{Box: "uk-box", Placement: "uk", Bucket: "data-uk", LiveLinks: []string{"other.shop.example.com"}, LinksOverflow: true}
	wo := newOfflineWorld(t, ieOff("ie-box"), full)
	wo.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msgO204("uk-box"))
	wo.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, msgO204("uk-box"))

	// A link for another host, or one on a source box, refuses nothing.
	w2 := newOfflineWorld(t, offlineBox{Box: "ie-box", Placement: "ie", Bucket: "data-ie", LiveLinks: []string{offlineHost}},
		offlineBox{Box: "uk-box", Placement: "uk", Bucket: "data-uk", LiveLinks: []string{"other.shop.example.com"}})
	w2.stage()

	// The link appears after the stage: start refuses, the staging status
	// says why instead of offering start, the move stays staging, and once
	// the box no longer reports it start goes ahead.
	for _, c := range []struct {
		box  offlineBox
		want string
	}{{stale, msgO200("uk-box")}, {full, msgO204("uk-box")}} {
		w3 := newOfflineWorld(t, oneEach...)
		w3.stage()
		if st := w3.status(); st.Next != offlineVerbStart {
			t.Fatalf("a clean staged move: next %q, waiting %q", st.Next, st.Waiting)
		}
		w3.fleet(c.box)
		if st := w3.status(); st.Next != "" || st.Waiting != c.want {
			t.Fatalf("staged with a blocking report: next %q, waiting %q", st.Next, st.Waiting)
		}
		w3.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, c.want)
		w3.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, c.want)
		if rec := w3.record(); rec.Move.State != provision.OfflineStaging {
			t.Fatalf("after a refused start the move is %s", rec.Move.State)
		}
		w3.fleet(ukOff("uk-box"))
		w3.ok("", `{"region":"uk"}`, provision.OfflineStopping)
	}
}

// stageRaceStore writes, once, a move of someone else's into the record
// just as the door takes the one-move lock: after the door read the record
// at rest, before its own write. It stands for a second operator whose
// stage lands between the two.
type stageRaceStore struct {
	release.Store
	race func()
}

func (s *stageRaceStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == moves.OfflineActiveKey && s.race != nil {
		race := s.race
		s.race = nil
		race()
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// TestOfflineStageCreateOnly is the stage door's create-only condition
// (plan 2026-11-15-offline-move-run, Astra branch round 1, finding 1):
// "new": true creates a move or refuses, and never restages one that is
// there. The refusal is the begin transition's own sentence, checked under
// the record write's compare-and-set, so a move staged by someone else
// after the door read the record is refused too, and theirs is left as
// they wrote it. Without the flag the door restages as it always has.
func TestOfflineStageCreateOnly(t *testing.T) {
	t.Run("at rest: created, and the reply says so", func(t *testing.T) {
		w := newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"))
		code, out := w.req(http.MethodPost, "/stage", `{"region":"uk","new":true}`)
		if code != http.StatusAccepted || !strings.Contains(out, `"new":true`) {
			t.Fatalf("stage new = %d %s", code, out)
		}
		if v := w.view(code, out); v.State != provision.OfflineStaging || v.ID == "" || w.record().Move.ID != v.ID {
			t.Fatalf("stage new answered %+v", v)
		}
	})
	t.Run("staging: refused, nothing written", func(t *testing.T) {
		w := newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"))
		w.stage()
		w.refused(http.MethodPost, "/stage", `{"region":"uk","new":true}`, http.StatusConflict, "a move to uk is already "+provision.OfflineStaging)
		// The id of the move that is there changes nothing: still refused.
		w.refused(http.MethodPost, "/stage", `{"region":"uk","new":true,"id":"`+w.id+`"}`, http.StatusConflict, "a move to uk is already "+provision.OfflineStaging)
		// The start door honours the flag the same way: it does not start
		// the staged move.
		w.refused(http.MethodPost, "", `{"region":"uk","new":true}`, http.StatusConflict, "a move to uk is already "+provision.OfflineStaging)
		// Without the flag the door restages, and its reply has no "new".
		code, out := w.req(http.MethodPost, "/stage", `{"region":"uk"}`)
		if code != http.StatusAccepted || strings.Contains(out, `"new"`) {
			t.Fatalf("restage = %d %s", code, out)
		}
	})
	t.Run("someone stages between the door's read and its write", func(t *testing.T) {
		w := newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"))
		theirs, err := moves.NewMoveID(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		inner := w.fx.srv.cfg.Releases
		var theirRaw []byte
		w.fx.srv.cfg.Releases = &stageRaceStore{Store: inner, race: func() {
			st := provision.StageTarget{Stager: "ie-box", Bucket: "data-uk", Region: "eu-west-2"}
			if _, err := provision.SetRecordMove(context.Background(), inner, "bab", "shop", offlineHost,
				provision.OfflineStage(theirs, "ie", "uk", "bob@keymail.dev", st, time.Now())); err != nil {
				t.Fatal(err)
			}
			theirRaw, _, _ = inner.Get(context.Background(), provision.RecordKey("bab", "shop", offlineHost))
		}}
		code, out := w.req(http.MethodPost, "/stage", `{"region":"uk","new":true}`)
		if code != http.StatusConflict || errorText(out) != "a move to uk is already "+provision.OfflineStaging {
			t.Fatalf("stage new over their stage = %d %s", code, out)
		}
		rec := w.record()
		if rec.Move == nil || rec.Move.ID != theirs {
			t.Fatalf("the record carries %+v, want their move %s", rec.Move, theirs)
		}
		raw, _, err := inner.Get(context.Background(), provision.RecordKey("bab", "shop", offlineHost))
		if err != nil || string(raw) != string(theirRaw) {
			t.Fatalf("their record changed after the refusal:\n%s\nwas\n%s", raw, theirRaw)
		}
	})
}
