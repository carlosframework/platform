package host

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The residence-move worker (issue #331, instance-move spec): everything a
// move does to DATA happens here, on the SOURCE box — the box whose
// CARLOS_REGION matches the record's region for as long as the move is in
// flight. The console only writes requests; the target box only restores.
//
// One pass = one delta round per in-flight move. The caller runs it on the
// same trigger as the reconcile pass (serial bumps land in seconds via
// carlos-adopt.path), and prepare's convergence is the round-over-round
// shrinking of the delta, not a resident goroutine — restart-safe because
// every step derives from the record and the buckets.
//
// The cut ordering is the never-two-writers argument, mechanically:
//
//	route Status "moving"   (edge stops serving; RetireExcept stops the child)
//	→ child quiesced        (Quiesced(host) — retries next pass until true)
//	→ final mirror round    (own replica is byte-final; staging matches it)
//	→ local purge           (the warm-cache trap: a stale local file must
//	                         never resurrect a moved-away history)
//	→ CAS flip+clear        (Region=To, Move=nil, ONE write — the last act)
//
// Every step is idempotent; a box that dies mid-cut resumes at the top and
// falls through the already-done steps.

// armedMoveCfg is RunAgent's one write; runMovesPass' reads are its only
// other touch. An atomic pointer rather than plain assignment because the
// arm happens on RunAgent's goroutine and the passes run on the converge
// and instances loops.
var armedMoveCfg atomic.Pointer[moveCfg]

// armMovesPass wires the worker with what only RunAgent has in hand: the
// activator's hibernate coordinates (the own-bucket side of every mirror),
// the data dir the cut purges, the registry the cut quiesces through, and
// the service that answers whether a child is down. Called once, before
// svc.Start.
func armMovesPass(hib activator.Config, dataDir string, reg *registry.Registry, svc *activator.Service) {
	cfg := moveCfg{
		Region:          strings.TrimSpace(os.Getenv("CARLOS_REGION")),
		OwnBucket:       hib.Bucket,
		OwnBucketRegion: hib.Region,
		OwnPrefix:       hib.Prefix,
		DataDir:         dataDir,
		Mirror: func(ctx context.Context, dstRegion string) (lease.MirrorStore, error) {
			return lease.NewS3Mirror(ctx, hib.Region, dstRegion)
		},
		Quiesced:  svc.Quiesced,
		SetStatus: reg.SetStatus,
		OwnsRoute: func(host string) bool {
			rt, err := reg.Get(host)
			return err == nil && rt != nil && rt.Provisioned
		},
		Checkpoint: func(ctx context.Context, dbPath string) error {
			host := strings.TrimSuffix(filepath.Base(dbPath), ".db")
			rep, err := lease.ReplicateWithLease(ctx, dbPath, hib.Bucket, activator.HibernatePrefix(hib.Prefix, host), hib.Region)
			if err != nil {
				return err
			}
			defer rep.Close(ctx)
			return rep.SyncAndWait(ctx)
		},
		Now: time.Now,
	}
	armedMoveCfg.Store(&cfg)
}

// runMovesPass is the loops' call: inert until armed (no activator = no
// exec instances = nothing this box could ever move).
func runMovesPass(ctx context.Context, s release.Store) {
	cfg := armedMoveCfg.Load()
	if cfg == nil || s == nil {
		return
	}
	if err := movesPass(ctx, s, *cfg); err != nil {
		log.Printf("agent: moves pass: %v", err)
	}
}

// moveCfg carries what the worker needs, injectable for tests.
type moveCfg struct {
	Region          string // this box's placement code, "" included (the home)
	OwnBucket       string // CARLOS_HIBERNATE_BUCKET
	OwnBucketRegion string // CARLOS_HIBERNATE_REGION
	OwnPrefix       string // CARLOS_HIBERNATE_PREFIX ("instances" in production)
	DataDir         string // /data — where the local DB lives
	Mirror          func(ctx context.Context, dstRegion string) (lease.MirrorStore, error)
	Quiesced        func(host string) bool
	SetStatus       func(host, status string) error
	// OwnsRoute answers whether THIS box's registry serves the host
	// (review round 1): region equality alone would let a standby or
	// second same-region box drive a cut whose child runs on its sibling —
	// each box has its OWN registry, so the sibling's Quiesced is
	// trivially, wrongly true. The box that owns the route owns the move.
	OwnsRoute func(host string) bool
	// Checkpoint re-replicates the LOCAL DB to the own bucket and waits
	// (review round 1): the activator's stop logs — and swallows — a failed
	// final checkpoint, because pre-move the local warm cache made that
	// safe. The cut deletes the warm cache, so it must first prove the own
	// replica really carries the tail. Nil skips (tests without S3).
	Checkpoint func(ctx context.Context, dbPath string) error
	Now        func() time.Time
}

// moveTarget is one box's coordinates as its edges file publishes them.
type moveTarget struct {
	Placement        string `json:"placement"`
	DataBucket       string `json:"data_bucket"`
	DataBucketRegion string `json:"data_bucket_region"`
	EIP              string `json:"eip"`
	V                int    `json:"v"`
	Box              string `json:"box"`
}

// movesPass runs one round over every in-flight move this box owns.
func movesPass(ctx context.Context, s release.Store, cfg moveCfg) error {
	recs, err := provision.ListAllRecords(ctx, s)
	if err != nil {
		return fmt.Errorf("moves: list records: %w", err)
	}
	var targets map[string]moveTarget // lazy: most passes carry no move
	for _, rec := range recs {
		if rec.Move == nil || rec.Region != cfg.Region {
			continue
		}
		// The rails the console's moveGate also holds (and this side must
		// re-hold — records have other writers): only an activator-managed
		// exec instance's state is this worker's to ship. A pooled record's
		// data lives on the pool's box, not this one (v1 refuses the whole
		// class), and a non-hibernating instance runs OUTSIDE the activator
		// — Quiesced would answer true over a live, writing process.
		if rec.Pool != "" || !rec.HibernateOrDefault() || (rec.Kind != "" && rec.Kind != "instance") {
			continue
		}
		if cfg.OwnsRoute != nil && !cfg.OwnsRoute(rec.Host) {
			continue // another box's child; its owner drives the move
		}
		if targets == nil {
			if targets, err = moveTargets(ctx, s); err != nil {
				log.Printf("moves: %v — every in-flight move waits for the next pass", err)
				return nil
			}
		}
		if err := runMoveRound(ctx, s, cfg, rec, targets); err != nil {
			// One move's trouble must not starve its neighbours — and a
			// PERSISTENT one (an unapplied staging grant's AccessDenied,
			// review round 1) must not flood the journal at the fast
			// converge loop's cadence: once a minute per host is plenty.
			logMoveTrouble(rec.Host, err)
		}
	}
	return nil
}

// moveTargets folds the fleet's edges files into placement → coordinates.
// A duplicate placement code keeps the lexically-first box (deterministic
// everywhere, same rule as foldHomes) — and a target with no data bucket is
// simply absent, which runMoveRound reports per-move.
func moveTargets(ctx context.Context, s release.Store) (map[string]moveTarget, error) {
	bodies, err := loadEdgesFileBodies(ctx, s)
	if err != nil {
		return nil, err
	}
	out := map[string]moveTarget{}
	for _, body := range bodies {
		var t moveTarget
		if err := json.Unmarshal(body, &t); err != nil || t.V < 1 || t.Placement == "" || t.DataBucket == "" {
			continue
		}
		if prev, dup := out[t.Placement]; dup && prev.Box <= t.Box {
			continue
		}
		out[t.Placement] = t
	}
	return out, nil
}

func runMoveRound(ctx context.Context, s release.Store, cfg moveCfg, rec provision.Record, targets map[string]moveTarget) error {
	tgt, ok := targets[rec.Move.To]
	if !ok {
		return fmt.Errorf("target region %s publishes no data bucket yet — waiting", rec.Move.To)
	}
	m, err := cfg.Mirror(ctx, tgt.DataBucketRegion)
	if err != nil {
		return fmt.Errorf("mirror client for %s: %w", tgt.DataBucketRegion, err)
	}
	srcPrefix := activator.HibernatePrefix(cfg.OwnPrefix, rec.Host)
	dstPrefix := activator.MovesPrefix(rec.Host)

	switch rec.Move.State {
	case provision.MovePreparing, provision.MoveReady:
		changed, err := lease.MirrorPrefix(ctx, m, cfg.OwnBucket, srcPrefix, tgt.DataBucket, dstPrefix)
		if err != nil {
			return err
		}
		if rec.Move.State == provision.MovePreparing && changed == 0 {
			err := provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.MovePromoteReady(cfg.Now()))
			if err != nil && !isMoveConflict(err) {
				return err
			}
			nudgeSerial(ctx, s)
			log.Printf("moves: %s: staged replica caught up in %s/%s — ready to cut", rec.Host, tgt.DataBucket, dstPrefix)
		}
		return nil

	case provision.MoveAborting:
		// Abort's box half: delete the staged copy, THEN clear the move —
		// a lingering staging would win a later landing on the target
		// (staging-wins, activator.promoteStagedReplica).
		staged, err := m.List(ctx, tgt.DataBucket, dstPrefix)
		if err != nil {
			return err
		}
		for k := range staged {
			if err := m.Delete(ctx, tgt.DataBucket, k); err != nil {
				return err
			}
		}
		err = provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.MoveAbortComplete())
		if err != nil && !isMoveConflict(err) {
			return err
		}
		nudgeSerial(ctx, s)
		log.Printf("moves: %s: abort complete — staged copy deleted, instance stays in %q", rec.Host, rec.Region)
		return nil

	case provision.MoveCutting:
		// Step 1+2: quiesce. SetStatus is idempotent; a route already
		// "moving" (a resumed cut) just re-writes the word.
		if err := cfg.SetStatus(rec.Host, "moving"); err != nil {
			return fmt.Errorf("set route status: %w", err)
		}
		if !cfg.Quiesced(rec.Host) {
			if _, done := movingStatusNudged.LoadOrStore(rec.Host, true); !done {
				nudgeSerial(ctx, s)
			}
			return nil // the retire is in flight; the nudged pass re-enters here
		}
		// Step 3: prove the own replica carries the tail. The activator's
		// stop SWALLOWS a failed final checkpoint (safe pre-move: the warm
		// cache stood behind it; fatal here: step 5 deletes that cache).
		// Re-checkpointing an already-synced DB is cheap and idempotent; a
		// held lease (the child not fully released) or an S3 blip returns
		// an error and the pass retries.
		dbPath := filepath.Join(cfg.DataDir, rec.Host+".db")
		if cfg.Checkpoint != nil {
			if _, statErr := os.Stat(dbPath); statErr == nil {
				if err := cfg.Checkpoint(ctx, dbPath); err != nil {
					return fmt.Errorf("final checkpoint: %w", err)
				}
			}
		}
		// Step 4: the byte-final mirror round.
		if _, err := lease.MirrorPrefix(ctx, m, cfg.OwnBucket, srcPrefix, tgt.DataBucket, dstPrefix); err != nil {
			return err
		}
		// Step 5: the warm-cache purge.
		activator.PurgeLocalDBArtifacts(dbPath, true)
		// Step 6: the last act — Region flips, Move clears, one write.
		err := provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.MoveComplete())
		if err != nil && !isMoveConflict(err) {
			return err
		}
		movingStatusNudged.Delete(rec.Host)
		// The flip's nudge is what turns the TARGET's mint from a
		// 5-minute wait into a seconds-cadence converge.
		nudgeSerial(ctx, s)
		log.Printf("moves: %s: cut complete — now homed in %s (route retires on the next reconcile pass)", rec.Host, rec.Move.To)
		return nil
	}
	return nil
}

// nudgeSerial bumps control/serial after a box-side move write, so the
// NEXT actor — this box's own cut continuation, the target's mint, the
// tenant's poll — reacts on the fast-converge path instead of the 5-minute
// floor. The live rehearsal measured that floor three times over in one
// cut (status→quiesce→flip 331s, target mint+wake 700s); with the nudge,
// each hop is a serial-triggered pass. Best-effort like the console's own
// bumpSerial: a failed bump costs cadence, never correctness.
func nudgeSerial(ctx context.Context, s release.Store) {
	if err := release.BumpSerial(ctx, s, time.Now()); err != nil {
		log.Printf("moves: serial nudge: %v (falling back to the timer floor)", err)
	}
}

// movingStatusNudged remembers which hosts this process already nudged for
// the status→quiesce hop, so a child that refuses to die does not turn the
// fast-converge loop into a 2s self-triggering cycle: ONE nudge per host
// per process, then the 5-minute floor stands under a wedged stop.
var movingStatusNudged sync.Map

// logMoveTrouble rate-limits per-host move errors to one line a minute.
var moveTroubleLast sync.Map // host → time.Time

func logMoveTrouble(host string, err error) {
	now := time.Now()
	if last, ok := moveTroubleLast.Load(host); ok && now.Sub(last.(time.Time)) < time.Minute {
		return
	}
	moveTroubleLast.Store(host, now)
	log.Printf("moves: %s: %v", host, err)
}

func isMoveConflict(err error) bool {
	// A lost CAS whose re-read finds the transition already made surfaces
	// as ErrMoveConflict: someone (this box, last life) already advanced
	// it. That is completion, not failure.
	return err != nil && strings.Contains(err.Error(), provision.ErrMoveConflict.Error())
}
