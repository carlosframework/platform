package host

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
)

// groupReferenceBackoff is how long agentEntry waits after the n-th
// failed read of a group box's reference (n from 1): a second, doubling,
// at most 30 seconds.
func groupReferenceBackoff(n int) time.Duration {
	d := time.Second
	for ; n > 1 && d < 30*time.Second; n-- {
		d *= 2
	}
	return min(d, 30*time.Second)
}

// agentEntry is RunAgent's order. A box its region's group launched (the
// CARLOS_BOX_REFERENCE=group marker) first resolves its group reference,
// whatever the claim and region HA switches say: metricsBoxLabel answers
// "" until it resolves, and the loops runAgent starts (the edges file,
// the registry snapshot, metrics, usage, the layout box, the moves pass)
// read the label once and keep it for the process. It asks IMDS again
// with backoff, logging each failure's cause, until it answers or the
// process is told to stop. Any other box resolves nothing. Then, on every
// box, whatever CARLOS_REGION_HA says, it names the box every lease lock
// this process writes belongs to (lease.SetSelf with identity's answer,
// read after the wait so a group box's reference is resolved), and starts
// the agent (run).
func agentEntry(getenv func(string) string, resolve func() (string, error), backoff func(int) time.Duration,
	logf func(string, ...any), identity func() hafresh.Self, run func()) {
	if groupReferenced(getenv) {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		ok := awaitGroupReference(ctx, resolve, backoff, logf)
		stop()
		if !ok {
			return
		}
	}
	self := identity()
	lease.SetSelf(self)
	logf("agent: lease locks name this box %s", hafresh.OwnerFor(self, os.Getpid(), false))
	run()
}

// awaitGroupReference asks resolve until it answers, waiting backoff(n)
// after the n-th failure; false when ctx ends first.
func awaitGroupReference(ctx context.Context, resolve func() (string, error), backoff func(int) time.Duration, logf func(string, ...any)) bool {
	for n := 1; ; n++ {
		ref, err := resolve()
		if err == nil {
			logf("agent: this box's group reference is %s", ref)
			return true
		}
		wait := backoff(n)
		logf("agent: this box's group reference could not be read from its identity document (attempt %d): %v; the agent starts once it is, asking again in %s", n, err, wait)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}
