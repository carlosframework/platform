package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// heldStageReadTimeout bounds the bucket reads one authorization makes.
const heldStageReadTimeout = 30 * time.Second

// heldStageFrozenReadTimeout bounds the one claim read made while the
// registry's write lock is held: well under the registry's 5 s busy_timeout,
// so a SetHold or ReleaseHold waiting on the freeze is delayed, never failed.
const heldStageFrozenReadTimeout = 2 * time.Second

// heldStageAuthority is the authorize closure the root adopt pass hands
// release.ServeHeldStageRequests (moves design §7.3, T7). A held-stage
// request is honoured only for the move this box is the target of, right
// now, and only for the release the source runs:
//
//   - the op is a well-formed move or rollback id (it becomes part of a
//     bucket key below);
//   - the request names this box;
//   - the registry row for the host, when one exists, is held by the
//     request's op and names the request's account and app (during
//     preparing the target has no row yet, so an absent row is accepted, and
//     a row held by another op refuses);
//   - the host claim names the op, is moving or landing, targets this box,
//     and is held by the request's account and app;
//   - the source's report for the op publishes a Release equal to the
//     requested version.
//
// Any mismatch is release.ErrStaleHeldStage, so a request queued for an
// operation that was aborted or replaced never repoints live/<host>. A
// read that fails is returned as itself.
//
// With a non-nil then (the publication), the whole check runs again, and
// then, with the registry's holds frozen (WithHoldsFrozen, so no SetHold or
// ReleaseHold can land in between), the hold is checked from the frozen
// rows and the claim is re-read; then runs last, inside the freeze. Staging
// takes minutes, so this is what keeps a move aborted or replaced meanwhile
// from having its release published. The registry allows one connection,
// so inside the freeze only the held rows it hands over are read: a row the
// first check found held must still be held by the op there, and a row
// that appeared since must be held by the op too. An unheld row appearing
// where there was none would mean the move finished, which the claim
// re-read refuses.
//
// Inside the freeze, then also holds the host's held-stage lock under
// dataDir (withHeldStageLock), so T7's reading of the live link waits out a
// publication and its rollback.
func heldStageAuthority(reg *registry.Registry, store release.Store, box, dataDir string) func(release.HeldStageRequest, func() error) error {
	return func(req release.HeldStageRequest, then func() error) error {
		rowHeld, err := heldStageCheck(reg, store, box, req)
		if err != nil || then == nil {
			return err
		}
		heldStageBeforeFreeze()
		return reg.WithHoldsFrozen(func(held []registry.Route) error {
			var row *registry.Route
			for i := range held {
				if held[i].Host == req.Host {
					row = &held[i]
				}
			}
			switch {
			case row != nil:
				if err := heldStageRow(*row, req); err != nil {
					return err
				}
			case rowHeld:
				return staleHeldStage("the registry row is no longer held by %s", req.Op)
			}
			ctx, cancel := context.WithTimeout(context.Background(), heldStageFrozenReadTimeout)
			defer cancel()
			obs, err := hostclaim.Read(ctx, store, req.Host)
			if err != nil {
				return fmt.Errorf("host claim for %s: %w", req.Host, err)
			}
			if err := heldStageClaim(obs, req); err != nil {
				return err
			}
			// The publication (link read, bind, swap, re-hash, rollback)
			// holds the host's held-stage lock, which T7's reading takes
			// too (final review finding 1). Taken last, inside the freeze:
			// it is a leaf of the lock order.
			return withHeldStageLock(dataDir, req.Host, then)
		})
	}
}

// heldStageBeforeFreeze runs between the full check and the freeze. It is
// a test seam: the window a hold or claim change can land in.
var heldStageBeforeFreeze = func() {}

func staleHeldStage(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{release.ErrStaleHeldStage}, args...)...)
}

// heldStageCheck is the authority's full check, outside any freeze. It
// reports whether the host has a registry row (held by the op, or the check
// would have refused).
func heldStageCheck(reg *registry.Registry, store release.Store, box string, req release.HeldStageRequest) (bool, error) {
	if !moves.ValidOpID(req.Op) {
		return false, staleHeldStage("malformed op id")
	}
	if box == "" || req.Box != box {
		return false, staleHeldStage("it names box %q and this is %q", req.Box, box)
	}
	rt, err := reg.Get(req.Host)
	if err != nil {
		return false, fmt.Errorf("registry row for %s: %w", req.Host, err)
	}
	if rt != nil {
		if err := heldStageRow(*rt, req); err != nil {
			return false, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), heldStageReadTimeout)
	defer cancel()
	obs, err := hostclaim.Read(ctx, store, req.Host)
	if err != nil {
		return false, fmt.Errorf("host claim for %s: %w", req.Host, err)
	}
	if err := heldStageClaim(obs, req); err != nil {
		return false, err
	}
	raw, _, err := store.Get(ctx, moves.SourceReportKey(moves.ReportPrefix(req.Account, req.App, req.Host, req.Op)))
	if errors.Is(err, os.ErrNotExist) {
		return false, staleHeldStage("the source has not reported its release")
	}
	if err != nil {
		return false, fmt.Errorf("source report for %s: %w", req.Host, err)
	}
	var sr moves.SourceReport
	if err := json.Unmarshal(raw, &sr); err != nil {
		return false, fmt.Errorf("source report for %s: %w", req.Host, err)
	}
	if sr.Release == "" || sr.Release != req.Version {
		return false, staleHeldStage("the source runs %q", sr.Release)
	}
	return rt != nil, nil
}

// heldStageRow admits a registry row: held by the request's op, of the
// request's account and app.
func heldStageRow(rt registry.Route, req release.HeldStageRequest) error {
	if rt.HoldOp != req.Op {
		return staleHeldStage("the registry row is held by %q", rt.HoldOp)
	}
	if release.RouteAccount(rt) != req.Account || rt.App != req.App {
		return staleHeldStage("the registry row is %s/%s", release.RouteAccount(rt), rt.App)
	}
	return nil
}

// heldStageClaim admits a host claim: it names the op, is moving or
// landing, targets the request's box, and is held by its account and app.
func heldStageClaim(obs hostclaim.Observed, req release.HeldStageRequest) error {
	if obs.Absent || obs.Claim == nil {
		return staleHeldStage("the host has no claim")
	}
	op := obs.Claim.Op
	if op.ID != req.Op {
		return staleHeldStage("the claim names op %q", op.ID)
	}
	if op.Kind != hostclaim.KindMoving && op.Kind != hostclaim.KindLanding {
		return staleHeldStage("the claim's op is %s", op.Kind)
	}
	if op.Intent["target"] != req.Box {
		return staleHeldStage("the claim's target is %q", op.Intent["target"])
	}
	if h := obs.Claim.Holder; h == nil || h.Account != req.Account || h.App != req.App {
		return staleHeldStage("the claim is not held by %s/%s", req.Account, req.App)
	}
	return nil
}

// heldStagePass serves the held-stage requests the sandboxed agent left
// for this root pass. A no-op that reads nothing unless a request exists,
// and none exist while CARLOS_MOVES_PHASE1 is off: only a move's target
// writes one. Never fatal.
//
// D3-held: each request passes D3 as adoption would, through a fresh gate
// (this is a fresh root process, as for the adoption pass before it) whose
// bake directory is the healthy history that pass reads.
//
// Settings spec rev 11 §4.3a: each request stages only a build §4.1
// authorizes, a signed promotion record or a pointer of the app verified
// under pub and admitted by r, root's pointer digest ratchet (the one
// adoption uses). Anything else is dropped before a byte is downloaded.
func heldStagePass(ctx context.Context, dataDir, optDir string, pub ed25519.PublicKey, r *release.DigestRatchet, reg *registry.Registry, store release.Store, box string) {
	proof := release.NewRootProofGate(release.ProofPolicyPath, dataDir)
	if err := release.ServeHeldStageRequestsWithPins(ctx, store, pub, r, optDir, dataDir, proof, heldStageAuthority(reg, store, box, dataDir), productionRootGenerationPins()); err != nil {
		log.Printf("adopt: held stage requests: %v", err)
	}
	retireEndedHeldRefusals(ctx, store, dataDir, box)
}

// retireEndedHeldRefusals is root's half of a held refusal's lifecycle
// (D3-held): every refusal record a move's held stage left (the held
// namespace, release.HeldRefusalBase) whose move the host claim no longer
// names as moving or landing into this box is removed, so an aborted or
// abandoned move leaves nothing behind.
// The agent retires the ones it can (movesWorker.retireHeldRefusals), but
// not a record root wrote. A claim that cannot be read keeps the record for
// the next pass. Adoption refusals are never touched, and no claim is read
// unless a held refusal exists.
func retireEndedHeldRefusals(ctx context.Context, store release.Store, dataDir, box string) {
	retired, err := release.RetireHeldRefusals(dataDir, func(r release.Refusal) bool {
		rctx, cancel := context.WithTimeout(ctx, heldStageReadTimeout)
		defer cancel()
		obs, err := hostclaim.Read(rctx, store, r.Host)
		if err != nil {
			return true
		}
		if obs.Absent || obs.Claim == nil {
			return false
		}
		op := obs.Claim.Op
		return op.ID == r.MoveOp && (op.Kind == hostclaim.KindMoving || op.Kind == hostclaim.KindLanding) && op.Intent["target"] == box
	})
	for _, host := range retired {
		log.Printf("adopt: %s: retired the held refusal of a move that is over", host)
	}
	if err != nil {
		log.Printf("adopt: held refusals: %v", err)
	}
}
