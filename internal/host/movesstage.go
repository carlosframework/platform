package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// heldMaterialize is release.MaterializeHeld as a variable, so a test can
// make the stage fail the way a read-only version store does on a hardened
// box (the sandboxed agent cannot write /opt/carlos).
var heldMaterialize = release.MaterializeHeld

// heldReleaseReady is T7 in production (§7.3, §9.2, round-4 finding 6): the
// pinned release (the source report's Release) is staged for the held row
// and live/<host> points at it, under the same authority the root relay
// uses (heldStageAuthority: the claim is this move's and targets this box,
// the row is absent or held by the op, the source reports this release).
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
