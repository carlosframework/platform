package console

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

// amadan #2197: an aborted move ends only once every target box that is up has
// undone its landing. A box undoes it only while the record carries the move,
// so an end before that leaves what it landed there for good.

var landsOnUK = []string{"/data/" + offlineHost, "/data/" + offlineHost + ".env"}

// targetSays writes uk-box's target report of phase, written at at, naming
// what the landing writes.
func (w *offlineWorld) targetSays(phase string, at time.Time) {
	w.t.Helper()
	w.report(moves.OfflineRoleTarget, "uk-box", phase, func(r *moves.OfflineReport) {
		r.At, r.Lands = at, landsOnUK
	})
}

// heartbeat rewrites box's status report as one written at at.
func (w *offlineWorld) heartbeat(box string, at time.Time) {
	w.t.Helper()
	if err := status.WriteBox(context.Background(), w.fx.rel, status.Box{Label: box, GeneratedAt: at,
		Metrics: &status.BoxMetrics{OfflineMove: &status.OfflineMoveFacts{}}}); err != nil {
		w.t.Fatal(err)
	}
}

// abortedFromLanded is a landed move aborted, with every source box back and
// the target yet to say anything about it.
func abortedFromLanded(t *testing.T) *offlineWorld {
	t.Helper()
	w := newOfflineWorld(t, oneEach...)
	w.toLanded()
	w.ok("/abort", "", provision.OfflineReverting)
	w.reverted("ie-box")
	w.report(moves.OfflineRoleSealer, "ie-box", moves.OfflinePhaseReverted, nil)
	return w
}

// endedPaths is leftPaths of a move that has ended: the outcome's.
func endedPaths(v offlineView) []string {
	if v.Last == nil || len(v.Left) != 0 {
		return []string{"unexpected: not an outcome alone"}
	}
	return leftPaths(offlineView{Left: mayHold(v.Last.Left)})
}

func leftPaths(v offlineView) (out []string) {
	for _, l := range v.Left {
		if l.Box != "uk-box" || l.Reason != offlineNotBack {
			return []string{"unexpected: " + l.Box + " " + l.Path + " " + l.Reason}
		}
		out = append(out, l.Path)
	}
	return out
}

func TestOfflineFinishWaitsForATargetThatIsUp(t *testing.T) {
	long := func() time.Time { return time.Now().Add(-time.Hour) }
	for name, set := range map[string]func(w *offlineWorld){
		"heartbeat and report": func(w *offlineWorld) { w.targetSays(moves.OfflinePhaseLanded, time.Now()) },
		"heartbeat alone":      func(w *offlineWorld) { w.targetSays(moves.OfflinePhaseLanded, long()) },
		"report alone": func(w *offlineWorld) {
			w.targetSays(moves.OfflinePhaseLanded, time.Now())
			w.heartbeat("uk-box", long())
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := abortedFromLanded(t)
			set(w)
			w.refused(http.MethodPost, "/finish", "", http.StatusConflict, msgO25(provision.OfflineReverting))
			if v := w.status(); v.Next != "" || len(v.Left) != 0 || !slices.Equal(v.Awaited, []string{"uk-box"}) {
				t.Fatalf("next %q, left %+v while the target is going back", v.Next, v.Left)
			}
			w.targetSays(moves.OfflinePhaseReverted, time.Now())
			if v := w.ok("/finish", "", "none"); len(endedPaths(v)) != 0 {
				t.Fatalf("last %+v after the target went back", v.Last)
			}
		})
	}
}

// Whether the target is up cannot be told: the end waits.
func TestOfflineFinishRefusesAFleetItCannotRead(t *testing.T) {
	for name, key := range map[string]string{"edges file": edgesFilePrefix + "uk-box.json", "status report": "status/boxes/uk-box.json"} {
		t.Run(name, func(t *testing.T) {
			w := abortedFromLanded(t)
			w.targetSays(moves.OfflinePhaseLanded, time.Now().Add(-time.Hour))
			offlinePut(t, w.fx.rel, key, []byte("{"))
			w.refused(http.MethodPost, "/finish", "", http.StatusConflict, offlineFleetUnread.msg)
			if v := w.status(); v.Next != "" {
				t.Fatalf("next %q with the fleet unread", v.Next)
			}
		})
	}
}

// A target box that died never holds the abort: the end says what the box may
// still hold, and where.
func TestOfflineFinishNamesWhatADeadTargetMayHold(t *testing.T) {
	w := abortedFromLanded(t)
	long := time.Now().Add(-time.Hour)
	w.targetSays(moves.OfflinePhaseLanded, long)
	w.heartbeat("uk-box", long)
	if v := w.status(); v.Next != "finish" || !slices.Equal(leftPaths(v), landsOnUK) {
		t.Fatalf("next %q, left %+v", v.Next, v.Left)
	}
	// It comes back before the end: the end waits for it again.
	w.heartbeat("uk-box", time.Now())
	w.refused(http.MethodPost, "/finish", "", http.StatusConflict, msgO25(provision.OfflineReverting))
	w.heartbeat("uk-box", long)
	v := w.ok("/finish", "", "none")
	if !slices.Equal(endedPaths(v), landsOnUK) || v.Last.Outcome != provision.OfflineOutcomeAborted {
		t.Fatalf("left %+v, last %+v", v.Left, v.Last)
	}
	if rec := w.record(); rec.Move != nil {
		t.Fatalf("the move did not end: %+v", rec.Move)
	}
	// The answer to the finish can be lost, and nobody may be looking: it is
	// kept with the outcome, until another move ends.
	if v := w.status(); !slices.Equal(endedPaths(v), landsOnUK) {
		t.Fatalf("a later status says %+v", v.Last)
	}
}

// A box gone from the fleet altogether is named too, and holds nothing up.
func TestOfflineFinishNamesATargetGoneFromTheFleet(t *testing.T) {
	w := abortedFromLanded(t)
	w.targetSays(moves.OfflinePhaseLanded, time.Now().Add(-time.Hour))
	w.unpublish("uk-box")
	w.fleet(ukOff("uk-new"))
	if v := w.ok("/finish", "", "none"); !slices.Equal(endedPaths(v), landsOnUK) {
		t.Fatalf("last %+v", v.Last)
	}
}

// A box that is not one of the move's targets by the fleet's evidence does not
// decide the end, though it still writes reports. It is named.
func TestOfflineFinishIsNotHeldByABoxOutsideTheFleet(t *testing.T) {
	w := abortedFromLanded(t)
	w.targetSays(moves.OfflinePhaseLanded, time.Now())
	w.unpublish("uk-box")
	w.fleet(ukOff("uk-new"))
	if v := w.ok("/finish", "", "none"); !slices.Equal(endedPaths(v), landsOnUK) {
		t.Fatalf("last %+v", v.Last)
	}
}

// A target of an older release names no paths: the host stands for them.
func TestOfflineFinishNamesTheHostForAnOlderTarget(t *testing.T) {
	w := abortedFromLanded(t)
	long := time.Now().Add(-time.Hour)
	w.report(moves.OfflineRoleTarget, "uk-box", moves.OfflinePhaseLanded, func(r *moves.OfflineReport) { r.At = long })
	w.heartbeat("uk-box", long)
	if v := w.ok("/finish", "", "none"); !slices.Equal(endedPaths(v), []string{offlineHost}) {
		t.Fatalf("last %+v", v.Last)
	}
}

// spoiled writes a target report for uk-box that cannot be read as one.
func (w *offlineWorld) spoiled() {
	w.t.Helper()
	offlinePut(w.t, w.fx.rel, moves.OfflineReportKey(offlineHost, w.id, moves.OfflineRoleTarget, "uk-box"), []byte("{"))
}

// A target report that is damaged is not a target that never landed: a box
// that is up is waited for, and one that is not is named.
func TestOfflineFinishCountsADamagedTargetReport(t *testing.T) {
	w := abortedFromLanded(t)
	w.spoiled()
	w.refused(http.MethodPost, "/finish", "", http.StatusConflict, msgO25(provision.OfflineReverting))
	if v := w.status(); v.Next != "" || !slices.Equal(v.Awaited, []string{"uk-box"}) {
		t.Fatalf("next %q, awaited %v", v.Next, v.Awaited)
	}
	w.heartbeat("uk-box", time.Now().Add(-time.Hour))
	if v := w.ok("/finish", "", "none"); !slices.Equal(endedPaths(v), []string{offlineHost}) {
		t.Fatalf("last %+v", v.Last)
	}
	// One outside the move's targets is named too, and holds nothing up.
	w = abortedFromLanded(t)
	w.spoiled()
	other := ukOff("uk-box") // up, and still not one of them
	other.NotSharedPool = true
	w.fleet(other, ukOff("uk-new"))
	if v := w.ok("/finish", "", "none"); !slices.Equal(endedPaths(v), []string{offlineHost}) {
		t.Fatalf("last %+v", v.Last)
	}
	// And with the fleet unread nobody can say, so the end waits.
	w = abortedFromLanded(t)
	w.spoiled()
	offlinePut(t, w.fx.rel, edgesFilePrefix+"uk-box.json", []byte("{"))
	w.refused(http.MethodPost, "/finish", "", http.StatusConflict, offlineFleetUnread.msg)
}

// Once every target has said it went back, a fleet that cannot be read holds
// nothing up: there is no box left to judge.
func TestOfflineFinishNeedsNoFleetOnceEveryTargetIsBack(t *testing.T) {
	w := abortedFromLanded(t)
	w.targetSays(moves.OfflinePhaseReverted, time.Now())
	offlinePut(t, w.fx.rel, edgesFilePrefix+"uk-box.json", []byte("{"))
	if v := w.ok("/finish", "", "none"); len(endedPaths(v)) != 0 {
		t.Fatalf("last %+v", v.Last)
	}
}

const endedMoveID = "mv_00000000000000000000000000"

// What a box may still hold is an operator's to read. Every answer an account
// reads its instances from leaves it out and keeps the rest of the outcome.
func TestInstanceAnswersNameNoBoxAfterAMove(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	at := time.Now().UTC().Truncate(time.Second)
	if _, err := provision.SetRecordMove(context.Background(), w.fx.rel, "bab", "shop", offlineHost, func(rec *provision.Record) error {
		rec.LastMove = &provision.MoveOutcome{ID: endedMoveID, Outcome: provision.OfflineOutcomeAborted, At: at,
			Left: []provision.MoveLeft{{Box: "uk-box", Path: "/data/x", Reason: "r"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	list := instancesURL(w.fx, "bab", "shop")
	for name, c := range map[string]struct{ method, url, body string }{
		"list":   {http.MethodGet, list, ""},
		"get":    {http.MethodGet, list + "/" + offlineHost, ""},
		"update": {http.MethodPatch, list + "/" + offlineHost, `{"steering":""}`},
	} {
		code, _, out := rawReq(t, c.method, c.url, w.token, c.body)
		if code != http.StatusOK || !strings.Contains(out, endedMoveID) || strings.Contains(out, "uk-box") || strings.Contains(out, "/data/x") {
			t.Errorf("%s = %d %s", name, code, out)
		}
	}
	if rec := w.record(); rec.LastMove == nil || len(rec.LastMove.Left) != 1 {
		t.Fatalf("the record lost it: %+v", rec.LastMove)
	}
}
