package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// heldMaterialize is release.MaterializeHeld as a variable, so a test can
// make the stage fail the way a read-only version store does on a hardened
// box (the sandboxed agent cannot write /opt/carlos).
var heldMaterialize = release.MaterializeHeld

// heldStageVerified is release.StageHeldVerified as a variable, so a test can
// make T7's stage under the claim fail the way a read-only version store
// does.
var heldStageVerified = release.StageHeldVerified

// heldReleaseHooks builds the two release checks a move's held row needs
// (moves design §7.3 and §9.2, amended 2026-10-12 by Paul's T7 ruling):
// ready is T7, asked while the move prepares; live is the configured step's,
// asked by the landing (and a return's install) before it installs the
// database.
//
// With the claim off (writes.Enabled false) both are heldReleaseReady,
// unchanged: T7 stages the pinned release and publishes live/<host>, and
// configured asks the same question.
//
// Under the claim T7 cannot publish: a moving claim grants no held write
// (MovesClaimPolicy), and live/<host> is this host's file. So ready is
// heldReleaseStaged, which stages and verifies without publishing, and live
// is heldReleasePublished, which publishes under the landing's held-release
// selection, where MovesClaimPolicy grants it, and then reads it back.
func heldReleaseHooks(writes hostwrite.Config, reg *registry.Registry, optDir, dataDir, box string, pub ed25519.PublicKey, r *release.DigestRatchet, proof *release.ProofGate, requestStage func(host, ver string, err error)) (ready, live func(context.Context, release.Store, provision.Record, string) moves.Check) {
	return heldReleaseHooksVia(heldReleaseVia{}, writes, reg, optDir, dataDir, box, pub, r, proof, requestStage)
}

// heldReleaseHooksVia is heldReleaseHooks with root's held-release path
// (Task 7b): under the claim, with via.Relay set, a stage this process
// cannot write is asked of root (stage only, then verified here), and the
// publication is root's, inside root's own held-release selection; the
// agent never publishes live/<host> itself. With via.Relay nil it is Task
// 7's behaviour. With the claim off via is not consulted.
func heldReleaseHooksVia(via heldReleaseVia, writes hostwrite.Config, reg *registry.Registry, optDir, dataDir, box string, pub ed25519.PublicKey, r *release.DigestRatchet, proof *release.ProofGate, requestStage func(host, ver string, err error)) (ready, live func(context.Context, release.Store, provision.Record, string) moves.Check) {
	if !writes.Enabled {
		ready = heldReleaseReady(reg, optDir, dataDir, box, pub, r, proof, requestStage)
		return ready, ready
	}
	return heldReleaseStaged(via, reg, optDir, dataDir, box, pub, r, proof), heldReleasePublished(via, writes, optDir, dataDir, box, pub, r, proof)
}

// heldReleaseStaged is T7 under the claim (Paul, 2026-10-12): the pinned
// release is staged into the shared version store and verified
// (release.StageHeldVerified: D3's admit, §4.1's authorization, the
// digest-bound stage and D3's bind on the staged bytes), under the same
// authority as before (heldStageAuthority: the claim is this move's and
// targets this box, the row is absent or held by the op, the source reports
// this release). live/<host> is never touched and nothing is selected: the
// publication is the configured step's (heldReleasePublished).
//
// A version store this process cannot write is asked of root over its
// control socket (Task 7b, via.Relay): root re-reads the claim, the record
// and the source's report, stages and verifies, and never publishes. Root's
// answer is a hint: T7 passes only on this process's own stage of the same
// version afterwards, which finds the bytes staged and verifies them
// (writing nothing to the version store when they are the release's). With
// no relay, or a root that has no such route, a blocked stage is
// t7NotStaged. Nothing is ever left for the old file relay: it publishes,
// and it refuses held rows while CARLOS_HOST_CLAIM is on.
func heldReleaseStaged(via heldReleaseVia, reg *registry.Registry, optDir, dataDir, box string, pub ed25519.PublicKey, r *release.DigestRatchet, proof *release.ProofGate) func(context.Context, release.Store, provision.Record, string) moves.Check {
	return func(ctx context.Context, s release.Store, rec provision.Record, version string) moves.Check {
		req := release.HeldStageRequest{Account: rec.Account, App: rec.App, Host: rec.Host, Version: version, Op: rec.Move.ID, Box: box}
		if err := heldStageAuthority(reg, s, box, dataDir)(req, nil); err != nil {
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7Failed}
		}
		rt := registry.Route{Host: rec.Host, Kind: "instance", App: rec.App, Account: rec.Account, HoldOp: rec.Move.ID}
		_, err := heldStageVerified(ctx, s, pub, r, optDir, rt, version, proof)
		if errors.Is(err, release.ErrStageBlocked) && via.Relay != nil {
			logMoveStage(rec.Host, version, err)
			if err = via.stage(ctx, s, rec, box, version); err == nil {
				_, err = heldStageVerified(ctx, s, pub, r, optDir, rt, version, proof)
			}
		}
		switch {
		case err == nil:
			return moves.Check{OK: true}
		case errors.Is(err, release.ErrHeldNotProven):
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7NotProven}
		case errors.Is(err, release.ErrStageBlocked), errors.Is(err, errHeldReleaseUnavailable):
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7NotStaged}
		default:
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7Failed}
		}
	}
}

// heldReleasePublished is the configured step's release under the claim
// (§9.2 as amended 2026-10-12): the release is published for the held row
// under a held-release selection (writes.Select), which MovesClaimPolicy
// grants at the landing's configured, and the dirty return's, for exactly
// the pinned (or recorded) release. release.MaterializeHeldUnder stages it
// outside the selection (T7 has normally staged it already) and swaps
// live/<host> inside it, under the identity naming exactly version, with
// the host's held-stage lock (withHeldStageLock) inside the selection. It
// then passes only on release.VerifyHeldLive under that lock, the reading T7
// makes with the claim off. A link already live and proven is not published
// again, so a replay selects nothing.
//
// With via.Relay set (Task 7b, production under the claim) the agent never
// publishes: it asks root, with the claim tuple it observes and the render
// hash configured journalled under the row's hold op, and root publishes
// inside its own held-release selection. The agent then passes only on its
// own reading. Root's not-yet, refusal or absence fails this pass, and the
// configured step asks again on the next.
func heldReleasePublished(via heldReleaseVia, writes hostwrite.Config, optDir, dataDir, box string, pub ed25519.PublicKey, r *release.DigestRatchet, proof *release.ProofGate) func(context.Context, release.Store, provision.Record, string) moves.Check {
	return func(ctx context.Context, s release.Store, rec provision.Record, version string) moves.Check {
		if rec.Move == nil {
			return moves.Check{Reason: t7Failed}
		}
		rt := registry.Route{Host: rec.Host, Kind: "instance", App: rec.App, Account: rec.Account, HoldOp: rec.Move.ID}
		lock := func(read func() error) error { return withHeldStageLock(dataDir, rec.Host, read) }
		verified := func() (moves.Check, error) {
			err := release.VerifyHeldLive(ctx, s, optDir, rt, version, proof, lock)
			switch {
			case err == nil:
				return moves.Check{OK: true}, nil
			case errors.Is(err, release.ErrHeldNotProven):
				return moves.Check{Reason: t7NotProven}, err
			default:
				return moves.Check{Reason: t7Failed}, err
			}
		}
		c, err := verified()
		if c.OK {
			return c
		}
		if !errors.Is(err, release.ErrHeldNotLive) {
			logMoveStage(rec.Host, version, err)
			return c
		}
		if via.Relay != nil {
			err := via.publish(ctx, s, rt, rec.Move.ID, heldReleaseHoldOp(rec), box, dataDir, version)
			switch {
			case errors.Is(err, release.ErrHeldNotProven):
				logMoveStage(rec.Host, version, err)
				return moves.Check{Reason: t7NotProven}
			case err != nil:
				logMoveStage(rec.Host, version, err)
				return moves.Check{Reason: t7Failed}
			}
			if c, err = verified(); !c.OK {
				logMoveStage(rec.Host, version, err)
			}
			return c
		}
		work, err := writes.Select(ctx, rec.Host, movesActionHeldRelease)
		if err != nil {
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7Failed}
		}
		_, err = heldMaterializeUnder(ctx, s, pub, r, optDir, rt, version, proof, work, lock)
		switch {
		case errors.Is(err, release.ErrHeldNotProven):
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7NotProven}
		case errors.Is(err, release.ErrStageBlocked):
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7NotStaged}
		case err != nil:
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7Failed}
		}
		if c, err = verified(); !c.OK {
			logMoveStage(rec.Host, version, err)
		}
		return c
	}
}

// heldMaterializeUnder is release.MaterializeHeldUnder as a variable, a test
// seam like heldMaterialize.
var heldMaterializeUnder = release.MaterializeHeldUnder

// heldReleaseProbeRelease is the probe owners' Release (movesProbeOwners,
// a landing's and a recovery's probe) under the claim on a box whose agent
// cannot write /opt/carlos (Task 7b). A release already live and proven
// for the row is read, not published again, so a probe restart asks root
// nothing. Otherwise the agent's own held-release selection (work) is
// checked once, so a request is never sent for a selection the agent has
// already lost, and root is asked to publish: root selects held-release
// itself and publishes inside that selection, under the render hash
// journalled for rt's hold op. The probe then passes only on the agent's
// own reading. The work's check grants root nothing.
func heldReleaseProbeRelease(via heldReleaseVia, s release.Store, box, optDir, dataDir string, proof *release.ProofGate) func(ctx context.Context, rt registry.Route, version string, work hostwrite.Work) error {
	return func(ctx context.Context, rt registry.Route, version string, work hostwrite.Work) error {
		if via.Relay == nil || work == nil {
			return hostwrite.ErrUnavailable
		}
		lock := func(read func() error) error { return withHeldStageLock(dataDir, rt.Host, read) }
		err := release.VerifyHeldLive(ctx, s, optDir, rt, version, proof, lock)
		if err == nil || !errors.Is(err, release.ErrHeldNotLive) {
			return err
		}
		if err := work.With(ctx, hostwrite.Identity{Release: version}, func() error { return nil }); err != nil {
			return err
		}
		if err := via.publish(ctx, s, rt, "", rt.HoldOp, box, dataDir, version); err != nil {
			return err
		}
		return release.VerifyHeldLive(ctx, s, optDir, rt, version, proof, lock)
	}
}

// heldReleaseReady is T7 in production with the claim off (§7.3, §9.2,
// round-4 finding 6; heldReleaseHooks), and the configured step's release
// then too: the pinned release (the source report's Release) is staged for
// the held row and live/<host> points at it, under the same authority the
// root relay uses (heldStageAuthority: the claim is this move's and targets
// this box, the row is absent or held by the op, the source reports this
// release).
// On a hardened box the stage is blocked, so a held-stage request is left
// for the root stage pass (release.ServeHeldStageRequests) and its marker
// touched.
//
// T7 passes only on release.VerifyHeldLive (final review finding 1): at
// check time the authority holds, D3 admits the release under the policy in
// force, and, under the host's held-stage lock (withHeldStageLock, the lock
// every publication holds across its swap, re-hash and rollback), the link
// names the version and D3's bind accepts the bytes it names. A link alone
// is never evidence: the publication may be about to roll it back, and the
// bytes or the policy may have changed since it was written. An existing
// link that fails is t7NotProven and is left alone.
//
// proof is D3's gate (controller ruling D3-held): the held stage admits the
// pinned release as adoption would, before staging and so before any
// relay, and again on the staged bytes before publishing. A refusal is
// t7NotProven and live/<host> is untouched. It is the held path's own gate,
// never agentProofGate: a wait it records for a held host would sit on the
// adoption waiting list, which the fast loop sweeps, for a host adoption
// never visits.
//
// pub and r are §4.1's evidence (settings spec rev 11 §4.3a): the stage
// installs only a build a promotion record or a pointer of the app,
// verified under pub and admitted by r (the agent's pointer digest
// ratchet), authorizes. Anything else is release.ErrHeldNotAuthorized,
// before anything is downloaded or relayed, and T7 fails (t7Failed). A nil
// pub verifies nothing, so every held stage is refused.
func heldReleaseReady(reg *registry.Registry, optDir, dataDir, box string, pub ed25519.PublicKey, r *release.DigestRatchet, proof *release.ProofGate, requestStage func(host, ver string, err error)) func(context.Context, release.Store, provision.Record, string) moves.Check {
	return func(ctx context.Context, s release.Store, rec provision.Record, version string) moves.Check {
		req := release.HeldStageRequest{Account: rec.Account, App: rec.App, Host: rec.Host, Version: version, Op: rec.Move.ID, Box: box}
		auth := heldStageAuthority(reg, s, box, dataDir)
		if err := auth(req, nil); err != nil {
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7Failed}
		}
		rt := registry.Route{Host: rec.Host, Kind: "instance", App: rec.App, Account: rec.Account, HoldOp: rec.Move.ID}
		lock := func(read func() error) error { return withHeldStageLock(dataDir, rec.Host, read) }
		verified := func() (moves.Check, bool) {
			err := release.VerifyHeldLive(ctx, s, optDir, rt, version, proof, lock)
			switch {
			case err == nil:
				return moves.Check{OK: true}, true
			case errors.Is(err, release.ErrHeldNotProven):
				logMoveStage(rec.Host, version, err)
				return moves.Check{Reason: t7NotProven}, true
			case errors.Is(err, release.ErrHeldNotLive):
				return moves.Check{Reason: t7Failed}, false
			default:
				logMoveStage(rec.Host, version, err)
				return moves.Check{Reason: t7Failed}, true
			}
		}
		if c, done := verified(); done {
			return c
		}
		_, err := heldMaterialize(ctx, s, pub, r, optDir, rt, version, proof, func(publish func() error) error { return auth(req, publish) })
		switch {
		case errors.Is(err, release.ErrHeldNotProven):
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7NotProven}
		case errors.Is(err, release.ErrStageBlocked):
			if werr := writeHeldStageRequest(dataDir, req); werr != nil {
				logMoveStage(rec.Host, version, werr)
				return moves.Check{Reason: t7Failed}
			}
			if requestStage != nil {
				requestStage(rec.Host, version, err)
			}
			return moves.Check{Reason: t7Waiting}
		case err != nil:
			logMoveStage(rec.Host, version, err)
			return moves.Check{Reason: t7Failed}
		}
		// Published by this call: T7 passes on the same reading as ever.
		c, _ := verified()
		return c
	}
}

func logMoveStage(host, version string, err error) {
	log.Printf("moves: %s: T7: stage %s: %v", host, version, err)
}

// writeHeldStageRequest leaves req for the root stage pass at
// HeldStageDir/<host>.json, atomically: written under a name the pass skips
// (a leading dot) and renamed into place.
func writeHeldStageRequest(dataDir string, req release.HeldStageRequest) error {
	dir := release.HeldStageDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+req.Host+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, req.Host+".json")); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
