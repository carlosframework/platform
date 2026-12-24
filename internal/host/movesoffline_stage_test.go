//go:build linux

package host

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// The pre-copy (offline-staging), through offlineRound over the seal world:
// the S3 wire protocol, real litestream replicas, the real lease package and
// the production edges-file writer. A stage round copies the replica into
// the target's staging prefix with the instance serving; the seal's round
// then copies only what changed since; abort from staging removes it all.

// stagerEdges publishes b's edges file as an agent with an armed, capable
// moves worker does: the hibernate coordinates and the offline capabilities
// (offline-move-2, offline-stage-2). The stager is chosen from these.
func (sw *sealWorld) stagerEdges(b *offBox) {
	sw.t.Helper()
	ident := edgesFile{Box: b.name, Placement: b.region, DataBucket: sealIE, DataBucketRegion: sealIERegion,
		HibernationConfigured: true, ServesSharedPool: true, Capabilities: withOfflineCapability(nil, b.w.cfg.OfflineCapable)}
	if err := edgesFileWrite(context.Background(), sw.s, b.reg, ident, "", &b.last, false); err != nil {
		sw.t.Fatal(err)
	}
}

// stagePass is sw.pass with the edges file stagerEdges writes.
func (sw *sealWorld) stagePass(b *offBox) error {
	sw.t.Helper()
	b.reconcile()
	sw.stagerEdges(b)
	ctx := context.Background()
	refreshOfflineView(ctx, sw.s, b.w.cfg.Offline, nil)
	return b.w.offlineRound(ctx, sw.s, sw.record())
}

func (sw *sealWorld) mustStagePass(b *offBox) {
	sw.t.Helper()
	if err := sw.stagePass(b); err != nil {
		sw.t.Fatal(err)
	}
}

func (sw *sealWorld) stage() { sw.stageBy("ie-a") }

// stageBy stages with the stager the door pinned.
func (sw *sealWorld) stageBy(stager string) {
	sw.move(provision.OfflineStage(offID, "", "uk", "op@example.com", provision.StageTarget{Stager: stager, Bucket: sealUK, Region: sealUKRegion}, sw.clock()))
}

// restage is a second carlos move offline stage: one more round.
func (sw *sealWorld) restage() {
	sw.advance(time.Second)
	sw.move(provision.OfflineRestage(offID, sw.clock()))
}

// copySpy records the source key of every server-side copy the fake S3
// performs from now on.
type copySpy struct {
	mu   sync.Mutex
	keys []string
}

func (sw *sealWorld) spyCopies() *copySpy {
	c := &copySpy{}
	sw.fake.FailOn = func(op, key string) error {
		if op == "copy" {
			c.mu.Lock()
			c.keys = append(c.keys, key)
			c.mu.Unlock()
		}
		return nil
	}
	sw.t.Cleanup(func() { sw.fake.FailOn = nil })
	return c
}

func (c *copySpy) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.keys
	c.keys = nil
	return out
}

// replicaRel is the replica's listing by key relative to its prefix, lock
// aside; stagedRel the staging prefix's the same way.
func (sw *sealWorld) replicaRel() map[string]lease.MirrorObject {
	prefix := sealPrefix + "/" + offHost + "/"
	out := map[string]lease.MirrorObject{}
	for k, o := range sw.list(sealIE, prefix) {
		if rel := strings.TrimPrefix(k, prefix); rel != "lock.json" {
			out[rel] = o
		}
	}
	return out
}

func (sw *sealWorld) stagedRel() map[string]lease.MirrorObject {
	out := map[string]lease.MirrorObject{}
	prefix := moves.OfflineReplicaPrefix(offHost, offID)
	for k, o := range sw.list(sealUK, prefix) {
		out[strings.TrimPrefix(k, prefix)] = o
	}
	return out
}

func sameSizes(t *testing.T, staged, replica map[string]lease.MirrorObject) {
	t.Helper()
	if len(staged) != len(replica) {
		t.Fatalf("staged %d objects, replica %d", len(staged), len(replica))
	}
	for rel, o := range replica {
		if s, ok := staged[rel]; !ok || s.Size != o.Size {
			t.Fatalf("%s: staged %+v (%v), replica %+v", rel, s, ok, o)
		}
	}
}

func TestOfflineStageThenStartThenSealSkipsThePreCopy(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	ieB := sw.sourceBox("ie-b")
	sw.instance(ie)
	ctx := context.Background()
	// Stale objects in the staging prefix: a file under a replica key with
	// other bytes, and one the replica never had.
	// Neither may survive into the seal.
	for rel := range sw.replicaRel() {
		sw.fake.Put(sealUK, moves.OfflineReplicaPrefix(offHost, offID)+rel, []byte("stale bytes"))
		break
	}
	sw.fake.Put(sealUK, moves.OfflineReplicaPrefix(offHost, offID)+"0000/stale-extra.ltx", []byte("stale"))
	owner0, expires0, gen0 := sw.lock()

	sw.stage()
	spy := sw.spyCopies()
	sw.stagerEdges(ie)    // both boxes publish the capability,
	sw.mustStagePass(ieB) // and ie-b is not the stager: it does nothing
	if _, ok := sw.reportIf(moves.OfflineRoleStager, "ie-b"); ok || len(spy.take()) != 0 {
		t.Fatal("a box that is not the stager staged")
	}
	sw.mustStagePass(ie)
	first := spy.take()
	replica := sw.replicaRel()
	sameSizes(t, sw.stagedRel(), replica)
	r := sw.report(moves.OfflineRoleStager, "ie-a")
	if r.Phase != moves.OfflinePhaseStaged || r.ReplicaObjects != len(replica) || r.StagedObjects != len(replica) || r.RoundBytes == 0 || r.StagedBytes != r.ReplicaBytes || r.StageError != "" {
		t.Fatalf("stager report %+v (replica %d objects)", r, len(replica))
	}
	if len(first) != len(replica) {
		t.Fatalf("the first round made %d copies, want %d", len(first), len(replica))
	}
	if staged := sw.record().Move.StagedAt; staged == nil || !r.StageRequest.Equal(*staged) {
		t.Fatalf("the round answered %v, the request is %v", r.StageRequest, staged)
	}
	// One round per request: an idle pass copies, lists and writes nothing.
	snap := sw.fake.Snapshot()
	sw.mustStagePass(ie)
	if len(spy.take()) != 0 || sw.fake.Snapshot() != snap {
		t.Fatal("a pass with no new stage request ran a round")
	}
	if again := sw.report(moves.OfflineRoleStager, "ie-a"); !again.At.Equal(r.At) {
		t.Fatal("a pass with no new stage request rewrote the stager report")
	}

	// Staging held, fenced and leased nothing: the row serves, no fence,
	// the lease is as it was, and a wake takes it.
	if rt := ie.row(offHost); rt == nil || rt.HoldOp != "" {
		t.Fatalf("row %+v during staging", rt)
	}
	if ie.svc.Fenced(offHost) {
		t.Fatal("fenced during staging")
	}
	if owner, expires, gen := sw.lock(); owner != owner0 || !expires.Equal(expires0) || gen != gen0 {
		t.Fatalf("the lease changed during staging: %s %s %d, was %s %s %d", owner, expires, gen, owner0, expires0, gen0)
	}
	h, err := acquireAsAWake(ctx)
	if err != nil {
		t.Fatalf("a wake during staging: %v", err)
	}
	h.Release(ctx)

	// The instance keeps writing; a second round copies only what is new.
	sw.writeRows(ie, sw.dbPath(ie), 20, 40, true)
	before := sw.stagedRel()
	sw.restage()
	sw.mustStagePass(ie)
	second := spy.take()
	fresh := 0
	for rel, o := range sw.replicaRel() {
		if s, ok := before[rel]; !ok || s.Size != o.Size {
			fresh++
		}
	}
	if fresh == 0 || len(second) != fresh {
		t.Fatalf("the second round made %d copies, want the %d new objects", len(second), fresh)
	}
	sameSizes(t, sw.stagedRel(), sw.replicaRel())

	// A replica file that came and went between rounds (retention): the
	// seal's round removes it from staging.
	retired := sealPrefix + "/" + offHost + "/scratch/retired.bin"
	sw.fake.Put(sealIE, retired, []byte("gone before the seal"))
	sw.restage()
	sw.mustStagePass(ie)
	spy.take()
	if _, ok := sw.stagedRel()["scratch/retired.bin"]; !ok {
		t.Fatal("fixture: the retired file was not staged")
	}
	sw.fake.BareDelete(sealIE, retired)

	// Start: the stage's objects are in place, and the seal's round copies
	// only what changed since the last stage round.
	preStaged := sw.stagedRel()
	preReplica := sw.replicaRel()
	sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
	ie.tick()
	ieB.tick()
	sw.move(provision.OfflineSeal(offID, "ie-a", []string{"ie-a", "ie-b"}))
	spy.take()
	sw.mustPass(ie)
	if st := sw.record().Move.State; st != provision.OfflineSealed {
		t.Fatalf("state %s, want sealed", st)
	}
	sealCopies := spy.take()
	// Litestream's compaction decides how many files the checkpoint adds,
	// so the count of the seal's copies is not fixed. What is: at least one
	// object the stage copied is still in the replica, unchanged, and the
	// seal copied none of those (the loop below).
	kept := 0
	atSeal := sw.replicaRel()
	for rel, o := range atSeal {
		if s, ok := preStaged[rel]; ok && s.Size == o.Size && preReplica[rel].ETag == o.ETag {
			kept++
		}
	}
	if kept == 0 {
		t.Fatal("fixture: no pre-copied object survived to the seal, so nothing shows a skip")
	}
	t.Logf("the seal copied %d of %d objects; %d were pre-copied and skipped", len(sealCopies), len(sw.replicaRel()), kept)
	// A recopy is wrong only for an object the replica still holds as the
	// stage copied it. Litestream rewrites a snapshot under the same key
	// (0009/<range>.ltx, same size, a new header timestamp) when its
	// compaction runs again, and then the seal must copy it: comparing
	// against the replica as it was at the stage alone failed whenever that
	// rewrite landed in between (here at -cpu 4 without load, 3 of 9).
	for _, k := range sealCopies {
		rel := strings.TrimPrefix(k, sealPrefix+"/"+offHost+"/")
		s, staged := preStaged[rel]
		o, listed := preReplica[rel]
		now, still := atSeal[rel]
		if staged && listed && still && s.Size == o.Size && s.ETag == o.ETag && now.ETag == o.ETag && now.Size == o.Size {
			t.Fatalf("the seal recopied %s, which the stage had copied", rel)
		}
	}
	seal, _, ok := sw.sealRecord()
	if !ok {
		t.Fatal("no seal")
	}
	if _, ok := seal.Staged["scratch/retired.bin"]; ok {
		t.Fatal("the seal kept a staged file the replica no longer has")
	}
	if _, ok := seal.Staged["0000/stale-extra.ltx"]; ok {
		t.Fatal("the seal kept the stale prefix's extra file")
	}
	sameSizes(t, sw.stagedRel(), sw.replicaRel())
	// The staged copy restores to every row written while staging.
	restored := t.TempDir() + "/restored.db"
	if ok, err := lease.Restore(ctx, restored, sealUK, strings.TrimSuffix(moves.OfflineReplicaPrefix(offHost, offID), "/"), sealUKRegion); err != nil || !ok {
		t.Fatalf("restore the staged copy: %v %v", ok, err)
	}
	if n := countRows(t, restored); n != 40 {
		t.Fatalf("the staged copy holds %d rows, want 40", n)
	}
}

// Abort from staging: the stager deletes the staged copy and the receipts
// before it reports reverted, every other source box reports reverted as
// for any abort, and finish ends a move that was never offline. Nothing the
// move did not write is touched.
func TestOfflineAbortFromStagingRemovesTheStagedCopy(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.mustStagePass(ie)
	if len(sw.stagedRel()) == 0 {
		t.Fatal("fixture: nothing staged")
	}
	// Receipts, as a round over a multipart source leaves them, and
	// neighbours the abort must not touch.
	sw.fake.Put(sealIE, activator.MoveReceiptsKey(offHost), []byte(`{"v":1}`))
	sw.fake.Put(sealUK, "moves/other.example.com/0000/x.ltx", []byte("x"))
	// Another move's leftover, where no offline move of ours writes.
	leftover := activator.MovesPrefix(offHost) + "0000/x.ltx"
	sw.fake.Put(sealUK, leftover, []byte("x"))
	replica := sw.replicaRel()

	sw.abort()
	sw.mustStagePass(ie)
	if n := len(sw.stagedRel()); n != 0 {
		t.Fatalf("%d staged objects left after the abort", n)
	}
	if _, ok := sw.fake.Current(sealUK, leftover); !ok {
		t.Fatal("the abort deleted another move's leftover")
	}
	if _, ok := sw.fake.Current(sealIE, activator.MoveReceiptsKey(offHost)); ok {
		t.Fatal("the receipts are still there")
	}
	if _, ok := sw.fake.Current(sealUK, "moves/other.example.com/0000/x.ltx"); !ok {
		t.Fatal("the abort deleted another host's staging")
	}
	if got := sw.replicaRel(); len(got) != len(replica) {
		t.Fatalf("the replica changed: %d objects, was %d", len(got), len(replica))
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("stager report %+v", r)
	}
	if r := sw.report(moves.OfflineRoleSource, "ie-a"); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("source report %+v", r)
	}
	// Again: nothing in the buckets changes.
	snap := sw.fake.Snapshot()
	sw.mustStagePass(ie)
	if sw.fake.Snapshot() != snap {
		t.Fatal("a second revert pass wrote to the buckets")
	}
	rec := sw.move(provision.OfflineFinish(offID, sw.clock()))
	if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != provision.OfflineOutcomeAborted || rec.LastMove.OfflineS != 0 {
		t.Fatalf("finish: %+v", rec.LastMove)
	}
	if rt := ie.row(offHost); rt == nil || rt.HoldOp != "" {
		t.Fatalf("row %+v after the abort", rt)
	}
}

// A staging bucket that is the source's own would have the serving instance
// restore from the staged copy (the activator's staging wins). The stage
// door refuses it (MV-O191); a record that names it anyway (written by
// hand) gets a refusing round that writes nothing, and a cleanup that
// deletes and acknowledges nothing.
func TestOfflineStageRefusesTheSourcesOwnBucket(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.publishTarget(sealIE, sealIERegion)
	sw.move(provision.OfflineStage(offID, "", "uk", "op@example.com", provision.StageTarget{Stager: "ie-a", Bucket: sealIE, Region: sealIERegion}, sw.clock()))
	if err := sw.stagePass(ie); err == nil {
		t.Fatal("staged into the source's own bucket")
	}
	if n := len(sw.list(sealIE, "moves/")); n != 0 {
		t.Fatalf("%d objects staged into the source's bucket", n)
	}
	r := sw.report(moves.OfflineRoleStager, "ie-a")
	if r.Phase != moves.OfflinePhaseFailed || !strings.Contains(r.StageError, "own bucket") {
		t.Fatalf("stager report %+v", r)
	}
	sw.abort()
	if err := sw.stagePass(ie); err == nil {
		t.Fatal("an abort acknowledged a cleanup of the source's own bucket")
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase == moves.OfflinePhaseReverted {
		t.Fatal("reverted written for a staging bucket that was never cleaned")
	}
}

// Astra round 1, finding 1: a round that copied and then never wrote its
// report (the box crashed, or the report write failed) still leaves its
// copy to the abort. Cleanup follows the record's staged_at, never the
// reports.
func TestOfflineAbortCleansARoundThatNeverReported(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.stagerEdges(ie)
	// The round's copies land; the box dies before its report.
	if _, err := ie.w.offlineStageRound(context.Background(), sw.s, sw.record()); err != nil {
		t.Fatal(err)
	}
	if len(sw.stagedRel()) == 0 {
		t.Fatal("fixture: nothing staged")
	}
	if _, ok := sw.reportIf(moves.OfflineRoleStager, "ie-a"); ok {
		t.Fatal("fixture: the round reported")
	}
	sw.abort()
	sw.mustStagePass(ie)
	if n := len(sw.stagedRel()); n != 0 {
		t.Fatalf("%d staged objects left by a round that never reported", n)
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("stager report %+v", r)
	}
}

// Astra round 1, finding 2: a box that joins mid-move, lexically before the
// stager, never stages and never cleans for it. Only the pinned stager
// writes the staging prefix, so its cleanup, after its own last round, is
// the one that counts.
func TestOfflineAbortWaitsForThePinnedStager(t *testing.T) {
	sw := newSealWorld(t)
	sw.instance(sw.ie)
	ieB := sw.sourceBox("ie-b")
	sw.stageBy("ie-b")
	sw.mustStagePass(ieB)
	if r := sw.report(moves.OfflineRoleStager, "ie-b"); r.Phase != moves.OfflinePhaseStaged {
		t.Fatalf("stager report %+v", r)
	}
	// ie-a joins, publishing the capability, and the operator stages again.
	sw.stagerEdges(sw.ie)
	sw.restage()
	spy := sw.spyCopies()
	sw.mustStagePass(sw.ie)
	if _, ok := sw.reportIf(moves.OfflineRoleStager, "ie-a"); ok || len(spy.take()) != 0 {
		t.Fatal("a box that is not the pinned stager staged")
	}
	sw.abort()
	sw.mustStagePass(sw.ie) // ie-a's revert: not its copy to remove
	if _, ok := sw.reportIf(moves.OfflineRoleStager, "ie-a"); ok {
		t.Fatal("a box that is not the pinned stager acknowledged the cleanup")
	}
	// ie-b's round, which began before the abort, lands its copies now.
	sw.fake.Put(sealIE, sealPrefix+"/"+offHost+"/scratch/late.bin", []byte("late"))
	if _, err := ieB.w.offlineStageRound(context.Background(), sw.s, sw.record()); err != nil {
		t.Fatal(err)
	}
	if len(sw.stagedRel()) == 0 {
		t.Fatal("fixture: the late round staged nothing")
	}
	sw.mustStagePass(ieB) // the pinned stager's revert, after its last round
	if n := len(sw.stagedRel()); n != 0 {
		t.Fatalf("%d staged objects left after the pinned stager's cleanup", n)
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-b"); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("stager report %+v", r)
	}
}

// ---- Astra round 2 ----

// publishTarget republishes the target box's edges file with bucket in
// region: a target replaced or reconfigured after the stage.
func (sw *sealWorld) publishTarget(bucket, region string) {
	sw.t.Helper()
	var last []byte
	if err := edgesFileWrite(context.Background(), sw.s, sw.uk.reg, edgesFile{Box: "uk-box", Placement: "uk", DataBucket: bucket, DataBucketRegion: region}, "", &last, false); err != nil {
		sw.t.Fatal(err)
	}
}

// Finding 1: once the move has left staging, the stager never starts a
// round, even on a pass that read the record while it was still staging.
func TestOfflineStageNoRoundAfterTheMoveLeftStaging(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.mustStagePass(ie)
	sw.restage()
	stale := sw.record() // a pass's listing, read while still staging
	sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
	sw.fake.Put(sealIE, sealPrefix+"/"+offHost+"/scratch/new.bin", []byte("new"))
	spy := sw.spyCopies()
	if err := ie.w.offlineRound(context.Background(), sw.s, stale); err != nil {
		t.Fatal(err)
	}
	if n := len(spy.take()); n != 0 {
		t.Fatalf("a round made %d copies after the move left staging", n)
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.StageRequest.Equal(*stale.Move.StagedAt) {
		t.Fatal("the stager answered a request after the move left staging")
	}
}

// Finding 1: a round the start overtakes deletes nothing. The delete phase
// reads the record again first, and a move that has left staging stops the
// round there: an object the seal's checkpoint added must never be removed
// by a stage round.
func TestOfflineStageRoundDeletesNothingOnceTheMoveLeftStaging(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.mustStagePass(ie)
	// An object only the staging prefix has (the round would delete it),
	// and a new replica object (the round copies it, and the start lands
	// during that copy).
	extra := moves.OfflineReplicaPrefix(offHost, offID) + "0000/added-by-the-seal.ltx"
	sw.fake.Put(sealUK, extra, []byte("the seal's"))
	sw.fake.Put(sealIE, sealPrefix+"/"+offHost+"/scratch/new.bin", []byte("new"))
	sw.restage()
	var once sync.Once
	sw.fake.FailOn = func(op, key string) error {
		if op == "copy" {
			once.Do(func() {
				go func() { // the operator's start, while the copy is in flight
					_, _ = provision.SetRecordMove(context.Background(), sw.s, sw.acct, "app", offHost,
						provision.OfflineStartStaged(offID, "op@example.com", time.Now()))
				}()
				time.Sleep(200 * time.Millisecond)
			})
		}
		return nil
	}
	t.Cleanup(func() { sw.fake.FailOn = nil })
	_ = ie.w.offlineRound(context.Background(), sw.s, sw.record())
	if sw.record().Move.State != provision.OfflineStopping {
		t.Fatal("fixture: the start did not land during the round")
	}
	if _, ok := sw.fake.Current(sealUK, extra); !ok {
		t.Fatal("a stage round deleted from the staging prefix after the move left staging")
	}
}

// Finding 1: in stopping and on, the pinned stager says, on every pass and
// under its pass lock, that no round is in flight and none will start.
func TestOfflineStagerAcknowledgesItHasStopped(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.mustStagePass(ie)
	sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
	ie.tick()
	r := sw.report(moves.OfflineRoleStager, "ie-a")
	if r.Phase != moves.OfflinePhaseStopped || !r.At.Equal(sw.clock()) || r.StagedObjects == 0 {
		t.Fatalf("stager report %+v, want stopped now with its progress kept", r)
	}
}

// Finding 2: cleanup deletes from the destination the stage fixed on the
// record, whatever the target publishes now, and says reverted only then.
func TestOfflineAbortCleansTheStoredDestination(t *testing.T) {
	for _, c := range []struct {
		name           string
		bucket, region string
	}{
		{"a replaced target", "data-uk-new", sealUKRegion},
		{"a target that now publishes the source's own bucket", sealIE, sealIERegion},
	} {
		t.Run(c.name, func(t *testing.T) {
			sw := newSealWorld(t)
			sw.fake.AddBucket("data-uk-new")
			ie := sw.ie
			sw.instance(ie)
			sw.stage()
			sw.mustStagePass(ie)
			if len(sw.stagedRel()) == 0 {
				t.Fatal("fixture: nothing staged")
			}
			sw.publishTarget(c.bucket, c.region)
			sw.abort()
			sw.mustStagePass(ie)
			if n := len(sw.stagedRel()); n != 0 {
				t.Fatalf("%d objects left in the stored staging bucket %s", n, sealUK)
			}
			if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseReverted {
				t.Fatalf("stager report %+v", r)
			}
			if got := sw.replicaRel(); len(got) == 0 {
				t.Fatal("the cleanup touched the source's replica")
			}
		})
	}
}

// Finding 2: a stage round never follows a target that now publishes other
// coordinates than the stored ones. It refuses and writes nowhere.
func TestOfflineStageRoundRefusesChangedCoordinates(t *testing.T) {
	sw := newSealWorld(t)
	sw.fake.AddBucket("data-uk-new")
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.publishTarget("data-uk-new", sealUKRegion)
	if err := sw.stagePass(ie); err == nil {
		t.Fatal("staged with changed coordinates")
	}
	if n := len(sw.list("data-uk-new", "moves/")); n != 0 {
		t.Fatalf("%d objects staged into the new bucket", n)
	}
	if n := len(sw.stagedRel()); n != 0 {
		t.Fatalf("%d objects staged at all", n)
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseFailed {
		t.Fatalf("stager report %+v", r)
	}
}
