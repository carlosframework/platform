package host

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
)

// The instance-key backfill (L21, plan 2026-10-10-instance-key-provision.md
// ruling 7). Every launch path mints CARLOS_INSTANCE_KEY before it reads the
// env, so no process is ever started without one. The backfill gives every
// instance already on a box its key now, at agent start, rather than at its
// next start, so the rollout can be checked box by box before any app adopts
// the key: a host that the backfill names "present" or "minted" is ready.
//
// It runs only where the legacy activator writes <host>.env itself. With
// host claims on, every write to a host's installation runs under the
// claim's guard, and the claim's launch source already mints the key under
// that guard before every cold admission (claim_snapshot.go
// EnsureClaimAdminToken), so a claim box is not backfilled here.

// instanceKeyBackfiller is the activator surface the backfill needs. The
// context bounds the one bucket read a mint makes (ruling 5: nothing is
// minted until the row's configuration is delivered).
type instanceKeyBackfiller interface {
	BackfillInstanceKey(context.Context, registry.Route) (activator.InstanceKeyOutcome, error)
}

// instanceKeyBackfillBudget bounds one pass. Each keyless row costs one
// read of the bucket's configuration before its key is minted, and the
// pass runs before the activator starts, so with the bucket unreachable
// the rows after the budget fail fast rather than each waiting out its
// own read; every one of them mints at its next start.
const instanceKeyBackfillBudget = time.Minute

// instanceKeyRoute selects the rows the backfill writes for: ready,
// activator-spawned instances, the rows execSyncable delivers config to,
// without sidecars and without replicas (a replica is never minted a key,
// ruling 26). A held row (moving, landing, restoring, releasing) belongs to
// its operation and is skipped, as is a provisioning row whose first start
// will mint.
func instanceKeyRoute(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.Host != "" && rt.Socket != "" && !rt.Platform && !rt.Replica &&
		(rt.Status == "" || rt.Status == "ready") &&
		rt.Backing != registry.BackingUnit && rt.Tunnel == "" && rt.Unit == ""
}

// instanceKeyBackfill counts one pass's outcomes. Deferred is a row whose
// configuration sets a key this box has not delivered yet, or whose
// configuration could not be read: not minted, by design, and minted or
// found configured at its next start.
type instanceKeyBackfill struct {
	Minted, Present, FromConfig, NoEnvFile, Deferred, Failed, Skipped int
}

// backfillInstanceKeys runs the backfill over routes, within
// instanceKeyBackfillBudget. It never fails the agent: a host it cannot
// write is logged and counted, and that host's next start mints its key (or
// refuses, loudly, if the same fault is still there). Nothing logged names
// a key.
//
// The error is read before the outcome: a refused or failed row answers
// InstanceKeyFailed (the zero outcome) beside its error, and counting an
// outcome first would call a host ready whose key was never written.
func backfillInstanceKeys(ctx context.Context, routes []registry.Route, b instanceKeyBackfiller) instanceKeyBackfill {
	ctx, cancel := context.WithTimeout(ctx, instanceKeyBackfillBudget)
	defer cancel()
	var st instanceKeyBackfill
	for _, rt := range routes {
		if !instanceKeyRoute(rt) {
			st.Skipped++
			continue
		}
		got, err := b.BackfillInstanceKey(ctx, rt)
		switch {
		case errors.Is(err, activator.ErrInstanceKeyDeferred):
			st.Deferred++
			log.Printf("agent: instance key for %s: %v", rt.Host, err)
			continue
		case err != nil:
			st.Failed++
			log.Printf("agent: instance key for %s: %v (its next start mints it, or refuses for the same reason)", rt.Host, err)
			continue
		}
		switch got {
		case activator.InstanceKeyMinted:
			st.Minted++
		case activator.InstanceKeyPresent:
			st.Present++
		case activator.InstanceKeyFromConfig:
			st.FromConfig++
		case activator.InstanceKeyNoEnvFile:
			st.NoEnvFile++
		case activator.InstanceKeyReplica:
			// Unreachable: instanceKeyRoute drops every replica row. Kept
			// so the counts always sum to the rows listed.
			st.Skipped++
		}
	}
	log.Printf("agent: instance keys: %d minted, %d already present, %d set by app configuration, %d never started here, %d waiting for their configuration, %d failed, %d rows skipped",
		st.Minted, st.Present, st.FromConfig, st.NoEnvFile, st.Deferred, st.Failed, st.Skipped)
	return st
}
