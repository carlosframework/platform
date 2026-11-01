package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

func (fx *runFx) record(t *testing.T) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "shop", runTestHost)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// plainStore hides every optional extension of the store under it (ListMod
// among them), as the test fakes and the fleet store door do.
type plainStore struct{ release.Store }

func (fx *runFx) putRunJSON(t *testing.T, key string, v any) {
	t.Helper()
	raw, _ := json.Marshal(v)
	if _, err := fx.rel.Put(context.Background(), key, raw, ""); err != nil {
		t.Fatal(err)
	}
}

func TestRunSweepExpiresAQueuedRunWhoseCallerLeft(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.srv.runSweep(context.Background(), time.Now().Add(30*time.Second))
	if r := fx.record(t).ActiveRun; r.State != provision.RunQueued {
		t.Fatalf("expired before its deadline: %+v", r)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunExpired {
		t.Fatalf("not expired 60 s past the request (codex R3-3): %+v", r)
	}
	events, _ := fx.st.Events(OpsAccountID, "shop", 20)
	found := false
	for _, e := range events {
		found = found || (e.Action == "run-end" && strings.Contains(e.Detail, id) && strings.Contains(e.Detail, `"expired"`))
	}
	if !found {
		t.Error("no run-end expired row")
	}
	// The expire route's own result: a follower can read why it ended.
	res, err := runs.ReadResult(context.Background(), fx.rel, release.OpsAccount, "shop", id)
	if err != nil || res == nil || res.Refused != runs.RefusedExpired {
		t.Fatalf("expired result %+v, %v", res, err)
	}
	if fx.startRun(t) == "" {
		t.Fatal("an expired run blocked the next")
	}
}

// The deadline that counts is the record's, stamped at admission after the
// upload. request.json's requested_at, which an upload can leave minutes
// old, must not expire a run whose window has only just opened.
func TestRunSweepExpiresByTheRecordsDeadlineNotTheRequests(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	req, err := runs.ReadRequest(context.Background(), fx.rel, release.OpsAccount, "shop", id)
	if err != nil {
		t.Fatal(err)
	}
	req.RequestedAt = time.Now().Add(-10 * time.Minute)
	raw, _ := json.Marshal(req)
	_, etag, err := fx.rel.Get(context.Background(), runs.RequestKey(release.OpsAccount, "shop", id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), runs.RequestKey(release.OpsAccount, "shop", id), raw, etag); err != nil {
		t.Fatal(err)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(10*time.Second))
	if r := fx.record(t).ActiveRun; r.State != provision.RunQueued {
		t.Fatalf("expired by requested_at: %+v", r)
	}
}

func TestRunSweepExpiryLosesToALatePickup(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunPicked {
		t.Fatalf("the sweep overrode a pickup: %+v", r)
	}
	if res, _ := runs.ReadResult(context.Background(), fx.rel, release.OpsAccount, "shop", id); res != nil {
		t.Fatalf("the losing sweep wrote a result: %+v", res)
	}
	if ends := fx.runEnds(t, id); len(ends) != 0 {
		t.Fatalf("the losing sweep wrote run-end rows: %q", ends)
	}
}

// The other order: the sweep's CAS lands first, and the box's pickup is the
// one that changes nothing.
func TestRunSweepExpiryBeatsALatePickupTheOtherWay(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Minute))
	_, err := provision.SetRecordRun(context.Background(), fx.rel, release.OpsAccount, "shop", runTestHost,
		provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	if !errors.Is(err, provision.ErrRunConflict) {
		t.Fatalf("a pickup after the sweep expired the run: %v", err)
	}
	if r := fx.record(t).ActiveRun; r.State != provision.RunExpired {
		t.Fatalf("%+v", r)
	}
}

func TestRunSweepMarksALostRunDone(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Minute)))
	fx.chunk(t, id, 1, runs.StreamOut, "partial")
	fx.chunk(t, id, 2, runs.StreamErr, "more")
	fx.srv.runSweep(context.Background(), time.Now().Add(30*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunPicked {
		t.Fatalf("lost before an hour past its deadline: %+v", r)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Hour))
	if r := fx.record(t).ActiveRun; r.State != provision.RunDone {
		t.Fatalf("lost run not done: %+v", r)
	}
	res, err := runs.ReadResult(context.Background(), fx.rel, release.OpsAccount, "shop", id)
	if err != nil || res == nil || res.Interrupted != runs.InterruptedLost {
		t.Fatalf("lost result %+v, %v", res, err)
	}
	if res.LastSeq != 2 || res.Box != "box-1" {
		t.Fatalf("lost result does not name the last chunk and box: %+v", res)
	}
	if ends := fx.runEnds(t, id); len(ends) != 1 || !strings.Contains(ends[0], `"lost"`) {
		t.Fatalf("run-end rows %q", ends)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(3*time.Hour))
	if ends := fx.runEnds(t, id); len(ends) != 1 {
		t.Fatalf("a second sweep wrote another row: %q", ends)
	}
}

func TestRunSweepMarksACancellingRunLost(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Minute)))
	fx.transition(t, provision.RunCancelTransition(id))
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Hour))
	if r := fx.record(t).ActiveRun; r.State != provision.RunDone {
		t.Fatalf("a cancelling run whose box is gone is not done: %+v", r)
	}
}

// A box that wrote its own result and died before moving the run to done:
// its result stands, and the row says result, not lost.
func TestRunSweepLostRunKeepsABoxResultThatWonTheWrite(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Minute)))
	own := runs.Result{Exit: 3, Started: time.Now().Add(-time.Hour), Ended: time.Now().Add(-59 * time.Minute)}
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "shop", id, own); err != nil {
		t.Fatal(err)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Hour))
	if r := fx.record(t).ActiveRun; r.State != provision.RunDone {
		t.Fatalf("%+v", r)
	}
	res, _ := runs.ReadResult(context.Background(), fx.rel, release.OpsAccount, "shop", id)
	if res == nil || res.Exit != 3 || res.Interrupted != "" {
		t.Fatalf("the box's result was overwritten: %+v", res)
	}
	if ends := fx.runEnds(t, id); len(ends) != 1 || strings.Contains(ends[0], `"lost"`) {
		t.Fatalf("run-end rows %q", ends)
	}
}

func TestRunSweepClearsTerminalRunsAfterADay(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	ended := time.Now()
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "shop", id, runs.Result{Ended: ended}); err != nil {
		t.Fatal(err)
	}
	fx.transition(t, provision.RunFinish(id))
	fx.srv.runSweep(context.Background(), ended.Add(23*time.Hour))
	if fx.record(t).ActiveRun == nil {
		t.Fatal("cleared before 24 hours")
	}
	fx.srv.runSweep(context.Background(), ended.Add(25*time.Hour))
	if r := fx.record(t).ActiveRun; r != nil {
		t.Fatalf("not cleared after 24 hours: %+v", r)
	}
	if left, _ := fx.rel.List(context.Background(), runs.Prefix(release.OpsAccount, "shop", id)); len(left) != 0 {
		t.Fatalf("objects left %q", left)
	}
}

// A cancelled or expired run is ended by the console, which wrote its result
// at that moment: the day counts from there.
func TestRunSweepClearsACancelledRunADayAfterItsResult(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	if status, body := fx.post(t, id, "cancel", ""); status != 200 {
		t.Fatalf("cancel: %d %s", status, body)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(23*time.Hour))
	if fx.record(t).ActiveRun == nil {
		t.Fatal("cleared before 24 hours")
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(25*time.Hour))
	if r := fx.record(t).ActiveRun; r != nil {
		t.Fatalf("not cleared after 24 hours: %+v", r)
	}
	if left := fx.left(id); len(left) != 0 {
		t.Fatalf("objects left %q", left)
	}
}

// A console that died between the record's CAS and the result and run-end
// row leaves a terminal run with neither. The sweep writes them, once.
func TestRunSweepFinishesAnExpiredRunThatHasNoResult(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunExpire(id))
	fx.srv.runSweep(context.Background(), time.Now())
	res, err := runs.ReadResult(context.Background(), fx.rel, release.OpsAccount, "shop", id)
	if err != nil || res == nil || res.Refused != runs.RefusedExpired {
		t.Fatalf("result %+v, %v", res, err)
	}
	fx.srv.runSweep(context.Background(), time.Now())
	if ends := fx.runEnds(t, id); len(ends) != 1 {
		t.Fatalf("run-end rows %q", ends)
	}
}

func TestRunSweepDeletesOrphanRunDirectories(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	old := runs.Request{Schema: 1, ID: "run_cccccccccccccccccccccccccc", Account: release.OpsAccount, App: "shop", Host: runTestHost, RequestedAt: time.Now().Add(-25 * time.Hour)}
	fx.putRunJSON(t, runs.RequestKey(old.Account, old.App, old.ID), old)
	young := old
	young.ID, young.RequestedAt = "run_dddddddddddddddddddddddddd", time.Now()
	fx.putRunJSON(t, runs.RequestKey(young.Account, young.App, young.ID), young)
	fx.srv.runSweep(ctx, time.Now())
	if left, _ := fx.rel.List(ctx, runs.Prefix(old.Account, old.App, old.ID)); len(left) != 0 {
		t.Errorf("a day-old orphan survived: %q", left)
	}
	if left, _ := fx.rel.List(ctx, runs.Prefix(young.Account, young.App, young.ID)); len(left) == 0 {
		t.Error("a fresh orphan (a create in flight) was deleted")
	}
}

// The run the record names is never an orphan, however old its request.
func TestRunSweepKeepsTheRunTheRecordNames(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(100*time.Hour)))
	fx.srv.runSweep(context.Background(), time.Now().Add(48*time.Hour))
	if left := fx.left(id); len(left) == 0 {
		t.Fatal("the picked run's objects were deleted")
	}
}

// A directory with no request.json (a stray result.json a stale retry can
// leave, or an audited marker left by a cut-short delete) is reaped once
// its newest object is a day old, when the store lists modification times.
func TestRunSweepReapsAStrayRunDirectoryByItsNewestObject(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	id := "run_eeeeeeeeeeeeeeeeeeeeeeeeee"
	if _, err := fx.rel.Put(ctx, runs.ResultKey(release.OpsAccount, "shop", id), []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	fx.srv.runSweep(ctx, time.Now())
	fx.srv.runSweep(ctx, time.Now())
	if left, _ := fx.rel.List(ctx, runs.Prefix(release.OpsAccount, "shop", id)); len(left) == 0 {
		t.Fatal("a stray written a moment ago was deleted")
	}
	fx.srv.runSweep(ctx, time.Now().Add(25*time.Hour))
	if left, _ := fx.rel.List(ctx, runs.Prefix(release.OpsAccount, "shop", id)); len(left) != 0 {
		t.Fatalf("a day-old stray survived: %q", left)
	}
}

// A store that cannot list modification times leaves strays alone.
func TestRunSweepLeavesAStrayAloneWithoutModTimes(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	fx.srv.cfg.Releases = plainStore{fx.rel}
	if _, ok := fx.srv.cfg.Releases.(release.ModLister); ok {
		t.Fatal("the wrapper still lists modification times")
	}
	id := "run_ffffffffffffffffffffffffff"
	if _, err := fx.rel.Put(ctx, runs.ResultKey(release.OpsAccount, "shop", id), []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		fx.srv.runSweep(ctx, time.Now().Add(48*time.Hour))
	}
	if left, _ := fx.rel.List(ctx, runs.Prefix(release.OpsAccount, "shop", id)); len(left) == 0 {
		t.Fatal("a stray was deleted by a store that cannot say how old it is")
	}
}

func TestRunSweepLeavesAnUnreadableRequestAlone(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	id := "run_hhhhhhhhhhhhhhhhhhhhhhhhhh"
	if _, err := fx.rel.Put(ctx, runs.RequestKey(release.OpsAccount, "shop", id), bytes.Repeat([]byte("x"), 8), ""); err != nil {
		t.Fatal(err)
	}
	fx.srv.runSweep(ctx, time.Now().Add(48*time.Hour))
	if left, _ := fx.rel.List(ctx, runs.Prefix(release.OpsAccount, "shop", id)); len(left) == 0 {
		t.Fatal("a directory whose request could not be read was deleted")
	}
}

// A follower's poll that lands between the sweep's lost result and its done
// CAS wins the audit marker. The row must still say lost.
func TestRunSweepLostRunRowSaysLostWhenAPollGotThereFirst(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Minute)))
	lost := runs.Result{Interrupted: runs.InterruptedLost, Box: "box-1", Ended: time.Now().Add(2 * time.Hour)}
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "shop", id, lost); err != nil {
		t.Fatal(err)
	}
	if p := fx.page(t, id, 0); p.Result == nil {
		t.Fatal("the poll did not see the result")
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Hour))
	if r := fx.record(t).ActiveRun; r.State != provision.RunDone {
		t.Fatalf("%+v", r)
	}
	if ends := fx.runEnds(t, id); len(ends) != 1 || !strings.Contains(ends[0], `"lost"`) {
		t.Fatalf("run-end rows %q", ends)
	}
}

// A run a box finished that nobody followed or acked gets its one row from
// the sweep, before the sweep clears it.
func TestRunSweepWritesTheRowOfAFinishedRunNobodyFollowed(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	ended := time.Now()
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "shop", id, runs.Result{Exit: 2, Ended: ended}); err != nil {
		t.Fatal(err)
	}
	fx.transition(t, provision.RunFinish(id))
	fx.srv.runSweep(context.Background(), ended.Add(time.Hour))
	if ends := fx.runEnds(t, id); len(ends) != 1 || !strings.Contains(ends[0], `"result"`) {
		t.Fatalf("run-end rows %q", ends)
	}
	fx.srv.runSweep(context.Background(), ended.Add(25*time.Hour))
	if r := fx.record(t).ActiveRun; r != nil {
		t.Fatalf("not cleared: %+v", r)
	}
	if ends := fx.runEnds(t, id); len(ends) != 1 {
		t.Fatalf("run-end rows after the clear %q", ends)
	}
}

// A run the sweep marked done and then died: no row. A later pass writes it,
// as lost.
func TestRunSweepWritesTheRowOfALostRunItsSweepDiedOn(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Minute)))
	lost := runs.Result{Interrupted: runs.InterruptedLost, Box: "box-1", Ended: time.Now()}
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "shop", id, lost); err != nil {
		t.Fatal(err)
	}
	fx.transition(t, provision.RunFinish(id))
	fx.srv.runSweep(context.Background(), time.Now().Add(time.Hour))
	if ends := fx.runEnds(t, id); len(ends) != 1 || !strings.Contains(ends[0], `"lost"`) {
		t.Fatalf("run-end rows %q", ends)
	}
}

// Expiry and lost-run closing run on every pass; retention and orphans only
// on housekeeping passes.
func TestRunSweepHousekeepingPhasesSkipOffPasses(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	old := runs.Request{Schema: 1, ID: "run_cccccccccccccccccccccccccc", Account: release.OpsAccount, App: "shop", Host: runTestHost, RequestedAt: time.Now().Add(-25 * time.Hour)}
	fx.putRunJSON(t, runs.RequestKey(old.Account, old.App, old.ID), old)
	fx.startRun(t)
	fx.srv.runSweepPass(ctx, time.Now().Add(2*time.Minute), false)
	if r := fx.record(t).ActiveRun; r.State != provision.RunExpired {
		t.Fatalf("expiry did not run on an off pass: %+v", r)
	}
	if left, _ := fx.rel.List(ctx, runs.Prefix(old.Account, old.App, old.ID)); len(left) == 0 {
		t.Fatal("the orphan phase ran on an off pass")
	}
	fx.srv.runSweepPass(ctx, time.Now().Add(26*time.Hour), false)
	if fx.record(t).ActiveRun == nil {
		t.Fatal("the retention phase ran on an off pass")
	}
	fx.srv.runSweepPass(ctx, time.Now().Add(26*time.Hour), true)
	if left, _ := fx.rel.List(ctx, runs.Prefix(old.Account, old.App, old.ID)); len(left) != 0 {
		t.Fatalf("the orphan phase did not run on a housekeeping pass: %q", left)
	}
	if r := fx.record(t).ActiveRun; r != nil {
		t.Fatalf("the retention phase did not run on a housekeeping pass: %+v", r)
	}
}

// hangingStore blocks every call until its context is done.
type hangingStore struct{ release.Store }

func (hangingStore) Get(ctx context.Context, _ string) ([]byte, string, error) {
	<-ctx.Done()
	return nil, "", ctx.Err()
}
func (hangingStore) List(ctx context.Context, _ string) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (hangingStore) ListDirs(ctx context.Context, _ string) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRunSweepPassIsBoundedByATimeout(t *testing.T) {
	fx := runFixture(t)
	fx.srv.cfg.Releases = hangingStore{fx.rel}
	old := runSweepTimeout
	runSweepTimeout = 50 * time.Millisecond
	defer func() { runSweepTimeout = old }()
	done := make(chan struct{})
	go func() { fx.srv.runSweep(context.Background(), time.Now()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a hung store stalled the pass")
	}
}

// A run a box finished with no follower, replaced by a new admission before
// a housekeeping pass, is an orphan when the sweep comes to it. Its row is
// written before its objects go.
func TestRunSweepWritesTheRowOfAReplacedRunBeforeDeletingIt(t *testing.T) {
	fx := runFixture(t)
	id := fx.finishedRun(t)
	fx.startRun(t) // the admission replaces the finished run on the record
	if ends := fx.runEnds(t, id); len(ends) != 0 {
		t.Fatalf("run-end rows before the sweep %q", ends)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(25*time.Hour))
	if left := fx.left(id); len(left) != 0 {
		t.Fatalf("the orphan survived: %q", left)
	}
	if ends := fx.runEnds(t, id); len(ends) != 1 || !strings.Contains(ends[0], `"result"`) {
		t.Fatalf("run-end rows %q", ends)
	}
}

// An orphan with no result (its record let it go before any box wrote one)
// gets a lost result and its row says lost. A run that already has its row
// does not get a second.
func TestRunSweepWritesALostRowForAnOrphanWithNoResult(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	old := runs.Request{Schema: 1, ID: "run_cccccccccccccccccccccccccc", Account: release.OpsAccount, App: "shop", Host: runTestHost, By: "alice@keymail.dev", RequestedAt: time.Now().Add(-25 * time.Hour)}
	fx.putRunJSON(t, runs.RequestKey(old.Account, old.App, old.ID), old)
	fx.chunk(t, old.ID, 1, runs.StreamOut, "a")
	rowed := old
	rowed.ID = "run_dddddddddddddddddddddddddd"
	fx.putRunJSON(t, runs.RequestKey(rowed.Account, rowed.App, rowed.ID), rowed)
	if _, err := fx.rel.Put(ctx, runs.AuditedKey(rowed.Account, rowed.App, rowed.ID), []byte("result"), ""); err != nil {
		t.Fatal(err)
	}
	fx.srv.runSweep(ctx, time.Now())
	for _, id := range []string{old.ID, rowed.ID} {
		if left := fx.left(id); len(left) != 0 {
			t.Fatalf("%s survived: %q", id, left)
		}
	}
	ends := fx.runEnds(t, old.ID)
	if len(ends) != 1 || !strings.Contains(ends[0], `"lost"`) || !strings.Contains(ends[0], `"last_seq":1`) {
		t.Fatalf("run-end rows %q", ends)
	}
	if ends := fx.runEnds(t, rowed.ID); len(ends) != 0 {
		t.Fatalf("a run with its row got another: %q", ends)
	}
}

// A marker the bucket refuses leaves the orphan for a later pass, so its
// row is never lost to the delete.
func TestRunSweepKeepsAnOrphanWhoseRowCouldNotBeMarked(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	old := runs.Request{Schema: 1, ID: "run_cccccccccccccccccccccccccc", Account: release.OpsAccount, App: "shop", Host: runTestHost, RequestedAt: time.Now().Add(-25 * time.Hour)}
	fx.putRunJSON(t, runs.RequestKey(old.Account, old.App, old.ID), old)
	refuse := true
	fx.srv.cfg.Releases = &faultStore{Store: fx.rel, put: func(key string) (bool, error) {
		if refuse && strings.HasSuffix(key, "/audited") {
			return false, errors.New("access denied")
		}
		return false, nil
	}}
	fx.srv.runSweep(ctx, time.Now())
	if left := fx.left(old.ID); len(left) == 0 {
		t.Fatal("the orphan was deleted with no row")
	}
	refuse = false
	fx.srv.runSweep(ctx, time.Now())
	if left := fx.left(old.ID); len(left) != 0 {
		t.Fatalf("the orphan survived: %q", left)
	}
	if ends := fx.runEnds(t, old.ID); len(ends) != 1 {
		t.Fatalf("run-end rows %q", ends)
	}
}

// One record that will not read does not stop expiry for the rest of the
// fleet, but it does stop the orphan phase: a run that record names could
// look like an orphan.
func TestRunSweepReadsPastAnUnreadableRecordButDeletesNoOrphan(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	putShopRecord(t, fx.consoleFixture, provision.Record{Host: "other.example.com", Channel: "stable", CreatedAt: time.Now().UTC()})
	fx.startRun(t)
	old := runs.Request{Schema: 1, ID: "run_cccccccccccccccccccccccccc", Account: release.OpsAccount, App: "shop", Host: "other.example.com", RequestedAt: time.Now().Add(-25 * time.Hour)}
	fx.putRunJSON(t, runs.RequestKey(old.Account, old.App, old.ID), old)
	unreadable := provision.RecordKey(release.OpsAccount, "shop", "other.example.com")
	broken := true
	fx.srv.cfg.Releases = &faultStore{Store: fx.rel, get: func(key string) error {
		if broken && key == unreadable {
			return errors.New("slow down")
		}
		return nil
	}}
	fx.srv.runSweep(ctx, time.Now().Add(2*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunExpired {
		t.Fatalf("one unreadable record stopped the expiry: %+v", r)
	}
	if left := fx.left(old.ID); len(left) == 0 {
		t.Fatal("an orphan was deleted on a pass that could not read every record")
	}
	broken = false
	fx.srv.runSweep(ctx, time.Now().Add(2*time.Minute))
	if left := fx.left(old.ID); len(left) != 0 {
		t.Fatalf("the orphan survived a full read: %q", left)
	}
}

// listCountingStore is a DirStore with the change index on that records every
// listing made through it, so a test can say which prefixes a pass walked.
// Its embedded DirStore keeps every optional extension (conditional reads,
// ETag listings, ModLister) a record view and the sweeps use.
type listCountingStore struct {
	*release.DirStore
	mu    sync.Mutex
	lists []string // "op prefix", in call order
}

func (c *listCountingStore) note(op, prefix string) {
	c.mu.Lock()
	c.lists = append(c.lists, op+" "+prefix)
	c.mu.Unlock()
}

// taken returns the listings made since the last call and forgets them.
func (c *listCountingStore) taken() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.lists
	c.lists = nil
	return out
}

func (c *listCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.note("List", prefix)
	return c.DirStore.List(ctx, prefix)
}

func (c *listCountingStore) ListPage(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	c.note("ListPage", prefix)
	return c.DirStore.ListPage(ctx, prefix, startAfter, limit)
}

func (c *listCountingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.note("ListDirs", prefix)
	return c.DirStore.ListDirs(ctx, prefix)
}

func (c *listCountingStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	c.note("ListMod", prefix)
	return c.DirStore.ListMod(ctx, prefix)
}

func (c *listCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	c.note("ListETags", prefix)
	return c.DirStore.ListETags(ctx, prefix)
}

// indexedDeployment swaps fx's deployment store for a listCountingStore over the
// same bucket, with the change index on, as the console's opener builds it.
func indexedDeployment(t *testing.T, fx *consoleFixture) *listCountingStore {
	t.Helper()
	d, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T", fx.rel)
	}
	ds := release.NewDirStore(d.root)
	ds.EnableChangeIndex()
	cs := &listCountingStore{DirStore: ds}
	fx.rel, fx.srv.cfg.Releases = cs, cs
	return cs
}

// armRecordView arms srv's record view over live, as cmd/console does with
// CARLOS_CHANGE_INDEX=read, and runs the backstop's first rebuild.
func armRecordView(t *testing.T, srv *Server, live release.Store) *provision.RecordView {
	t.Helper()
	v := provision.NewRecordView(live, release.NewChangeWatch(live))
	if err := v.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv.recordView = v
	return v
}

// runsListings keeps the listings under a runs/ prefix.
func runsListings(lists []string) []string {
	var out []string
	for _, l := range lists {
		if strings.Contains(l, "/runs/") {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

// Armed, the run sweep reads its records from the record view: once the
// view has caught up, a pass with nothing written lists nothing at all.
// Disarmed, the same pass walks the bucket as before the index.
func TestRunSweepReadsViewWhenArmed(t *testing.T) {
	t.Parallel()
	fx := runFixture(t)
	cs := indexedDeployment(t, fx.consoleFixture)
	ctx := context.Background()
	id := fx.startRun(t)

	cs.taken()
	fx.srv.runSweepPass(ctx, time.Now(), false)
	if lists := cs.taken(); len(lists) == 0 {
		t.Fatal("a disarmed pass listed nothing: the counter does not see the walk")
	}

	armRecordView(t, fx.srv, cs)
	// The expiry acts on the run the view holds, and its write bumps the
	// app's scope, which the next pass's refresh re-reads.
	fx.srv.runSweepPass(ctx, time.Now().Add(2*time.Minute), false)
	if r := fx.record(t).ActiveRun; r == nil || r.ID != id || r.State != provision.RunExpired {
		t.Fatalf("armed pass did not expire the run it read from the view: %+v", r)
	}
	fx.srv.runSweepPass(ctx, time.Now().Add(3*time.Minute), false)
	cs.taken()
	for i := 0; i < 2; i++ {
		fx.srv.runSweepPass(ctx, time.Now().Add(4*time.Minute), false)
	}
	if lists := cs.taken(); len(lists) != 0 {
		t.Fatalf("armed passes with nothing written listed the bucket: %q", lists)
	}
}

// putAppRecord writes an instance record of app in the operator account.
func putAppRecord(t *testing.T, s release.Store, app, host string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.Split(host, ".")[0], App: app, Account: release.OpsAccount,
		Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatal(err)
	}
}

// Between daily full sweeps, orphan housekeeping lists runs/ only for apps
// with a run-start row in the last 48 hours (codex R2-1): shop ran an hour
// ago, cafe never did, so only shop's runs/ is listed.
func TestOrphanHousekeepingListsOnlyRecentRunApps(t *testing.T) {
	t.Parallel()
	fx := runFixture(t)
	cs := indexedDeployment(t, fx.consoleFixture)
	putAppRecord(t, cs, "cafe", "cafe.example.com")
	now := time.Now()
	if err := fx.st.RecordActivity(OpsAccountID, "shop", "alice@keymail.dev", Activity{Action: "run-start"}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	armRecordView(t, fx.srv, cs)
	fx.srv.lastOrphanFull = now.Add(-time.Hour)
	cs.taken()
	fx.srv.runSweepPass(context.Background(), now, true)
	want := []string{"ListDirs " + runs.RunsPrefix(release.OpsAccount, "shop")}
	if got := runsListings(cs.taken()); !reflect.DeepEqual(got, want) {
		t.Fatalf("runs/ listings %q, want %q", got, want)
	}
	if !fx.srv.lastOrphanFull.Equal(now.Add(-time.Hour)) {
		t.Fatalf("a narrowed sweep moved the full sweep's clock to %s", fx.srv.lastOrphanFull)
	}
}

// The first housekeeping after start, and then one a day, sweeps every app
// with records, whatever the activity rows say.
func TestOrphanHousekeepingFullSweepDaily(t *testing.T) {
	t.Parallel()
	fx := runFixture(t)
	cs := indexedDeployment(t, fx.consoleFixture)
	putAppRecord(t, cs, "cafe", "cafe.example.com")
	armRecordView(t, fx.srv, cs)
	ctx := context.Background()
	all := []string{
		"ListDirs " + runs.RunsPrefix(release.OpsAccount, "cafe"),
		"ListDirs " + runs.RunsPrefix(release.OpsAccount, "shop"),
	}
	now := time.Now()

	cs.taken()
	fx.srv.runSweepPass(ctx, now, true)
	if got := runsListings(cs.taken()); !reflect.DeepEqual(got, all) {
		t.Fatalf("first housekeeping listed %q, want every app with records %q", got, all)
	}
	if !fx.srv.lastOrphanFull.Equal(now) {
		t.Fatalf("lastOrphanFull = %s after a full sweep at %s", fx.srv.lastOrphanFull, now)
	}

	fx.srv.runSweepPass(ctx, now.Add(10*time.Minute), true)
	if got := runsListings(cs.taken()); len(got) != 0 {
		t.Fatalf("housekeeping with no recent run listed %q", got)
	}

	later := now.Add(orphanFullSweepEvery + time.Minute)
	fx.srv.runSweepPass(ctx, later, true)
	if got := runsListings(cs.taken()); !reflect.DeepEqual(got, all) {
		t.Fatalf("a day later housekeeping listed %q, want %q", got, all)
	}
	if !fx.srv.lastOrphanFull.Equal(later) {
		t.Fatalf("lastOrphanFull = %s, want %s", fx.srv.lastOrphanFull, later)
	}
}

// A record migrated after the record view's snapshot was taken, by a write
// whose index bump never landed: the snapshot still holds the fieldless body
// and the bucket's slot says incarnation 1, so the judged listing over the
// snapshot omits it while the pass stays complete. Another instance keeps
// the app in the orphan phase. The run the bucket's record names is not an
// orphan: the phase confirms that against the bucket before it deletes, so
// a run requested 25 hours ago and finished since keeps its objects.
func TestRunSweepKeepsTheRunOfARecordMigratedAfterTheSnapshot(t *testing.T) {
	t.Parallel()
	fx := runFixture(t)
	root := fx.rel.(*deletableStore).root
	cs := indexedDeployment(t, fx.consoleFixture)
	ctx := context.Background()
	putAppRecord(t, cs, "shop", "other.example.com")
	id := fx.finishedRun(t)
	req, err := runs.ReadRequest(ctx, cs, release.OpsAccount, "shop", id)
	if err != nil {
		t.Fatal(err)
	}
	req.RequestedAt = time.Now().Add(-25 * time.Hour)
	reqKey := runs.RequestKey(release.OpsAccount, "shop", id)
	_, reqETag, err := cs.Get(ctx, reqKey)
	if err != nil {
		t.Fatal(err)
	}
	reqRaw, _ := json.Marshal(req)
	if _, err := cs.Put(ctx, reqKey, reqRaw, reqETag); err != nil {
		t.Fatal(err)
	}
	armRecordView(t, fx.srv, cs)

	// The migration, written past the change index (a bump that failed).
	plain := release.NewDirStore(root)
	key := provision.RecordKey(release.OpsAccount, "shop", runTestHost)
	raw, etag, err := plain.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	body["incarnation"] = 1
	migrated, _ := json.Marshal(body)
	if _, err := plain.Put(ctx, key, migrated, etag); err != nil {
		t.Fatal(err)
	}
	slot, _ := json.Marshal(provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: release.OpsAccount, App: "shop"})
	if _, err := plain.Put(ctx, provision.HostIncarnationKey(runTestHost), slot, ""); err != nil {
		t.Fatal(err)
	}

	jctx := provision.WithJudge(ctx, provision.NewLifetimeJudge())
	fx.srv.runSweepPass(jctx, time.Now(), true)
	if left := fx.left(id); len(left) == 0 {
		t.Fatal("the migrated record's run was deleted as an orphan")
	}
	if r := fx.record(t).ActiveRun; r == nil || r.ID != id {
		t.Fatalf("record's run = %+v, want %s", r, id)
	}
}

// ---- the interactive phase (rootfs apps Plan 6 Task 11) ---------------------

// ixPutGrant writes a stand-in grant object for session id of bah's shop.
func ixPutGrant(t *testing.T, fx *interactiveFx, id string) string {
	t.Helper()
	key := interactive.GrantKey(fx.acct, "shop", id)
	if _, err := fx.rel.Put(context.Background(), key, []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	return key
}

// ixHasObject reports whether key is in the bucket.
func ixHasObject(t *testing.T, fx *interactiveFx, key string) bool {
	t.Helper()
	_, _, err := fx.rel.Get(context.Background(), key)
	switch {
	case err == nil:
		return true
	case errors.Is(err, os.ErrNotExist):
		return false
	}
	t.Fatal(err)
	return false
}

// ixMarker is the session marker on host, or nil.
func ixMarker(t *testing.T, fx *interactiveFx, host string) *provision.InteractiveState {
	t.Helper()
	rec, _ := ixRecord(t, fx, host)
	return rec.Interactive
}

func TestSweepClearsMarkersOfOtherBoots(t *testing.T) {
	fx := newIxFx(t, "code-ixs-boots")
	ctx := context.Background()
	const dead = "tty_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	// Another console process's session, its PickupBy still ahead: dead by
	// its Console alone.
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
		Interactive: &provision.InteractiveState{ID: dead, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(time.Minute)}})
	deadGrant := ixPutGrant(t, fx, dead)
	// This process's session, held in the hub, past its PickupBy by the
	// pass's clock: left alone.
	const other = "other.example.com"
	ixPutRecord(t, fx, provision.Record{Host: other, Channel: "stable", Region: "uk"})
	cli := ixStartOn(t, fx, other, fx.alice)
	liveID, _ := ixSessionGrant(t, fx, other)
	liveGrant := interactive.GrantKey(fx.acct, "shop", liveID)

	fx.srv.runSweepPass(ctx, time.Now().Add(2*time.Minute), false)
	if m := ixMarker(t, fx, ixHost); m != nil {
		t.Fatalf("the other boot's marker %+v survived", m)
	}
	if ixHasObject(t, fx, deadGrant) {
		t.Fatal("the other boot's grant survived")
	}
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || evs[0].Target != ixHost || evs[0].Address != "bob@keymail.dev" {
		t.Fatalf("end rows %+v, want one for bob's session on %s", evs, ixHost)
	}
	if d := ixEndRow(t, evs[0]); d.ID != dead || d.Reason != interactive.EndLost || d.Ended.IsZero() {
		t.Fatalf("end row %+v, want %s lost", d, dead)
	}
	if m := ixMarker(t, fx, other); m == nil || m.ID != liveID {
		t.Fatalf("the held session's marker is %+v, want %s", m, liveID)
	}
	if !ixHasObject(t, fx, liveGrant) {
		t.Fatal("the held session's grant was deleted")
	}
	if st := hubState(fx.srv.interactive, liveID); st != "active" {
		t.Fatalf("hub: %q, want the held session active", st)
	}
	// A second pass writes nothing.
	fx.srv.runSweepPass(ctx, time.Now().Add(2*time.Minute), false)
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 1 {
		t.Fatalf("a second pass wrote again: %+v", evs)
	}
	cli.Close()
	ixWaitEvents(t, fx, "interactive-end", 2)
}

func TestSweepClearsThisBootsDeadMarkers(t *testing.T) {
	fx := newIxFx(t, "code-ixs-mine")
	ctx := context.Background()
	h := fx.srv.interactive
	boot := fx.srv.bootID
	now := time.Now()
	const (
		lostHost  = ixHost
		aheadHost = "other.example.com"
		endedHost = "admin.example.com"
		lostID    = "tty_cccccccccccccccccccccccccc"
		aheadID   = "tty_dddddddddddddddddddddddddd"
		endedID   = "tty_eeeeeeeeeeeeeeeeeeeeeeeeee"
	)
	put := func(host, id string, pickupBy time.Time) string {
		ixPutRecord(t, fx, provision.Record{Host: host, Channel: "stable", Region: "uk",
			Interactive: &provision.InteractiveState{ID: id, By: "alice@keymail.dev", Console: boot, PickupBy: pickupBy}})
		return ixPutGrant(t, fx, id)
	}
	// Never held here (an admission whose outcome was unknown), past its
	// PickupBy: lost.
	lostGrant := put(lostHost, lostID, now.Add(-time.Minute))
	// Never held, PickupBy ahead: left for a later pass.
	aheadGrant := put(aheadHost, aheadID, now.Add(time.Minute))
	// Ended in the hub (its end step writes its own row), past PickupBy:
	// cleared with no row.
	endedGrant := put(endedHost, endedID, now.Add(-time.Minute))
	h.mu.Lock()
	h.ended[endedID] = now.Add(time.Hour)
	h.mu.Unlock()

	fx.srv.runSweepPass(ctx, now, false)
	if m := ixMarker(t, fx, lostHost); m != nil || ixHasObject(t, fx, lostGrant) {
		t.Fatalf("the unheld past-pickup session: marker %+v, grant kept %v", m, ixHasObject(t, fx, lostGrant))
	}
	if m := ixMarker(t, fx, aheadHost); m == nil || m.ID != aheadID || !ixHasObject(t, fx, aheadGrant) {
		t.Fatalf("the session before its PickupBy: marker %+v, grant kept %v", m, ixHasObject(t, fx, aheadGrant))
	}
	if m := ixMarker(t, fx, endedHost); m != nil || ixHasObject(t, fx, endedGrant) {
		t.Fatalf("the ended session: marker %+v, grant kept %v", m, ixHasObject(t, fx, endedGrant))
	}
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || evs[0].Target != lostHost {
		t.Fatalf("end rows %+v, want one for %s", evs, lostHost)
	}
	if d := ixEndRow(t, evs[0]); d.ID != lostID || d.Reason != interactive.EndLost {
		t.Fatalf("end row %+v", d)
	}
	// Past the ahead session's PickupBy, it is lost too.
	fx.srv.runSweepPass(ctx, now.Add(2*time.Minute), false)
	if m := ixMarker(t, fx, aheadHost); m != nil || ixHasObject(t, fx, aheadGrant) {
		t.Fatalf("the session past its PickupBy: marker %+v", m)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 2 {
		t.Fatalf("end rows %+v, want two", evs)
	}
}

// An id the hub holds in endPending is the pending pass's: the marker phase
// writes nothing for it, whatever its PickupBy.
func TestSweepLeavesAPendingEndToItsOwnPass(t *testing.T) {
	fx := newIxFx(t, "code-ixs-pending")
	h := fx.srv.interactive
	const id = "tty_ffffffffffffffffffffffffff"
	m := &provision.InteractiveState{ID: id, By: "alice@keymail.dev", Console: fx.srv.bootID, PickupBy: time.Now().Add(-time.Minute)}
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Interactive: m})
	grant := ixPutGrant(t, fx, id)
	acct, err := fx.st.AccountBySqid(fx.acct)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	h.pend(&hubSession{id: id, acct: fx.acct, app: "shop", host: ixHost, by: "alice@keymail.dev", account: acct, pickupBy: m.PickupBy},
		interactive.End{Reason: interactive.EndExited, Ended: time.Now().UTC()})
	rec, _ := ixRecord(t, fx, ixHost)
	rec.Account, rec.App = fx.acct, "shop"
	fx.srv.interactiveSweep(context.Background(), []provision.Record{rec}, time.Now())
	if got := ixMarker(t, fx, ixHost); got == nil || got.ID != id || !ixHasObject(t, fx, grant) {
		t.Fatalf("the marker phase acted on a pending end: marker %+v", got)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("rows %+v", evs)
	}
	// The pass finishes it with its own End.
	fx.srv.runSweepPass(context.Background(), time.Now(), false)
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || ixEndRow(t, evs[0]).Reason != interactive.EndExited {
		t.Fatalf("rows %+v, want one exited", evs)
	}
}

// A marker the phase read that has changed since (a later admission
// replaced it, from a stale read) is not cleared: the new marker stays and
// the old grant goes. The old session's end row is written, lost, unless a
// row for that id exists already (fix round 1, P2 3).
func TestSweepWritesAReplacedMarkersEndOnce(t *testing.T) {
	fx := newIxFx(t, "code-ixs-replaced")
	const old, done = "tty_jjjjjjjjjjjjjjjjjjjjjjjjjj", "tty_kkkkkkkkkkkkkkkkkkkkkkkkkk"
	oldGrant, doneGrant := ixPutGrant(t, fx, old), ixPutGrant(t, fx, done)
	if err := fx.st.RecordActivity(fx.acctID, "shop", "bob@keymail.dev", Activity{Action: "interactive-end", TargetType: "instance", Target: ixHost,
		Detail: interactiveEndDetail(done, interactive.End{Reason: interactive.EndExited, Ended: time.Now().UTC()})}, time.Now()); err != nil {
		t.Fatal(err)
	}
	stale := func(id string) provision.Record {
		rec, _ := ixRecord(t, fx, ixHost)
		rec.Interactive = &provision.InteractiveState{ID: id, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(-time.Minute)}
		return rec
	}
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	liveID, _ := ixSessionGrant(t, fx, ixHost)
	for pass := 0; pass < 2; pass++ {
		fx.srv.interactiveSweep(context.Background(), []provision.Record{stale(old), stale(done)}, time.Now())
	}
	if m := ixMarker(t, fx, ixHost); m == nil || m.ID != liveID {
		t.Fatalf("marker %+v, want the new session %s kept", m, liveID)
	}
	if ixHasObject(t, fx, oldGrant) || ixHasObject(t, fx, doneGrant) {
		t.Fatal("a replaced session's grant survived")
	}
	if !ixHasObject(t, fx, interactive.GrantKey(fx.acct, "shop", liveID)) {
		t.Fatal("the new session's grant was deleted")
	}
	rows := map[string][]string{}
	for _, e := range ixEvents(t, fx, "interactive-end") {
		d := ixEndRow(t, e)
		rows[d.ID] = append(rows[d.ID], d.Reason)
	}
	if got := rows[old]; len(got) != 1 || got[0] != interactive.EndLost {
		t.Fatalf("rows for %s: %v, want one lost (two passes)", old, got)
	}
	if got := rows[done]; len(got) != 1 || got[0] != interactive.EndExited {
		t.Fatalf("rows for %s: %v, want its own exited only", done, got)
	}
	if len(rows) != 2 {
		t.Fatalf("rows %v", rows)
	}
	cli.Close()
	ixWaitEvents(t, fx, "interactive-end", 3)
}

// An end whose writes are in flight stays owned (fix round 1, P2 2): a
// prune and a sweep pass while its end step is held neither forget it nor
// write a lost row; the end step then writes the one row, its own.
func TestAnEndInFlightIsNotSweptAsLost(t *testing.T) {
	fx := newIxFx(t, "code-ixs-inflight")
	h := fx.srv.interactive
	entered, release := make(chan string, 1), make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	h.beforeEndWrites = func(id string) {
		entered <- id
		<-release
	}
	t.Cleanup(let) // runs before the fixture's wait for every end
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, _ := ixSessionGrant(t, fx, ixHost)
	cli.Close()
	select {
	case got := <-entered:
		if got != id {
			t.Fatalf("end step for %s, want %s", got, id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the end step never ran")
	}
	if st := hubState(h, id); st != "ending" {
		t.Fatalf("hub: %q while the end's writes are held, want ending", st)
	}
	// Past the session's PickupBy: a prune and the marker phase.
	fx.srv.runSweepPass(context.Background(), time.Now().Add(interactive.PickupWindow+time.Minute), false)
	if st := hubState(h, id); st != "ending" {
		t.Fatalf("hub: %q after a prune, want ending", st)
	}
	if m := ixMarker(t, fx, ixHost); m == nil || m.ID != id {
		t.Fatalf("marker %+v, want %s left to its end step", m, id)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("the sweep wrote %+v for an end in flight", evs)
	}
	let()
	evs := ixWaitEvents(t, fx, "interactive-end", 1)
	if d := ixEndRow(t, evs[0]); d.ID != id || d.Reason != interactive.EndCancelled {
		t.Fatalf("end row %+v, want its own cancelled", d)
	}
	ixWaitHub(t, h, id, "ended")
	fx.srv.runSweepPass(context.Background(), time.Now().Add(interactive.PickupWindow+time.Minute), false)
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 1 {
		t.Fatalf("rows %+v after a later pass, want one", evs)
	}
}

// ixAge sets key's modification time d in the past.
func ixAge(t *testing.T, fx *interactiveFx, key string, d time.Duration) {
	t.Helper()
	ds, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T", fx.rel)
	}
	at := time.Now().Add(-d)
	if err := os.Chtimes(filepath.Join(ds.root, filepath.FromSlash(key)), at, at); err != nil {
		t.Fatal(err)
	}
}

func TestSweepDeletesOrphanGrants(t *testing.T) {
	fx := newIxFx(t, "code-ixs-grants")
	ctx := context.Background()
	day := runs.KeepFor + time.Hour
	old := ixPutGrant(t, fx, "tty_gggggggggggggggggggggggggg")
	ixAge(t, fx, old, day)
	young := ixPutGrant(t, fx, "tty_hhhhhhhhhhhhhhhhhhhhhhhhhh")
	notes := interactive.Prefix(fx.acct, "shop") + "notes.txt"
	badID := interactive.Prefix(fx.acct, "shop") + "tty_short.json"
	nested := interactive.Prefix(fx.acct, "shop") + "runs/tty_iiiiiiiiiiiiiiiiiiiiiiiiii.json"
	for _, k := range []string{notes, badID, nested} {
		if _, err := fx.rel.Put(ctx, k, []byte(`{}`), ""); err != nil {
			t.Fatal(err)
		}
		ixAge(t, fx, k, day)
	}
	// A live session's grant, aged past the day: its record names it.
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	liveID, _ := ixSessionGrant(t, fx, ixHost)
	live := interactive.GrantKey(fx.acct, "shop", liveID)
	ixAge(t, fx, live, day)
	kept := func(what string, keys ...string) {
		t.Helper()
		for _, k := range keys {
			if !ixHasObject(t, fx, k) {
				t.Fatalf("%s: %s was deleted", what, k)
			}
		}
	}

	fx.srv.runSweepPass(ctx, time.Now(), false)
	kept("a pass without housekeeping", old, young, notes, badID, nested, live)

	fx.srv.cfg.Releases = plainStore{fx.rel}
	fx.srv.runSweepPass(ctx, time.Now(), true)
	fx.srv.cfg.Releases = fx.rel
	kept("a store that cannot say how old an object is", old, young, notes, badID, nested, live)

	const other = "other.example.com"
	ixPutRecord(t, fx, provision.Record{Host: other, Channel: "stable", Region: "uk"})
	unreadable := provision.RecordKey(fx.acct, "shop", other)
	ds := fx.rel.(*deletableStore)
	ds.setGetHook(func(_ context.Context, key string) error {
		if key == unreadable {
			return errors.New("slow down")
		}
		return nil
	})
	fx.srv.runSweepPass(ctx, time.Now(), true)
	kept("a pass that could not read every record", old, young, notes, badID, nested, live)
	ds.setGetHook(func(context.Context, string) error { return nil })

	fx.srv.runSweepPass(ctx, time.Now(), true)
	if ixHasObject(t, fx, old) {
		t.Fatal("a day-old grant no record names survived")
	}
	kept("a full pass", young, notes, badID, nested, live)
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("deleting an orphan grant wrote rows %+v", evs)
	}
	cli.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

// interactiveListings keeps the listings under an interactive/ prefix.
func interactiveListings(lists []string) []string {
	var out []string
	for _, l := range lists {
		if strings.Contains(l, "/interactive/") {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

// The orphan grant scan runs once a day per app, armed or not (fix round
// 1, P2 4): the first housekeeping lists every app with records, the next
// ones nothing, and a day later every app again.
func TestOrphanGrantScanRunsOncePerAppPerDay(t *testing.T) {
	for _, armed := range []bool{false, true} {
		fx := newIxFx(t, "code-ixs-daily")
		cs := indexedDeployment(t, fx.consoleFixture)
		rec := provision.Record{Schema: 1, Host: "cafe.example.com", Slug: "cafe", App: "cafe", Account: fx.acct, Channel: "stable", CreatedAt: time.Now().UTC()}
		if err := provision.CreateRecord(context.Background(), cs, rec); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.RecordActivity(fx.acctID, "shop", "alice@keymail.dev", Activity{Action: "interactive-start"}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if armed {
			armRecordView(t, fx.srv, cs)
		}
		all := []string{"ListMod " + interactive.Prefix(fx.acct, "cafe"), "ListMod " + interactive.Prefix(fx.acct, "shop")}
		now := time.Now()
		cs.taken()
		fx.srv.runSweepPass(context.Background(), now, true)
		if got := interactiveListings(cs.taken()); !reflect.DeepEqual(got, all) {
			t.Fatalf("armed %v: first housekeeping listed %q, want %q", armed, got, all)
		}
		for k := 1; k < 144; k++ {
			fx.srv.runSweepPass(context.Background(), now.Add(time.Duration(k)*10*time.Minute), true)
		}
		if got := interactiveListings(cs.taken()); len(got) != 0 {
			t.Fatalf("armed %v: housekeeping within the day listed %q", armed, got)
		}
		fx.srv.runSweepPass(context.Background(), now.Add(24*time.Hour), true)
		if got := interactiveListings(cs.taken()); !reflect.DeepEqual(got, all) {
			t.Fatalf("armed %v: a day later housekeeping listed %q, want %q", armed, got, all)
		}
	}
}

// A day's housekeeping passes for an app with no sessions, counted at the
// production deployment store's wire (an s3fake behind
// NewDeploymentS3Store): exactly one LIST page of its interactive/ prefix.
func TestOrphanGrantScanRequestsForADay(t *testing.T) {
	lat := &perfLatency{}
	fx := newInteractiveFxWith(t, 7, "code-ixs-wire", consoleFixtureOptions{WithKey: true, S3: lat})
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk"})
	prefix := interactive.Prefix(fx.acct, "shop")
	var mu sync.Mutex
	var lists, other []string
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		switch {
		case q.Get("list-type") == "2" && q.Get("prefix") == prefix:
			lists = append(lists, r.URL.RawQuery)
		case strings.Contains(r.URL.Path, "/interactive/") || strings.Contains(q.Get("prefix"), "/interactive/"):
			other = append(other, r.Method+" "+r.URL.String())
		}
		return 0, nil
	})
	defer lat.Fake().OnRequest(nil)
	now := time.Now()
	for k := 0; k < 144; k++ {
		fx.srv.runSweepPass(context.Background(), now.Add(time.Duration(k)*10*time.Minute), true)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lists) != 1 || len(other) != 0 {
		t.Fatalf("a day of housekeeping made %d LIST pages of %s (%q) and %q, want one page and nothing else", len(lists), prefix, lists, other)
	}
}

// One terminal row per session, whoever writes first (fix round 1, P2 3):
// a session whose end row is already in the audit table (here written
// ahead of it) gets no second row from its own end step.
func TestAnEndStepWritesNoSecondRow(t *testing.T) {
	fx := newIxFx(t, "code-ixs-onerow")
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, _ := ixSessionGrant(t, fx, ixHost)
	if err := fx.st.RecordActivity(fx.acctID, "shop", "alice@keymail.dev", Activity{Action: "interactive-end", TargetType: "instance", Target: ixHost,
		Detail: interactiveEndDetail(id, interactive.End{Reason: interactive.EndLost, Ended: time.Now().UTC()})}, time.Now()); err != nil {
		t.Fatal(err)
	}
	cli.Close()
	ixWaitHub(t, fx.srv.interactive, id, "ended")
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || ixEndRow(t, evs[0]).Reason != interactive.EndLost {
		t.Fatalf("end rows %+v, want the one already there", evs)
	}
	if m := ixMarker(t, fx, ixHost); m != nil || len(ixGrants(t, fx)) != 0 {
		t.Fatalf("marker %+v, grants %v: the end's other writes did not land", m, ixGrants(t, fx))
	}
}

// ---- fix round 2: end rows survive a failed check or an uncertain write ---

// ixRowsFor is the interactive-end rows of session id: their reasons.
func ixRowsFor(t *testing.T, fx *interactiveFx, id string) []string {
	t.Helper()
	var out []string
	for _, e := range ixEvents(t, fx, "interactive-end") {
		if d := ixEndRow(t, e); d.ID == id {
			out = append(out, d.Reason)
		}
	}
	return out
}

// failRowCheckOnce makes the end-row check of id fail once.
func failRowCheckOnce(fx *interactiveFx, id string) *atomic.Bool {
	var failed atomic.Bool
	fx.srv.interactive.endRowCheck = func(got string) error {
		if got == id && failed.CompareAndSwap(false, true) {
			return errors.New("injected audit lookup failure")
		}
		return nil
	}
	return &failed
}

// uncertainRecordPut lands the first session-marker write to key and then
// answers it with a transport error: an outcome the console cannot know.
type uncertainRecordPut struct {
	release.Store
	key  string
	done atomic.Bool
}

func (u *uncertainRecordPut) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := u.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == u.key && ifMatch != "" && strings.Contains(string(body), `"interactive"`) && u.done.CompareAndSwap(false, true) {
		return "", errors.New("read tcp: connection reset by peer")
	}
	return etag, err
}

// An admission whose replacing write has an unknown outcome still owes the
// replaced session its end row: it waits in endPending, and the next sweep
// pass writes it, lost, once.
func TestAnUncertainReplacementKeepsTheOldSessionsRow(t *testing.T) {
	fx := newIxFx(t, "code-ixs-uncertain")
	const dead = "tty_mmmmmmmmmmmmmmmmmmmmmmmmmm"
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
		Interactive: &provision.InteractiveState{ID: dead, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(time.Minute)}})
	fx.srv.cfg.Releases = &uncertainRecordPut{Store: fx.rel, key: provision.RecordKey(fx.acct, "shop", ixHost)}
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	ixSendOpen(t, ws, ixOpenArgv())
	if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused {
		t.Fatalf("end %+v, want refused", e)
	}
	fx.srv.interactive.sessions.Wait()
	fx.srv.cfg.Releases = fx.rel
	if m := ixMarker(t, fx, ixHost); m == nil || m.ID == dead {
		t.Fatalf("marker %+v: the uncertain write did not land, the test proves nothing", m)
	}
	if rows := ixRowsFor(t, fx, dead); len(rows) != 0 {
		t.Fatalf("rows %v before the sweep", rows)
	}
	if st := hubState(fx.srv.interactive, dead); st != "pending" {
		t.Fatalf("hub: %q, want the old session's row pending", st)
	}
	for pass := 0; pass < 2; pass++ {
		fx.srv.runSweepPass(context.Background(), time.Now(), false)
		if rows := ixRowsFor(t, fx, dead); len(rows) != 1 || rows[0] != interactive.EndLost {
			t.Fatalf("pass %d: rows for %s %v, want one lost", pass, dead, rows)
		}
	}
	evs := ixEvents(t, fx, "interactive-end")
	for _, e := range evs {
		if ixEndRow(t, e).ID == dead && e.Address != "bob@keymail.dev" {
			t.Fatalf("row %+v, want bob's", e)
		}
	}
}

// An admission that replaced a dead marker and could not check for its end
// row queues the row: the next sweep pass writes it, once.
func TestAFailedRowCheckAtAdmissionIsRetried(t *testing.T) {
	fx := newIxFx(t, "code-ixs-admitcheck")
	const dead = "tty_nnnnnnnnnnnnnnnnnnnnnnnnnn"
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
		Interactive: &provision.InteractiveState{ID: dead, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(time.Minute)}})
	failed := failRowCheckOnce(fx, dead)
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	if !failed.Load() {
		t.Fatal("the check never ran")
	}
	if rows := ixRowsFor(t, fx, dead); len(rows) != 0 {
		t.Fatalf("rows %v after a failed check", rows)
	}
	for pass := 0; pass < 2; pass++ {
		fx.srv.runSweepPass(context.Background(), time.Now(), false)
		if rows := ixRowsFor(t, fx, dead); len(rows) != 1 || rows[0] != interactive.EndLost {
			t.Fatalf("pass %d: rows for %s %v, want one lost", pass, dead, rows)
		}
	}
	cli.Close()
	ixWaitEvents(t, fx, "interactive-end", 2)
}

// The sweep cleared a dead marker and could not check for its end row: the
// row waits in endPending and the next pass writes it, once.
func TestAFailedRowCheckInTheSweepIsRetried(t *testing.T) {
	fx := newIxFx(t, "code-ixs-sweepcheck")
	const dead = "tty_pppppppppppppppppppppppppp"
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
		Interactive: &provision.InteractiveState{ID: dead, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(time.Minute)}})
	grant := ixPutGrant(t, fx, dead)
	failed := failRowCheckOnce(fx, dead)
	fx.srv.runSweepPass(context.Background(), time.Now(), false)
	if !failed.Load() {
		t.Fatal("the check never ran")
	}
	if m := ixMarker(t, fx, ixHost); m != nil || ixHasObject(t, fx, grant) {
		t.Fatalf("marker %+v, grant kept %v: the clear did not land", m, ixHasObject(t, fx, grant))
	}
	if rows := ixRowsFor(t, fx, dead); len(rows) != 0 {
		t.Fatalf("rows %v after a failed check", rows)
	}
	for pass := 0; pass < 2; pass++ {
		fx.srv.runSweepPass(context.Background(), time.Now(), false)
		if rows := ixRowsFor(t, fx, dead); len(rows) != 1 || rows[0] != interactive.EndLost {
			t.Fatalf("pass %d: rows for %s %v, want one lost", pass, dead, rows)
		}
	}
}
