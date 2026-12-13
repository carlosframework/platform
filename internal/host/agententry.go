package host

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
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
// the agent (run). Beside the lease's self it records the same reference
// for the nightly restore drill (boxself.Write), and rewrites it every
// boxSelfEvery until run returns.
func agentEntry(getenv func(string) string, resolve func() (string, error), backoff func(int) time.Duration,
	logf func(string, ...any), identity func() hafresh.Self, run func()) {
	if groupReferenced(getenv) {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		// Unbounded by design (it stays here, #1734), so it is named on
		// the edge's listeners line when slow, as the steps below are.
		endWait := agentPreEdge.step("group reference wait")
		ok := awaitGroupReference(ctx, resolve, backoff, logf)
		endWait()
		stop()
		if !ok {
			return
		}
	}
	endIdentity := agentPreEdge.step("lease identity")
	self := identity()
	endIdentity()
	lease.SetSelf(self)
	logf("agent: lease locks name this box %s", hafresh.OwnerFor(self, os.Getpid(), false))
	// The nightly restore drill publishes under this same reference and
	// cannot work it out itself (boxself). The record is written now and
	// every boxSelfEvery while the agent runs, so one that can no longer
	// be written goes stale and the drill (boxself.ReadFresh) refuses it;
	// a failed write also removes the earlier record where it can. A
	// root-run agent writes nothing there (ls284, drillRecordsArmed): the
	// drill refuses to run as root, and nothing root should publish lives
	// in the carlos user's <data>/monitor.
	if !drillRecordsArmed(agentEuid()) {
		logf("agent: runs as root, so the restore drill's records under <data>/monitor are neither written nor read")
		run()
		return
	}
	// A write the agent or the drill crashed in the middle of leaves a
	// staging directory in <data>/monitor; clear the stale ones first.
	endStaging := agentPreEdge.step("drill staging")
	if err := boxself.ReapStaging(dataDirFrom(getenv)); err != nil {
		logf("agent: clearing crashed writes in the restore drill's records: %v", err)
	}
	// Nor does a plan decision outlive the pass that made it: a box whose
	// plan limits are now switched off starts with none.
	planCopiesStop(getenv, logf)
	selfCtx, stopSelf := context.WithCancel(context.Background())
	publish := func() { publishBoxSelf(dataDirFrom(getenv), groupReferenced(getenv), time.Now(), logf) }
	publish()
	endStaging()
	rewriting := make(chan struct{})
	go func() {
		defer close(rewriting)
		everyTick(selfCtx, boxSelfEvery, publish)
	}()
	defer func() {
		stopSelf()
		<-rewriting
	}()
	run()
}

// agentEuid is the agent's effective uid; a test pins it.
var agentEuid = os.Geteuid

// drillRecordsArmed reports whether an agent running as euid writes the
// restore drill's records (self.json, verify-assign.json,
// plan-copies.json) and reads its local verdicts (verify.json), all under
// <data>/monitor, which the carlos user owns. A root-run agent does none of it (census ruling
// ls284, #280, as restartWatchFile and engineBeatArmed): root takes no
// input or authority from a file an agent-user process can write. The
// shipped unit runs the agent as carlos, so this costs nothing there.
func drillRecordsArmed(euid int) bool { return euid != 0 }

// boxSelfEvery is how often the agent rewrites its record for the drill.
var boxSelfEvery = 5 * time.Minute

// publishBoxSelf records the reference the lease names now (lease.
// CurrentSelf) for the drill, logging a failure.
func publishBoxSelf(dataDir string, group bool, now time.Time, logf func(string, ...any)) {
	if err := boxself.Write(dataDir, boxself.Self{Ref: lease.CurrentSelf().Ref, Group: group, At: now}); err != nil {
		logf("agent: the restore drill's record of this box could not be written: %v", err)
	}
}

// everyTick calls f every d until ctx ends.
func everyTick(ctx context.Context, d time.Duration, f func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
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
