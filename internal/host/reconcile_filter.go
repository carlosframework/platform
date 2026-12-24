package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
)

// reconcileSerialized is the one way any agent loop runs the record-family
// reconcile passes — the mutex lives in a shared wrapper, not at the call
// sites, so a future third caller cannot forget it. Pinned by
// TestReconcileSerializedHoldsTheMutex.
//
// BOTH families run here, under ONE hold of the mutex: the instance pass and
// the sidecar pass. Each pass's removal phase is scoped to its own route Kind
// (provision.ReconcileSidecars' doc comment), so they cannot delete each
// other's rows — but they read and write the same registry, and the
// overlapping-pass hazard the mutex exists for (a route minted by a newer
// pass looking exactly like a retired record to an older one) applies within
// each family just as much. Running them as one serialized unit also means a
// caller cannot converge instances while leaving sidecars a tick behind.
//
// Errors are JOINED rather than short-circuited: a sidecar-side failure must
// not hide an instance-side one, and neither must stop the other running —
// each pass is independently safe to run and independently valuable.
func reconcileSerialized(ctx context.Context, s release.Store, reg *registry.Registry, cfg provision.ReconcileConfig) error {
	return reconcileSerializedWith(ctx, s, reg, cfg, armedMovesWorker.Load())
}

// reconcileSerializedWith is reconcileSerialized with the moves worker whose
// offline hooks the pass takes (movesoffline.go): the armed worker in the
// agent, a box's own worker in a test. A nil worker, or one on a box that
// cannot take part in an offline move, adds nothing.
func reconcileSerializedWith(ctx context.Context, s release.Store, reg *registry.Registry, cfg provision.ReconcileConfig, w *movesWorker) error {
	return reconcileSerializedAuth(ctx, s, reg, cfg, w, boxAssetAuthority)
}

// reconcileSerializedAuth is reconcileSerializedWith reporting to auth, the
// box's asset authority (edge asset cache design §4.2): every app the
// instance pass read completely and applied gets the pass's START time as its
// records confirmed time, taken before the pass refreshes the record view or
// reads anything, because a record written while the pass ran may not have
// been seen. The report is fresh per pass (ReconcileReport is overwritten).
// Sidecar records decide no host's catch: sidecars are never published.
func reconcileSerializedAuth(ctx context.Context, s release.Store, reg *registry.Registry, cfg provision.ReconcileConfig, w *movesWorker, auth *assetAuthority) error {
	reconcileMu.Lock()
	defer reconcileMu.Unlock()
	if g := armedMintGuard.Load(); g != nil && !cfg.ClaimEnabled {
		cfg.GuardMint = g.guard
	}
	if cfg.WithdrawPool == nil {
		cfg.WithdrawPool = preparePoolWithdrawal
		cfg.PoolWithdrawn = finishPoolWithdrawal
		if cfg.WithdrawalBackoff == nil {
			cfg.WithdrawalBackoff = &poolWithdrawalBackoff
		}
	}
	start := auth.passBegin()
	defer auth.passEnd() // after the sidecar pass's writes too
	// Claims off, the pass judges every record by the box's judge and its
	// record writes run judged and sequenced (nil claims on: unchanged). A
	// held row whose own record is gone is deleted only while its op holds
	// it, with the move's timers.
	ctx = provision.WithLifetimes(ctx, cfg.Judge)
	if cfg.DeleteIfHold == nil && reg != nil {
		cfg.DeleteIfHold = reg.DeleteIfHoldWithTimers
	}
	// With the change index armed, the record walks below read the record
	// view's snapshot, refreshed here under reconcileMu so a pass's snapshot
	// is never older than the previous pass's (S3 change-index design §4.3).
	// Writes still go to s, and a key written through the snapshot store is
	// read from s afterwards. Disarmed, or when the view cannot vouch, rs is
	// s and the pass walks the bucket as before.
	rs, epoch, cached := viewStore(ctx, s)
	source, complete := provision.DepartureSource(rs)
	walkStarted := time.Now()
	// One record listing for the hold (fresh-read rules, walkshare.go):
	// the offline view's re-read below, then the instance scan, then the
	// sidecar scan list through cfg.Walk, and each still reads every
	// record itself. The boot walk's listing on the first pass only, if no
	// reconcile began since it was read; then the epoch marks this hold
	// until it returns. A pass that takes the boot walk's listing read the
	// bucket as of that listing: the walk's start, and the start the asset
	// authority is told, are the listing's when earlier.
	defer beginHoldWalk(ctx, cached, &cfg.Walk, &walkStarted, &start)()
	if !cached {
		source = walkStarted
		complete = true
		if v := armedRecordView.Load(); v != nil {
			if sn := v.Snapshot(); sn != nil {
				epoch = sn.Epoch
			}
		}
	}
	// Whether this pass may filter (rules 9 and 10), decided from local
	// state before the departure inventory's pass begins. The agent alone
	// sets it: whatever the caller's cfg says, this decides.
	cfg.JudgeSelected = passMayFilter(ctx, reg)
	cfg.Departures = boxDepartureInventory.Begin(fmt.Sprintf("%d/%d", epoch, walkStarted.UnixNano()), walkStarted, source, complete && cfg.PolicyScope == nil)
	// A fresh row is minted at the layout this box's intent names
	// (ReconcileConfig.Layout): nested on a nested box, so a new tenant
	// never runs flat there. Set here, the one place both callers pass
	// through, because the intent is read from the store this pass has in
	// hand and scoped to the label this box publishes under.
	if cfg.Layout == nil {
		cfg.Layout = func(ctx context.Context, s release.Store) (string, error) {
			return mintLayoutIntentWith(ctx, s, reg.List)
		}
	}
	// Seeded records (seeded-instances spec §3.2): acted on only once the
	// activator has armed the data bucket (wireSeedPlacement).
	if cfg.Seeds == nil {
		cfg.Seeds = armedSeedHooks.Load()
	}
	// Move holds (moves spec §9.6): participant rows minted held and kept.
	// Unchanged with the Phase 1 switch off.
	cfg = withMovesHolds(cfg)
	// Offline move holds. The hold comes from the record, and at offline-open
	// also from this box's row and marker and the move's promoted record
	// (offlineHoldUnfilled). The keep comes from the view, which is read here
	// first if no listing has been read yet or the last one failed, so keep
	// never fails closed on a box whose listing reads. That listing reads the
	// bucket, never the record view: what a move keeps is decided on live
	// data (S3 change-index final review R1, finding 1). Nothing on a box
	// that cannot take part, and nothing where Phase 1's hooks are set.
	if w != nil && w.cfg.OfflineCapable && w.cfg.Offline != nil {
		if !w.cfg.Offline.built() || w.cfg.Offline.failed() {
			refreshOfflineView(ctx, s, w.cfg.Offline, cfg.Walk)
		}
		cfg = withOfflineHolds(cfg, offlineHold(w.cfg), offlineHoldUnfilled(w.cfg, s), w.cfg.Offline)
	}
	// Runs ride this pass's record reads (run spec §5.2): the worker notes
	// every in-scope record with a run, and acts after the pass.
	cfg = withRunsHook(cfg)
	// Sessions ride them too (rootfs apps Plan 6 Task 12): the worker notes
	// every in-scope record with a session marker.
	cfg = withInteractiveHook(cfg)
	var rep provision.ReconcileReport
	instances := cfg
	instances.Report = &rep
	if armedRecordView.Load() == nil {
		wireHAIngressScan(ctx, rs, &instances)
	}
	err := provision.Reconcile(ctx, rs, reg, instances)
	if reconcilePassDone != nil {
		reconcilePassDone(instances.JudgeSelected, rep)
	}
	auth.recordsPass(start, rep)
	err = errors.Join(err, provision.ReconcileSidecars(ctx, rs, reg, cfg))
	// Admission's Reconciled fact needs a pass that certifies the whole
	// record set: a filtered pass never does (Coverage.Certifies, through
	// rep.Certifies), whatever the inventory says.
	if err == nil && cfg.PolicyScope == nil && rep.Certifies(boxDepartureInventory.Snapshot().Complete) {
		armedFixedAdmission.Load().observe(groupadmission.Facts{Reconciled: true})
	}
	return err
}

// passMayFilter decides, from local state only and before the pass reads
// anything, whether this instance pass may judge only the records this box
// can act on (S3 polling part 4, spec §3.1). Every whole-set gate a pass
// can feed needs a full pass, so it may not:
//
//   - rule 10: before startup admission has observed its Reconciled fact
//     (armedFixedAdmission). A filtered pass never certifies admission, so
//     the passes after start are full until one certifies;
//   - rule 9: while a departure is in progress: any departure row in the
//     registry that is not complete (DepartureSummary). The departure
//     controller requests inventory (requestInventory) only while working
//     such a row, so this also covers every outstanding request. An error
//     reading the summary is a full pass.
//
// Rule 8 (HA ingress from the scan) is provision's: a pass with HAIngress
// set judges everything whatever this says. A nil registry is full.
func passMayFilter(ctx context.Context, reg *registry.Registry) bool {
	if !armedFixedAdmission.Load().reconciledObserved() || reg == nil {
		return false
	}
	sum, err := reg.DepartureSummary(ctx)
	departureSummaryLog.note(err)
	return err == nil && sum.Count == 0
}

// departureSummaryLog logs passMayFilter's summary errors once per distinct
// error, and the recovery once: the fast converge loop asks every few
// seconds.
var departureSummaryLog summaryErrLog

type summaryErrLog struct {
	mu   sync.Mutex
	last string
}

func (l *summaryErrLog) note(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	l.mu.Lock()
	changed := msg != l.last
	l.last = msg
	l.mu.Unlock()
	switch {
	case !changed:
	case err != nil:
		log.Printf("agent: reconcile judges every record: departure summary: %v", err)
	default:
		log.Printf("agent: reconcile: departure summary reads again")
	}
}

// replicaWatched is ReconcileConfig.ReplicaWatched for the agent (rule 5):
// whether any holder a record observation (ReplicaObserved, replicaObserved)
// would change holds per-host state for host. A record with no assignment
// for this box makes each of them forget the host, so a filtered pass must
// still judge, and observe, the records at every such host:
//
//   - the replica placement worker's pending map (observe);
//   - the deploy worker's pending map (Note);
//   - the rollout manager's per-host replica notes and outcomes, and through
//     it the activator's replica policies and kept fences
//     (rollout.Manager.ReplicaHeld; NoteReplicaDeploy, SetReplicaDeploy).
//
// The manager is looked up per call, as replicaObserved looks it up per
// observation: it arms after the pass config may have been built.
func replicaWatched(placement *replicaPlacementWorker, deploy *replicaDeployWorker, manager func() *rollout.Manager) func(string) bool {
	return func(host string) bool {
		if placement.holds(host) || deploy.holds(host) {
			return true
		}
		if manager == nil {
			return false
		}
		m := manager()
		return m != nil && m.ReplicaHeld(host)
	}
}

// reconcilePassDone, set only by tests, is told each instance pass's
// JudgeSelected decision and report. Nil in the agent.
var reconcilePassDone func(judgeSelected bool, rep provision.ReconcileReport)
