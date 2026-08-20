// The housekeeper: the ONE election for this deployment's global duties
// (spec 2026-08-20-multi-region-ingress-design.md, Part 1). A deployment now
// has N platform boxes converging one control bucket, and the rule the writer
// map states is "data that is per-box gets per-box keys; duties that are
// deployment-global get a lease". The releases retention prune is the first
// such duty to move behind it — five concurrent pruners racing a promote is a
// bug class the spec refuses to have — and Part 2's cert issuance is the next.
//
// The mechanism is deliberately NOT new. It is internal/lease.Acquire, the
// same conditional-write lock (litestream's lss3.Leaser writing
// <prefix>/lock.json) the status publisher has elected with since the fleet
// status page shipped — see statusLoop's lease.Acquire call in agent.go and
// the bucket-writer audit's §1. The spec's own words: "The status publisher's
// CAS-lease is the one election mechanism, reused; no second election pattern
// may be introduced." So there is no store-CAS lease here, no
// control/housekeeper.json record, and no bespoke TTL.
//
// Two things DO differ from the status election, both on purpose:
//
//   - It is long-lived, not per-tick. The status loop acquires and releases
//     inside one 5-minute tick because publishing is a single act; the
//     housekeeper's duties are continuous and Task 4's edge cert gate has to
//     be answerable at any instant, so this box acquires once and RENEWS
//     (lease.Acquire starts the renewer itself) for as long as it can, and
//     housekeeperHeld() is a non-blocking read of that state.
//   - It leases in the DEPLOYMENT bucket at a fixed key —
//     control/housekeeper-lease/lock.json — not under CARLOS_STATUS_PREFIX.
//     The duties act on the deployment bucket's own control plane
//     (releases/**, later control/certs/**), and that bucket is the one
//     linearizable home the spec pins the control plane to.
//
// The accepted price is lease.LeaseTTL, 15 minutes: a HARD-crashed
// housekeeper strands the lease until expiry, so handover can stall up to
// ~15m. Nothing here cares. The prune is idempotent and not urgent (a policy
// written now is promised "within ~10 minutes", and the loop is a 5-minute
// tick anyway), and cert renewals run ~30 days early. A GRACEFUL stand-down
// releases immediately.
package host

import (
	"context"
	"errors"
	"log"
	"os"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// housekeeperLeasePrefix is the deployment-bucket prefix the election's lock
// lands under: the leaser writes <prefix>/lock.json, so the object is
// control/housekeeper-lease/lock.json. Under control/ because it is control
// plane, and a fixed key because there is exactly one housekeeper per
// deployment — the same "the bucket IS the scope" property the status-lease
// relies on (one control bucket per deployment, forever).
const housekeeperLeasePrefix = "control/housekeeper-lease"

// housekeeperRetry spaces a losing contender's attempts. Each attempt is one
// conditional PUT against the lock (a GET first when a lock exists), so this
// is the same request-cost trade internal/lease's LeaseTTL comment weighs:
// 5 minutes is 288 attempts/day/box, in step with the status election's own
// per-tick contention, and bounds takeover after a hard crash at roughly the
// 15m TTL plus one retry.
const housekeeperRetry = 5 * time.Minute

// housekeeperPoll is how often a HOLDER checks that renewal is still winning.
// Renewal itself runs inside internal/lease (TTL/3 = 5m); this only decides
// how quickly a box that has LOST the lease stops believing it holds it —
// which is exactly how long a stale holder could keep running duties after a
// takeover. 30 seconds is cheap (a mutexed field read, no I/O at all).
const housekeeperPoll = 30 * time.Second

// heldLease is the slice of *lease.Held this file uses: renewal health and
// release. An interface only so the election transport is injectable — the
// lock's own semantics are internal/lease's to test, against a real
// S3-compatible store.
type heldLease interface {
	Err() error
	Release(ctx context.Context) error
}

// leaseAcquirer is lease.Acquire's shape, as a seam.
type leaseAcquirer func(ctx context.Context, bucket, prefix, region string) (heldLease, error)

// acquireDeploymentLease is the production acquirer. The region is
// deliberately empty: internal/lease's resolveRegion then answers from the
// AWS default chain (AWS_REGION / profile), which is precisely what
// release.NewS3Store signs for against this same bucket — a housekeeper lease
// signing for a different region than the store it guards would be a split
// waiting to happen. No new env var: the deployment bucket has never had a
// region variable of its own, and inventing one here would be a second answer
// to a question the chain already answers.
//
// The nil-into-interface hazard is why this is a func and not a method value:
// lease.Acquire returns a typed nil *lease.Held alongside its error, which
// would arrive as a NON-nil heldLease if handed straight back.
func acquireDeploymentLease(ctx context.Context, bucket, prefix, region string) (heldLease, error) {
	h, err := lease.Acquire(ctx, bucket, prefix, region)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// housekeeperMode is this box's relationship to the election, decided once
// from the environment.
type housekeeperMode int

const (
	// housekeeperNever: this box must never run deployment-global duties —
	// a fleet box (a customer's machine; the platform's releases are not
	// its business, and the store door would refuse the deletes anyway), or
	// a box with no deployment store at all.
	housekeeperNever housekeeperMode = iota
	// housekeeperSole: a CARLOS_DEPLOYMENT_DIR deployment. There is no
	// bucket to hold a lock in, and a directory store is one box by
	// construction, so this box IS the housekeeper — anything else would
	// silently stop dev/test deployments pruning at all.
	housekeeperSole
	// housekeeperElect: a bucket-backed platform box. Contend.
	housekeeperElect
)

// housekeeper is the long-lived acquire/renew/stand-down lifecycle plus the
// flag every gated caller reads.
type housekeeper struct {
	mode    housekeeperMode
	reason  string // the one line run() logs when it arms
	bucket  string
	acquire leaseAcquirer
	retry   time.Duration
	poll    time.Duration

	flag atomic.Bool
}

// newHousekeeper decides the mode from the environment. Nothing is acquired
// here — run() does the work — EXCEPT the sole-housekeeper case, which is a
// pure fact about the deployment shape and is therefore true from the moment
// the box is configured, not from whenever a goroutine happens to be
// scheduled.
func newHousekeeper(getenv func(string) string, acquire leaseAcquirer) *housekeeper {
	hk := &housekeeper{acquire: acquire, retry: housekeeperRetry, poll: housekeeperPoll}
	switch {
	// Deliberately the bare CARLOS_FLEET test that retentionLoop and
	// instancesLoop already use, for the same reason retentionLoop states:
	// a fleet box whose LABEL is misconfigured is still a fleet box.
	case shouldSkipPublisherElection(getenv):
		hk.mode = housekeeperNever
		hk.reason = "fleet box — deployment-global duties are a platform-box job; never contending"
	case getenv("CARLOS_DEPLOYMENT_BUCKET") != "":
		// The bucket openDeployStore already adopts from — the duties act on
		// its contents, so the lock guarding them belongs in it.
		hk.mode = housekeeperElect
		hk.bucket = getenv("CARLOS_DEPLOYMENT_BUCKET")
	case getenv("CARLOS_DEPLOYMENT_DIR") != "":
		hk.mode = housekeeperSole
		hk.reason = "directory-backed deployment — this box is its own housekeeper (no bucket to elect in)"
		hk.flag.Store(true)
	default:
		hk.mode = housekeeperNever
		hk.reason = "no deployment store configured — never contending"
	}
	return hk
}

// held reports whether this box currently holds the lease. Cheap and
// non-blocking by contract: it is read on a duty tick and, from Part 2, on
// the edge's certificate path.
func (hk *housekeeper) held() bool {
	if hk == nil {
		return false
	}
	return hk.flag.Load()
}

// run is the election loop; it returns only when ctx ends (or immediately, on
// a box that never contends).
//
// NOT holding the lease is a normal, quiet state — it is what N-1 boxes are
// in, permanently. Contention (*lease.HeldError) is therefore never logged,
// exactly as statusLoop swallows it: a line per retry per box, forever, would
// bury the log. A real acquire failure (credentials, a broken bucket) IS
// logged, same as any other tick failure.
func (hk *housekeeper) run(ctx context.Context) {
	if hk.mode != housekeeperElect {
		log.Printf("agent: housekeeper: %s", hk.reason)
		return
	}
	log.Printf("agent: housekeeper: contending for s3://%s/%s/lock.json (lease TTL %s)",
		hk.bucket, housekeeperLeasePrefix, lease.LeaseTTL)
	for ctx.Err() == nil {
		held, err := hk.acquire(ctx, hk.bucket, housekeeperLeasePrefix, "")
		if err != nil {
			var heldErr *lease.HeldError
			if !errors.As(err, &heldErr) && ctx.Err() == nil {
				log.Printf("agent: housekeeper: lease acquire: %v", err)
			}
			if !sleepCtx(ctx, hk.retry) {
				return
			}
			continue
		}
		log.Printf("agent: housekeeper: lease acquired — this box runs the deployment's global duties")
		hk.flag.Store(true)
		hk.hold(ctx, held)
	}
}

// hold blocks while this box is the housekeeper, and clears the flag BEFORE
// it gives the lease up either way — a duty must never start against a lease
// this box has already decided to let go of.
//
// A failed renewal means leadership is lost (internal/lease stops renewing on
// the first failure, precisely so a re-try can't fence a claimant who took
// over after expiry). The lease is then NOT released: our etag is stale, so
// the release would just fail a precondition, and the TTL is what hands the
// lock over. A graceful stand-down (ctx ended: process shutting down) DOES
// release, so the next box takes over in seconds instead of ~15 minutes.
func (hk *housekeeper) hold(ctx context.Context, held heldLease) {
	for {
		if !sleepCtx(ctx, hk.poll) {
			hk.flag.Store(false)
			releaseHousekeeperLease(held)
			return
		}
		if err := held.Err(); err != nil {
			hk.flag.Store(false)
			log.Printf("agent: housekeeper: lease renewal failed — standing down: %v", err)
			return
		}
	}
}

// releaseHousekeeperLease hands the lock back on a graceful stand-down. The
// release gets its OWN budget, never the caller's: by the time this runs the
// agent's context is already dead, and a release under a dead context leaves
// the lock stranded until TTL — the exact trap internal/lease's
// Replicator.Close names, where it cost a wake up to a full TTL of 503s.
func releaseHousekeeperLease(held heldLease) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := held.Release(ctx); err != nil {
		log.Printf("agent: housekeeper: lease release: %v", err)
	}
}

// sleepCtx waits for d, reporting false if ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// theHousekeeper is the process's one election, published by
// startHousekeeper. A pointer rather than a bare flag so the loop owns its own
// state and nothing else can set "held" from the side; nil (never armed)
// reads as not held.
var theHousekeeper atomic.Pointer[housekeeper]

// housekeeperHeld reports whether THIS box currently holds the deployment's
// housekeeper lease — the gate every deployment-global duty consults. Cheap,
// non-blocking, and safe before (or without) startHousekeeper: false.
func housekeeperHeld() bool { return theHousekeeper.Load().held() }

// startHousekeeper arms the election for this process. Called once from
// RunAgent, before the loops whose duties it gates.
func startHousekeeper() {
	hk := newHousekeeper(os.Getenv, acquireDeploymentLease)
	theHousekeeper.Store(hk)
	go hk.run(context.Background())
}

// housekeeperDuty is one deployment-global job: a name for the log and the
// work. Today's set is the releases retention prune; Part 2 adds certificate
// issuance.
type housekeeperDuty struct {
	name string
	run  func(context.Context) error
}

// runHousekeeperDuties runs one tick of the given duties — but only on the
// box holding the lease. A non-holder does nothing and says nothing: that is
// the normal state of every box but one, on every tick, forever.
//
// Per-duty isolation, the shape retentionPass already uses for per-app
// errors: one duty's failure is logged and the next still runs.
func runHousekeeperDuties(ctx context.Context, held func() bool, duties ...housekeeperDuty) {
	if !held() {
		return
	}
	for _, d := range duties {
		if err := d.run(ctx); err != nil {
			log.Printf("agent: housekeeper: %s: %v", d.name, err)
		}
	}
}
