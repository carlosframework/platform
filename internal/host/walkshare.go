package host

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// One record listing shared across the legs of a pass (fleet first
// reconcile plan, Task 5; the "Fresh-read rules" table there says which leg
// may reuse it and why). On a fleet box every record walk lists the
// account's whole apps subtree over the store door, seconds on a big
// account, and a pass listed once per leg.
//
// Two lifetimes, never longer:
//
//   - A reconcile hold (reconcileSerializedAuth): the offline view's re-read
//     when it runs, the instance scan and the sidecar scan list once.
//   - The boot walk (fastBoot.start): the first clean listing read at arming,
//     normally the offline keep view's, is reused by the runs boot pass and
//     by the first tick's reconcile, which takes it only if no reconcile
//     began or was running since the boot walk started (reconcileEpoch), so
//     a pass's listing is never older than the previous pass's (S3
//     change-index design §4.3), and only if the serial the first tick
//     seeds is the one read before the boot walk began (confirmBootWalk):
//     a bump in between may carry a record the listing missed, and the
//     seed puts that bump behind the box, so the hold lists for itself. It
//     lives in the context fastBoot hands the views, the runs boot pass and
//     the first tick, and nowhere else.
//
// The moves pass never takes either (§4.3: it acts only on its own walk), and
// nothing else reads them. Only listings are shared: every leg reads every
// record and slot it acts on itself.

// shareRecordWalks turns the sharing on. Tests turn it off to count the walks
// as they were before.
var shareRecordWalks = true

// reconcileEpoch counts reconcile holds: it moves when a hold begins and when
// it ends, so it is even only while none runs, and a value read before a walk
// still matches after it only if no hold began or ran meanwhile.
var reconcileEpoch atomic.Uint64

type bootWalkKey struct{}

// bootWalk is the boot walk's share, and the reconcile epoch and the serial
// read before it.
type bootWalk struct {
	share     *provision.WalkShare
	epoch     uint64
	serial    int64
	serialOK  bool        // the serial read before the walk read
	confirmed atomic.Bool // the first tick seeded that same serial
	taken     atomic.Bool // the first reconcile hold has looked at it
}

// withBootWalk returns ctx carrying a fresh boot walk, the epoch and the
// serial read now, before the walk: one GET of the serial per boot. With
// sharing off it returns ctx unchanged and reads nothing.
func withBootWalk(ctx context.Context, s release.Store) context.Context {
	if !shareRecordWalks {
		return ctx
	}
	b := &bootWalk{share: provision.NewWalkShare(), epoch: reconcileEpoch.Load()}
	if s != nil {
		doc, _, err := release.ReadSerial(ctx, s)
		b.serial, b.serialOK = doc.Serial, err == nil
	}
	return context.WithValue(ctx, bootWalkKey{}, b)
}

// confirmBootWalk is the first tick's serial seed: the boot walk stays
// takeable only if the serial read before it read cleanly and equals seed.
// Never called (a held or unread serial), the boot walk is never taken.
func confirmBootWalk(ctx context.Context, seed int64) {
	if b, ok := ctx.Value(bootWalkKey{}).(*bootWalk); ok && b.serialOK && b.serial == seed {
		b.confirmed.Store(true)
	}
}

// bootWalkShare is the boot walk's share in ctx, nil outside the boot.
func bootWalkShare(ctx context.Context) *provision.WalkShare {
	if b, ok := ctx.Value(bootWalkKey{}).(*bootWalk); ok {
		return b.share
	}
	return nil
}

// takeBootWalk is the boot walk for a reconcile hold, under reconcileMu
// before the hold moves the epoch: once per boot, only once the first tick
// confirmed the serial (confirmBootWalk), only if no reconcile was
// running when the boot walk was set up and none has begun since, and only
// if it already holds a listing, so the hold knows the earliest read it
// takes before it starts (a listing another leg is still reading is not
// taken). nil otherwise, and the hold lists for itself.
func takeBootWalk(ctx context.Context) *provision.WalkShare {
	b, ok := ctx.Value(bootWalkKey{}).(*bootWalk)
	if !ok || !b.taken.CompareAndSwap(false, true) || !b.confirmed.Load() {
		return nil
	}
	if b.epoch%2 != 0 || reconcileEpoch.Load() != b.epoch {
		return nil
	}
	if _, filled := b.share.ListedAt(); !filled {
		return nil
	}
	return b.share
}

// beginHoldWalk starts a reconcile hold's shared walk, under reconcileMu
// before the hold reads any record: *walk is the boot walk if takeBootWalk
// gives it, else a fresh share (sharing on), and nil over a record view
// snapshot (cached), whose reads are the snapshot's. Then reconcileEpoch
// moves for the hold. When the share already holds a listing, *walkStarted
// and *passStart go back to its earliest read. The returned func ends the
// hold's epoch; the hold defers it.
func beginHoldWalk(ctx context.Context, cached bool, walk **provision.WalkShare, walkStarted, passStart *time.Time) (end func()) {
	w := takeBootWalk(ctx)
	reconcileEpoch.Add(1)
	switch {
	case cached:
		w = nil // a snapshot pass lists nothing of its own to share
	case w == nil && shareRecordWalks:
		w = provision.NewWalkShare()
	}
	if at, ok := w.ListedAt(); ok {
		*walkStarted = minTime(*walkStarted, at)
		*passStart = minTime(*passStart, at)
	}
	*walk = w
	return func() { reconcileEpoch.Add(1) }
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
