package activator

import (
	"context"
	"log"
	"time"
)

// defaultWakeSlots is how many wakes run at once on one box (discussion
// #524). Every instance has its own memory cap, but nothing else bounded how
// many wake together: a burst of first requests (a crawler, a schedule firing
// on the hour, a restart) started every lease claim, restore and boot at
// once, and the box's combined charge crossed carlos.slice's MemoryHigh before
// any single tenant reached its own cap. Past that line the kernel reclaims
// the whole slice, the agent included, and the box thrashes instead of
// killing anyone. Queueing the wakes caps the start-up spike: the restore and
// the boot are the expensive part, and once an instance is up its working
// set is smaller.
//
// Four, under workerBootConcurrency's eight: that bound is a boot pass over
// sidecars on a box nobody is visiting yet, and this one has to hold while
// the box is serving. The boot pass's wakes take these slots too, so in
// effect it now starts four at a time. A wake that waits longer than
// wakeWaitBound for its slot answers its requester with the usual wake
// timeout; the wake itself carries on and the next request finds it.
//
// The cost: a slot is held for the whole wake, so four slow wakes (a rootfs
// release inside its ceiling) hold every other wake on the box behind them.
// That is the trade for a box that stays up; memory-aware admission (#524's
// spec) replaces the fixed count.
const defaultWakeSlots = 4

// wakeSlotCount is n, or the default for zero or less.
func wakeSlotCount(n int) int {
	if n <= 0 {
		return defaultWakeSlots
	}
	return n
}

// acquireWakeSlot waits for one of the box's wake slots. It returns the
// release, or nil when ctx ended first: a wake cancelled while queued (a
// fence, shutdown, its ceiling) takes no slot, so it cannot hold one up for
// the wakes behind it. A wait worth noticing is logged with the queue it
// waited behind, because "woke in 9s (spawn 400ms)" is otherwise
// indistinguishable from a slow restore.
func (a *Service) acquireWakeSlot(ctx context.Context, host string) func() {
	if a.wakeSlots == nil {
		// A Service built without New (a test literal) has no limit.
		return func() {}
	}
	release := func() { <-a.wakeSlots }
	select {
	case a.wakeSlots <- struct{}{}:
		return release
	default:
	}
	start := time.Now()
	select {
	case a.wakeSlots <- struct{}{}:
		if waited := time.Since(start); waited >= time.Second {
			log.Printf("activator: %s: waited %s for a wake slot (%d at once on this box)", host, waited.Round(time.Millisecond), cap(a.wakeSlots))
		}
		return release
	case <-ctx.Done():
		return nil
	}
}
