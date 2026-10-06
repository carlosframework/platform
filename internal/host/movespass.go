package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/layout"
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
// every step derives from the record and the buckets. "Converged" is a
// round that moved (copied or deferred) at most moveCfg.ReadyDelta bytes,
// 16 MiB by default, not a round that copied nothing: an awake instance
// never produces the latter (#175). Ready therefore means "small gap", and
// the cut's final round below is what makes staging exact. "Unchanged" is
// exact: the copy receipts (lease.Receipts, kept in this box's own bucket
// at activator.MoveReceiptsKey) are what let a multipart source, whose
// copy never shares its ETag, count as unchanged at all.
//
// The cut ordering is the never-two-writers argument, mechanically:
//
//	route Status "moving"   (edge stops serving; RetireExcept stops the child)
//	→ wake fence            (no tick or sweep can wake it again — G12)
//	→ child quiesced        (Quiesced(host) — retries next pass until true)
//	→ final mirror round    (own replica is byte-final; staging matches it)
//	→ local purge           (the warm-cache trap: a stale local file must
//	                         never resurrect a moved-away history)
//	→ CAS flip+clear        (Region=To, Move=nil, ONE write — the last act)
//
// Every step is idempotent; a box that dies mid-cut resumes at the top and
// falls through the already-done steps.

// movesWorker is the one home for the worker's cross-pass state: the wired
// config, the memoized per-region mirror clients (built once per target
// region, not per pass — a client build is a credential-chain resolution),
// the once-per-host status nudge, and the per-host trouble throttle.
// RunAgent writes the pointer once; both converge loops read it.
type movesWorker struct {
	cfg moveCfg
	// pass runs one movesPass at a time. The fast converge and the
	// instances loop both call runMovesPass, and two concurrent passes
	// could drive one cut twice, or lift a fence from a record list read
	// before the cut that installed it.
	pass    sync.Mutex
	mu      sync.Mutex
	mirrors map[string]lease.MirrorStore // dstRegion → client pair
	nudged  sync.Map                     // host → true: status→quiesce hop nudged
	trouble sync.Map                     // host → time.Time of last logged error
	fenced  sync.Map                     // host → uint64: the cut's wake-fence generation
}

var armedMovesWorker atomic.Pointer[movesWorker]

func (w *movesWorker) mirror(ctx context.Context, dstRegion string) (lease.MirrorStore, error) {
	w.mu.Lock()
	m := w.mirrors[dstRegion]
	w.mu.Unlock()
	if m != nil {
		return m, nil
	}
	m, err := w.cfg.Mirror(ctx, dstRegion)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.mirrors[dstRegion] = m
	w.mu.Unlock()
	return m, nil
}

// armMovesPass wires the worker with what only RunAgent has in hand: the
// activator's hibernate coordinates (the own-bucket side of every mirror),
// the data dir the cut purges, the registry the cut quiesces through, and
// the service that answers whether a child is down. Called once, before
// svc.Start.
func armMovesPass(hib activator.Config, dataDir string, reg *registry.Registry, svc *activator.Service) {
	readyDelta, ok := moveReadyDeltaFromEnv(os.Getenv)
	if !ok {
		log.Printf("agent: %s=%q ignored: want a whole number of bytes, 0 or more — keeping the built-in default of %d", moveReadyDeltaEnv, os.Getenv(moveReadyDeltaEnv), defaultMoveReadyDelta)
	}
	cfg := moveCfg{
		Region:          strings.TrimSpace(os.Getenv("CARLOS_REGION")),
		OwnBucket:       hib.Bucket,
		OwnBucketRegion: hib.Region,
		OwnPrefix:       hib.Prefix,
		DataDir:         dataDir,
		Mirror: func(ctx context.Context, dstRegion string) (lease.MirrorStore, error) {
			return lease.NewS3Mirror(ctx, hib.Region, dstRegion)
		},
		Quiesced: svc.Quiesced,
		Fence: func(ctx context.Context, host string, generation uint64) error {
			// A short deadline: FenceAndStop waits for an awake child to
			// stop, and one slow stop must not hold up every other move in
			// the pass. ErrStopUnproven still means the fence is installed,
			// which is all the cut asks of it; Quiesced answers the rest.
			fctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if _, err := svc.FenceAndStop(fctx, host, generation); err != nil && !errors.Is(err, activator.ErrStopUnproven) {
				return err
			}
			return nil
		},
		LiftFence: svc.LiftFence,
		SetStatus: reg.SetStatus,
		OwnsRoute: func(host string) bool {
			rt, err := reg.Get(host)
			return err == nil && rt != nil && rt.Provisioned
		},
		Route: reg.Get,
		Checkpoint: func(ctx context.Context, dbPath string) error {
			host := strings.TrimSuffix(filepath.Base(dbPath), ".db")
			rep, err := lease.ReplicateWithLease(ctx, dbPath, hib.Bucket, activator.HibernatePrefix(hib.Prefix, host), hib.Region)
			if err != nil {
				return err
			}
			defer rep.Close(ctx)
			return rep.SyncAndWait(ctx)
		},
		Now:        time.Now,
		ReadyDelta: readyDelta,
	}
	armedMovesWorker.Store(&movesWorker{cfg: cfg, mirrors: map[string]lease.MirrorStore{}})
}

// runMovesPass is the loops' call: inert until armed (no activator = no
// exec instances = nothing this box could ever move).
func runMovesPass(ctx context.Context, s release.Store) {
	w := armedMovesWorker.Load()
	if w == nil || s == nil {
		return
	}
	if err := movesPass(ctx, s, w); err != nil {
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
	// Fence installs the activator's wake fence for host (G12, the
	// instance-moves design §6.1): status "moving" stops the edge, but the
	// tick runner fires whatever row the registry returns, and a tick that
	// woke the source after the purge would restore it from its own replica
	// and write where the target never looks. A nil error means the fence
	// is installed, whether or not the child has finished stopping. Nil
	// skips (tests without an activator).
	Fence func(ctx context.Context, host string, generation uint64) error
	// LiftFence removes a fence Fence installed, at that generation only.
	LiftFence func(host string, generation uint64) bool
	SetStatus func(host, status string) error
	// OwnsRoute answers whether THIS box's registry serves the host
	// (review round 1): region equality alone would let a standby or
	// second same-region box drive a cut whose child runs on its sibling —
	// each box has its OWN registry, so the sibling's Quiesced is
	// trivially, wrongly true. The box that owns the route owns the move.
	OwnsRoute func(host string) bool
	// Route reads the row itself, so a cutting move can checkpoint the
	// row's OWN DBPath (isolated-exec design §9) instead of guessing the
	// legacy <DataDir>/<host>.db. The guess is wrong for a nested row,
	// whose DB lives under provision.InstanceDir. Nil (a test with no
	// registry in hand) keeps the guess, unchanged.
	Route func(host string) (*registry.Route, error)
	// Checkpoint re-replicates the LOCAL DB to the own bucket and waits
	// (review round 1): the activator's stop logs — and swallows — a failed
	// final checkpoint, because pre-move the local warm cache made that
	// safe. The cut deletes the warm cache, so it must first prove the own
	// replica really carries the tail. Nil skips (tests without S3).
	Checkpoint func(ctx context.Context, dbPath string) error
	Now        func() time.Time
	// ReadyDelta is the readiness bar (#175): a preparing round whose
	// lease.MirrorRound.DeltaBytes (bytes copied plus bytes deferred) is at
	// most this promotes the move to ready. Zero means zero bytes moved: a
	// round that only deleted still qualifies. armMovesPass sets it from
	// moveReadyDeltaFromEnv.
	ReadyDelta int64
}

// defaultMoveReadyDelta is the readiness bar when
// CARLOS_MOVE_READY_DELTA_BYTES is unset or rejected. A busy instance's
// per-round churn of new L0 files sits well under 16 MiB, so it reaches
// ready; a round in which compaction rewrote a large level file (138 MB
// for the 293 MB database in #175) does not, and waits for a quieter one.
// Ready keeps mirroring every pass until the cut, so the bar roughly
// bounds what the cut's final round, run while the instance is down, has
// left to copy.
const defaultMoveReadyDelta int64 = 16 << 20

// moveReadyDeltaEnv overrides defaultMoveReadyDelta with a whole number of
// bytes. Zero is accepted and means a round must move zero bytes.
const moveReadyDeltaEnv = "CARLOS_MOVE_READY_DELTA_BYTES"

// moveReadyDeltaFromEnv reads the readiness bar. An unset, unparsable or
// negative value keeps the default, so an operator's typo never stops the
// agent; ok is false only when a value was SET and rejected, so the caller
// can say so instead of leaving the operator to believe it took.
func moveReadyDeltaFromEnv(getenv func(string) string) (delta int64, ok bool) {
	v := strings.TrimSpace(getenv(moveReadyDeltaEnv))
	if v == "" {
		return defaultMoveReadyDelta, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return defaultMoveReadyDelta, false
	}
	return n, true
}

// movesPass runs one round over every in-flight move this box owns.
func movesPass(ctx context.Context, s release.Store, w *movesWorker) error {
	w.pass.Lock()
	defer w.pass.Unlock()
	cfg := w.cfg
	recs, err := provision.ListAllRecords(ctx, s)
	if err != nil {
		return fmt.Errorf("moves: list records: %w", err)
	}
	var targets map[string]edgesFile // lazy: most passes carry no move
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
		if err := runMoveRound(ctx, s, w, rec, targets); err != nil {
			// One move's trouble must not starve its neighbours — and a
			// PERSISTENT one (an unapplied staging grant's AccessDenied,
			// review round 1) must not flood the journal at the fast
			// converge loop's cadence: once a minute per host is plenty.
			w.logTrouble(rec.Host, err)
			continue
		}
		w.trouble.Delete(rec.Host)
	}
	w.liftFences(recs)
	return nil
}

// moveFenceGeneration is the cut fence's generation: the move's request
// time, so every pass of one cut installs the same fence (FenceAndStop is
// idempotent at an equal generation) and a later move of the same host
// fences above an earlier one.
func moveFenceGeneration(m *provision.MoveState) uint64 {
	if n := m.RequestedAt.UnixNano(); n > 0 {
		return uint64(n)
	}
	return 1
}

// liftFences lifts each cut fence once nothing on this box needs it: the
// host's route is gone from this box's registry (the flip retired it), or
// the record is at rest here again (a move back landed). Before either,
// the fence holds, including after the flip while the "moving" row waits
// for reconcile to retire it. The fences live in the activator's memory, so
// an agent restart drops them all; ServeScheduled's status gate covers that
// window, and a cut still in flight re-fences on its next pass.
func (w *movesWorker) liftFences(recs []provision.Record) {
	if w.cfg.LiftFence == nil {
		return
	}
	atRest := map[string]bool{}
	for _, rec := range recs {
		if rec.Move == nil && rec.Region == w.cfg.Region {
			atRest[rec.Host] = true
		}
	}
	w.fenced.Range(func(k, v any) bool {
		host, gen := k.(string), v.(uint64)
		held := true
		if w.cfg.Route != nil {
			rt, err := w.cfg.Route(host)
			if err != nil {
				return true // an unreadable registry is not a retired route
			}
			held = rt != nil
		}
		if held && !atRest[host] {
			return true
		}
		w.cfg.LiftFence(host, gen)
		w.fenced.CompareAndDelete(host, gen)
		log.Printf("moves: %s: wake fence lifted", host)
		return true
	})
}

// moveTargets folds the fleet's edges files into placement → coordinates.
// A duplicate placement code keeps the lexically-first box (deterministic
// everywhere, same rule as foldHomes) — and a target with no data bucket is
// simply absent, which runMoveRound reports per-move.
func moveTargets(ctx context.Context, s release.Store) (map[string]edgesFile, error) {
	bodies, err := loadEdgesFileBodies(ctx, s)
	if err != nil {
		return nil, err
	}
	out := map[string]edgesFile{}
	for _, body := range bodies {
		var t edgesFile // the writer's own shape — no parallel decl to drift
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

func runMoveRound(ctx context.Context, s release.Store, w *movesWorker, rec provision.Record, targets map[string]edgesFile) error {
	cfg := w.cfg
	tgt, ok := targets[rec.Move.To]
	if !ok {
		return fmt.Errorf("target region %s publishes no data bucket yet — waiting", rec.Move.To)
	}
	// The mirror pair is built lazily and memoized per target region: the
	// cut's not-yet-quiesced early return must not pay a credential-chain
	// resolution it never uses.
	mirror := func() (lease.MirrorStore, error) { return w.mirror(ctx, tgt.DataBucketRegion) }
	srcPrefix := activator.HibernatePrefix(cfg.OwnPrefix, rec.Host)
	dstPrefix := activator.MovesPrefix(rec.Host)
	// The copy receipts (#175) live in this box's OWN bucket: the staging
	// grant on the target is push-only, so receipts there could be
	// written but never read back.
	receipts := lease.Receipts{Bucket: cfg.OwnBucket, Key: activator.MoveReceiptsKey(rec.Host)}

	switch rec.Move.State {
	case provision.MovePreparing, provision.MoveReady:
		m, err := mirror()
		if err != nil {
			return err
		}
		round, err := lease.MirrorPrefix(ctx, m, cfg.OwnBucket, srcPrefix, tgt.DataBucket, dstPrefix, receipts)
		if err != nil {
			return err
		}
		// Ready means the gap is small, not that it is closed (#175): an
		// awake instance writes new litestream files between any two
		// listings, so a round that copied NOTHING never comes. The cut
		// closes the gap itself (quiesce, fence, final checkpoint, a final
		// round), so this bar only bounds how much that last round, and
		// the downtime around it, has left to copy.
		if rec.Move.State == provision.MovePreparing && round.DeltaBytes() <= cfg.ReadyDelta {
			if _, err := provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.MovePromoteReady(cfg.Now())); err != nil && !errors.Is(err, provision.ErrMoveConflict) {
				return err
			}
			nudgeSerial(ctx, s)
			log.Printf("moves: %s: staged replica caught up in %s/%s (last round copied %d bytes, deferred %d, in %d changes; bar %d) — ready to cut", rec.Host, tgt.DataBucket, dstPrefix, round.BytesCopied, round.BytesDeferred, round.Changed, cfg.ReadyDelta)
		}
		return nil

	case provision.MoveAborting:
		// Abort's box half: delete the staged copy, THEN clear the move —
		// a lingering staging would win a later landing on the target
		// (staging-wins, activator.promoteStagedReplica).
		m, err := mirror()
		if err != nil {
			return err
		}
		if err := lease.DeletePrefix(ctx, m, tgt.DataBucket, dstPrefix); err != nil {
			return err
		}
		if _, err := provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.MoveAbortComplete()); err != nil && !errors.Is(err, provision.ErrMoveConflict) {
			return err
		}
		clearMoveReceipts(ctx, m, receipts, rec.Host)
		nudgeSerial(ctx, s)
		log.Printf("moves: %s: abort complete — staged copy deleted, instance stays in %q", rec.Host, rec.Region)
		return nil

	case provision.MoveCutting:
		// Step 1+2: quiesce. SetStatus is idempotent; a route already
		// "moving" (a resumed cut) just re-writes the word.
		if err := cfg.SetStatus(rec.Host, "moving"); err != nil {
			return fmt.Errorf("set route status: %w", err)
		}
		// Fence before the quiesce check, so the answer Quiesced gives stays
		// true: without it a tick could wake the host between this pass's
		// check and the purge (G12). Every pass re-installs the same fence,
		// which is also how a restarted agent gets it back.
		if cfg.Fence != nil {
			gen := moveFenceGeneration(rec.Move)
			if err := cfg.Fence(ctx, rec.Host, gen); err != nil {
				return fmt.Errorf("fence against wakes: %w", err)
			}
			w.fenced.Store(rec.Host, gen)
		}
		if !cfg.Quiesced(rec.Host) {
			if _, done := w.nudged.LoadOrStore(rec.Host, true); !done {
				nudgeSerial(ctx, s)
			}
			return nil // the retire is in flight; the nudged pass re-enters here
		}
		// A host whose layout migration is in flight (isolated-exec design
		// §8.2) is fenced here exactly as Classify fences it for a wake: its
		// DB may be mid-copy between the flat and nested paths, and neither
		// location is safe to checkpoint or purge until the journal clears.
		// Retried next pass, like every other not-yet-ready state above.
		// JournalPresent Lstats rather than Stats, so a dangling symlink at
		// the journal path still fences: the pass, the activator, SyncExec
		// and litestream all share this one predicate for "held", and a
		// journal this box cannot even read is not proof there isn't one.
		if layout.JournalPresent(cfg.DataDir, rec.Host) {
			log.Printf("moves: %s: layout migration in flight; leaving the move for the next pass", rec.Host)
			return nil
		}
		// Step 3: prove the own replica carries the tail. The activator's
		// stop SWALLOWS a failed final checkpoint (safe pre-move: the warm
		// cache stood behind it; fatal here: step 5 deletes that cache).
		// Re-checkpointing an already-synced DB is cheap and idempotent; a
		// held lease (the child not fully released) or an S3 blip returns
		// an error and the pass retries.
		//
		// dbPath defaults to the legacy flat guess and is overridden by the
		// row's own DBPath when Route is wired (isolated-exec design §9): a
		// nested row's DB never lived at the flat guess at all, so
		// checkpointing and purging (step 5, below) must follow the row.
		dbPath := filepath.Join(cfg.DataDir, rec.Host+".db")
		if cfg.Route != nil {
			if rt, err := cfg.Route(rec.Host); err == nil && rt != nil && rt.DBPath != "" {
				dbPath = rt.DBPath
			}
		}
		if cfg.Checkpoint != nil {
			if _, statErr := os.Stat(dbPath); statErr == nil {
				if err := cfg.Checkpoint(ctx, dbPath); err != nil {
					return fmt.Errorf("final checkpoint: %w", err)
				}
			}
		}
		// Step 4: the byte-final mirror round.
		m, err := mirror()
		if err != nil {
			return err
		}
		round, err := lease.MirrorPrefix(ctx, m, cfg.OwnBucket, srcPrefix, tgt.DataBucket, dstPrefix, receipts)
		if err != nil {
			return err
		}
		// A deferred object is one the source changed under this round, so
		// staging is NOT byte-final. Nothing should write a quiesced,
		// fenced, checkpointed source, but the purge below is
		// irreversible, so it waits for a round that proves it.
		if round.Deferred > 0 {
			return fmt.Errorf("final mirror round: %d object(s) changed at the source during the copy; retrying the cut", round.Deferred)
		}
		// Step 5: the warm-cache purge.
		activator.PurgeLocalDBArtifacts(dbPath, true)
		// Step 6: the last act — Region flips, Move clears, one write.
		if _, err := provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.MoveComplete()); err != nil && !errors.Is(err, provision.ErrMoveConflict) {
			return err
		}
		clearMoveReceipts(ctx, m, receipts, rec.Host)
		w.nudged.Delete(rec.Host)
		// The flip's nudge is what turns the TARGET's mint from a
		// 5-minute wait into a seconds-cadence converge.
		nudgeSerial(ctx, s)
		log.Printf("moves: %s: cut complete — now homed in %s (route retires on the next reconcile pass)", rec.Host, rec.Move.To)
		return nil
	}
	return nil
}

// clearMoveReceipts deletes a finished or abandoned move's copy receipts.
// Best-effort, after the record write that ended the move: receipts are
// self-checking (a stale one can only fail to match, never vouch for the
// wrong object), and some deployments' store policy denies DeleteObject on
// the data bucket, so a failure costs one small object, never a move.
func clearMoveReceipts(ctx context.Context, m lease.MirrorStore, rc lease.Receipts, host string) {
	if err := m.Delete(ctx, rc.Bucket, rc.Key); err != nil {
		log.Printf("moves: %s: could not delete copy receipts %s/%s: %v (harmless; they no longer match anything)", host, rc.Bucket, rc.Key, err)
	}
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

// logTrouble rate-limits per-host move errors to one line a minute; the
// pass clears a host's entry on its next clean round.
func (w *movesWorker) logTrouble(host string, err error) {
	now := time.Now()
	if last, ok := w.trouble.Load(host); ok && now.Sub(last.(time.Time)) < time.Minute {
		return
	}
	w.trouble.Store(host, now)
	log.Printf("moves: %s: %v", host, err)
}
