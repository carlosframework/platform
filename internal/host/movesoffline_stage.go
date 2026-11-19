package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The pre-copy of an offline move (offline-staging): while the instance
// keeps serving, one source box (the stager) runs mirror rounds of its
// replica into the target's staging prefix, so the seal's own round, with
// the instance offline, copies only what changed since.
//
// A stage round is the seal's round with nothing else: the same source
// (instances/<host>/ in this box's bucket), the same destination
// (moves/<host>/ in the target's data bucket), the same receipts
// (move-receipts/<host>.json in this box's bucket) and the same mirror pair.
// The staging prefix and the receipts are keyed by host, not by move, so
// the seal finds what the stage copied with no hand-over: lease.MirrorPrefix
// skips an object only when its ETag equals the source's or a receipt for
// this exact pair still matches both sides, deletes every staged key the
// source no longer has (litestream's retention between stage and seal),
// and copies everything else. Nothing a stage round left behind is trusted
// beyond that, so a stale prefix is corrected, never sealed as it is.
//
// The round holds nothing, fences nothing and takes no lease: it reads the
// replica (its listing and the copies' reads) and writes only the target's
// staging prefix and this box's receipts object. The lease, lock.json
// included, is never touched (MirrorPrefix skips lock.json on both sides).
//
// One round runs per stage request: the record's staged_at, which the stage
// door sets and every later stage moves forward (provision.OfflineRestage).
// The stager report names the staged_at its round answered
// (StageRequest), and a pass whose stager report already answers the
// record's runs nothing, so an idle staging costs one report read a pass and
// no S3 request; a failed round is retried by running stage again. Rounds
// stop when the record leaves staging: the pass that runs a round holds the
// worker's pass lock, so this box's stopped report, which the seal door
// waits for, is written only after the last round it ran has ended.

// capOfflineStage1 is the edges-file capability a box publishes beside
// offline-move-1 when it can stage: run the pre-copy as the stager, and
// clean it up on abort. The console's stage door refuses a region holding a
// box that does not publish it.
const capOfflineStage1 = "offline-stage-1"

// offlineStageStep is the stager's step in offline-staging: one round, then
// the stager report. The stager is the box the stage door pinned on the
// record (MoveState.Stager); no other box ever writes this move's staging
// prefix, whatever the fleet looks like now (Astra round 1, finding 2).
func (w *movesWorker) offlineStageStep(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg := w.cfg
	m, host := rec.Move, rec.Host
	if cfg.Box == "" {
		return errors.New("offline move: this box has no label to report under")
	}
	if m.Stager == "" || m.Stager != cfg.Box {
		return nil
	}
	// The record again, now, under this box's pass lock: the pass's listing
	// may predate the start, and once the move has left staging no round
	// ever starts (Astra round 2, finding 1).
	cur, err := judgedRecord(ctx, s, w.cfg.Judge, rec.Account, rec.App, rec.Host)
	if err != nil {
		return fmt.Errorf("offline move %s: read the record before a stage round: %w", m.ID, err)
	}
	if cur.Move == nil || cur.Move.ID != m.ID || cur.Move.State != provision.OfflineStaging {
		return nil
	}
	rec, m = *cur, cur.Move
	var request time.Time
	if m.StagedAt != nil {
		request = m.StagedAt.UTC()
	}
	prev, err := w.ownStagerReport(ctx, s, rec)
	if err != nil {
		return fmt.Errorf("offline move %s: read the stager report: %w", m.ID, err)
	}
	if prev != nil && prev.StageRequest.Equal(request) && (prev.Phase == moves.OfflinePhaseStaged || prev.Phase == moves.OfflinePhaseFailed) {
		return nil // this request has had its round
	}
	r := moves.OfflineReport{Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleStager, Phase: moves.OfflinePhaseStaged, StageRequest: request}
	p, err := w.offlineStageRound(ctx, s, rec)
	r.At = cfg.now().UTC()
	if err != nil {
		// The progress stays what the last good round found; the error is a
		// box diagnostic the status view shows as it is.
		if prev != nil {
			p = stageProgress{replicaObjects: prev.ReplicaObjects, replicaBytes: prev.ReplicaBytes, stagedObjects: prev.StagedObjects, stagedBytes: prev.StagedBytes}
		}
		p.fill(&r)
		r.Phase, r.StageError = moves.OfflinePhaseFailed, err.Error()
		return errors.Join(fmt.Errorf("offline move %s: staging %s: %w", m.ID, host, err), writeOfflineReport(ctx, s, r))
	}
	p.fill(&r)
	if p.roundObjects > 0 {
		log.Printf("moves: %s: offline move %s: staged round: %d object(s) changed, %d bytes copied; %d of %d objects staged", host, m.ID, p.roundObjects, p.roundBytes, p.stagedObjects, p.replicaObjects)
	}
	return writeOfflineReport(ctx, s, r)
}

// stageProgress is what one stage round found.
type stageProgress struct {
	replicaObjects, stagedObjects, roundObjects int
	replicaBytes, stagedBytes, roundBytes       int64
}

func (p stageProgress) fill(r *moves.OfflineReport) {
	r.ReplicaObjects, r.ReplicaBytes = p.replicaObjects, p.replicaBytes
	r.StagedObjects, r.StagedBytes = p.stagedObjects, p.stagedBytes
	r.RoundObjects, r.RoundBytes = p.roundObjects, p.roundBytes
}

// offlineStageRound is one pre-copy round and the listing that measures it.
// It writes only to the staging destination the stage fixed on the record
// (Astra round 2, finding 2), and only while the target still publishes
// exactly that bucket and region; a target that publishes anything else is
// refused, never followed. The round's delete phase reads the record again
// first and stops if the move has left staging (finding 1).
func (w *movesWorker) offlineStageRound(ctx context.Context, s release.Store, rec provision.Record) (stageProgress, error) {
	cfg := w.cfg
	host, m := rec.Host, rec.Move
	if m.StageBucket == "" {
		return stageProgress{}, errors.New("the record names no staging bucket")
	}
	tgt, err := w.offlineTarget(ctx, s, m)
	if err != nil {
		return stageProgress{}, err
	}
	if tgt.DataBucket != m.StageBucket || tgt.DataBucketRegion != m.StageRegion {
		return stageProgress{}, fmt.Errorf("the target now publishes %s (%s), not the staging bucket %s (%s) the stage fixed", tgt.DataBucket, tgt.DataBucketRegion, m.StageBucket, m.StageRegion)
	}
	bucket, loc, region, err := cfg.tombstoneAt(host)
	if err != nil {
		return stageProgress{}, err
	}
	// The activator promotes a host's moves/<host>/ in its OWN bucket over
	// its replica on every restore (promoteStagedReplica: staging wins). A
	// staging bucket that is this box's own would have the serving
	// instance restore from a copy behind its replica, so the round refuses
	// (the stage door refuses it first).
	if m.StageBucket == bucket {
		return stageProgress{}, fmt.Errorf("the staging bucket is this box's own bucket %s; a staged copy there would replace the serving replica on its next wake", bucket)
	}
	// A storage-generations host is not moved in v1 (spec 2026-11-12
	// §6.3): refused before the round lists or copies anything.
	if err := cfg.refuseGenerationsMove(ctx, bucket, loc, region); err != nil {
		return stageProgress{}, err
	}
	mirror, err := w.offlineMirror(ctx, m.StageRegion)
	if err != nil {
		return stageProgress{}, err
	}
	gated := &stageDeleteGate{MirrorStore: mirror, check: func(ctx context.Context) error {
		cur, err := judgedRecord(ctx, s, w.cfg.Judge, rec.Account, rec.App, rec.Host)
		if err != nil {
			return fmt.Errorf("read the record before the delete phase: %w", err)
		}
		if cur.Move == nil || cur.Move.ID != m.ID || cur.Move.State != provision.OfflineStaging {
			return errors.New("the move left staging during the round; its deletes are not made")
		}
		return nil
	}}
	srcPrefix := loc + "/"
	dstPrefix := activator.MovesPrefix(host)
	receipts := lease.Receipts{Bucket: bucket, Key: activator.MoveReceiptsKey(host)}
	round, err := lease.MirrorPrefix(ctx, gated, bucket, srcPrefix, m.StageBucket, dstPrefix, receipts)
	if err != nil {
		return stageProgress{}, err
	}
	source, err := mirror.List(ctx, bucket, srcPrefix)
	if err != nil {
		return stageProgress{}, fmt.Errorf("list the replica: %w", err)
	}
	staged, err := mirror.List(ctx, m.StageBucket, dstPrefix)
	if err != nil {
		return stageProgress{}, fmt.Errorf("list the staged copy: %w", err)
	}
	p := stageProgress{roundObjects: round.Changed, roundBytes: round.BytesCopied}
	for k, o := range source {
		rel := strings.TrimPrefix(k, srcPrefix)
		if rel == "lock.json" {
			continue
		}
		p.replicaObjects++
		p.replicaBytes += o.Size
		if d, ok := staged[dstPrefix+rel]; ok && d.Size == o.Size {
			p.stagedObjects++
			p.stagedBytes += o.Size
		}
	}
	return p, nil
}

// stageDeleteGate is a stage round's mirror with one check before the
// delete phase: lease.MirrorPrefix deletes only after every copy has
// landed, so the first Delete is that phase's start, and check runs there
// once for all of the round's deletes. Its error fails every delete, so
// the round deletes nothing.
type stageDeleteGate struct {
	lease.MirrorStore
	check func(ctx context.Context) error
	once  sync.Once
	err   error
}

func (g *stageDeleteGate) Delete(ctx context.Context, bucket, key string) error {
	g.once.Do(func() { g.err = g.check(ctx) })
	if g.err != nil {
		return g.err
	}
	return g.MirrorStore.Delete(ctx, bucket, key)
}

// offlineStagerStopped is the pinned stager's stop acknowledgement, written
// in stopping and every later state up to landed, on every pass and every
// reassert tick, always under this box's pass lock (Astra round 2, finding
// 1). The record it was handed has left staging, which never comes back,
// so no stage round starts from here on (offlineStageStep reads the record
// again before one), and the round that holds the pass lock has ended
// before this runs. The seal door waits for it, fresh. The progress of the
// last round is kept.
func (w *movesWorker) offlineStagerStopped(ctx context.Context, s release.Store, rec provision.Record) error {
	m := rec.Move
	if m.StagedAt == nil || m.Stager == "" || m.Stager != w.cfg.Box {
		return nil
	}
	prev, err := w.ownStagerReport(ctx, s, rec)
	if err != nil {
		return fmt.Errorf("offline move %s: read the stager report: %w", m.ID, err)
	}
	r := moves.OfflineReport{Op: m.ID, Host: rec.Host, Box: w.cfg.Box, Role: moves.OfflineRoleStager, Phase: moves.OfflinePhaseStopped,
		At: w.cfg.now().UTC(), StageRequest: m.StagedAt.UTC()}
	if prev != nil {
		stageProgress{replicaObjects: prev.ReplicaObjects, replicaBytes: prev.ReplicaBytes, stagedObjects: prev.StagedObjects,
			stagedBytes: prev.StagedBytes, roundObjects: prev.RoundObjects, roundBytes: prev.RoundBytes}.fill(&r)
	}
	return writeOfflineReport(ctx, s, r)
}

// ownStagerReport is this box's stager report of the move, nil when it has
// written none. One that does not read as a report is an error.
func (w *movesWorker) ownStagerReport(ctx context.Context, s release.Store, rec provision.Record) (*moves.OfflineReport, error) {
	key := moves.OfflineReportKey(rec.Host, rec.Move.ID, moves.OfflineRoleStager, w.cfg.Box)
	if key == "" {
		return nil, fmt.Errorf("offline move %s: %s has no stager report key", rec.Move.ID, rec.Host)
	}
	raw, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r moves.OfflineReport
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return &r, nil
}

// offlineUnstage is the stager's part of an abort of a staged move. A move
// that carries staged_at may have staged copies whatever its reports say: a
// round can land copies and die before its report (Astra round 1, finding
// 1). So the pinned stager, and only it, deletes the target's staging
// prefix and the copy receipts and says so in its stager report (phase
// reverted), once, before its source step reports reverted. Its own last
// round has ended by then: rounds run only in staging, and both run under
// this box's pass lock. The console's finish of a staged move waits for
// that report (finding 2). A move that was never staged does nothing here,
// so an abort from stopping is what it was. The prefix deleted is this
// host's in the target's bucket, never this box's own bucket, where a
// moves/<host>/ prefix is not this move's (the stage round refuses to write
// there for the same reason).
func (w *movesWorker) offlineUnstage(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg := w.cfg
	m, host := rec.Move, rec.Host
	if m.StagedAt == nil || m.Stager == "" || m.Stager != cfg.Box {
		return nil
	}
	own, err := w.ownStagerReport(ctx, s, rec)
	if err != nil {
		return fmt.Errorf("offline move %s: read the stager report: %w", m.ID, err)
	}
	if own != nil && own.Phase == moves.OfflinePhaseReverted {
		return nil
	}
	// The destination the stage fixed on the record, never what the
	// target publishes now (Astra round 2, finding 2): reverted is written
	// only after that prefix is deleted. A stored bucket that is this box's
	// own was refused at the stage, so it is never deleted from here, and
	// nothing is acknowledged.
	if m.StageBucket == "" {
		return fmt.Errorf("offline move %s: the record names no staging bucket to clean", m.ID)
	}
	if m.StageBucket == cfg.OwnBucket {
		return fmt.Errorf("offline move %s: the stored staging bucket %s is this box's own; nothing is deleted or acknowledged", m.ID, m.StageBucket)
	}
	mirror, err := w.offlineMirror(ctx, m.StageRegion)
	if err != nil {
		return err
	}
	prefix := activator.MovesPrefix(host)
	if prefix == "moves/" || !strings.HasPrefix(prefix, "moves/") {
		return fmt.Errorf("offline move %s: no staging prefix for %s", m.ID, host)
	}
	if err := lease.DeletePrefix(ctx, mirror, m.StageBucket, prefix); err != nil {
		return fmt.Errorf("offline move %s: delete %s/%s: %w", m.ID, m.StageBucket, prefix, err)
	}
	log.Printf("moves: %s: offline move %s: the staged copy in %s/%s is deleted", host, m.ID, m.StageBucket, prefix)
	clearOfflineReceipts(ctx, mirror, cfg.OwnBucket, host)
	r := moves.OfflineReport{Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleStager, Phase: moves.OfflinePhaseReverted, At: cfg.now().UTC()}
	return writeOfflineReport(ctx, s, r)
}
