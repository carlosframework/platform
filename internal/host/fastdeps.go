package host

import (
	"context"
	"crypto/ed25519"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Fast-converge cadence and clamps (carlos-deploy spec §3-§4). The tick is
// the serial poll's latency promise (~2s from console bump to pass); the
// clamp bounds what a burst of console writes can cost (one full pass set
// per 5s, with the last bump deferred, never dropped); the backoff bounds
// what a permanently-unstageable route can cost (one look per 5min at the
// cap, instead of one per tick forever).
const (
	fastTickEvery   = 2 * time.Second
	fastFullClamp   = 5 * time.Second
	fastBackoffBase = 2 * time.Second
	fastBackoffCap  = 5 * time.Minute

	// The restart-failure hold (noteRestartFailed) starts higher and caps
	// higher than the staging backoff above, because what it bounds is not
	// a retry's COST to this box but a service CYCLE on a tenant's process:
	// re-attempting a version whose restart just failed repoints, performs a
	// REAL restart of the running old service, fails, rolls back and starts
	// it again — retrying that 2 seconds later is near-certain to do it all
	// again. 30s → 15m doubling means a persistently broken head costs a
	// handful of honest cycles in its first half hour and then four an hour
	// from this loop, with the hourly floors' one-each on top — instead of
	// one every other second for as long as the broken head stands.
	fastRestartBackoffBase = 30 * time.Second
	fastRestartBackoffCap  = 15 * time.Minute
)

// fastDeps is one fastConvergeLoop's state and seams — a struct so the tick
// is testable without goroutines, env vars, or sleeps.
type fastDeps struct {
	movedReader  *demoMovedReader
	coordinator  interface{ SignalTick() }
	reg          *registry.Registry
	store        release.Store
	pub          ed25519.PublicKey
	optDir       string
	restart      func(string) error
	passOpts     []release.PassOption      // fastPassOpts — every sweep pass carries all of them
	fullPass     func(ctx context.Context) // reconcile → adopt → config sync, or a test hook
	restartLeg   func(ctx context.Context) // the `carlos restart` check (issue #113), or a test hook
	wakeLeg      func(ctx context.Context) // the sidecar wake check (design: sidecar members), or a test hook
	scheduleLeg  func(ctx context.Context) // the schedule converge (spec §6.2), or a test hook; nil = not armed
	layoutLeg    func(ctx context.Context) // the layout pass (isolated-exec design §8.2), or a test hook; nil = not armed
	systemLeg    *systemLeg                // the platform self-update leg (spec §4); nil = not armed
	proof        *release.ProofGate        // D3's gate (agentProofGate); nil = no proof waits to keep
	mintLeg      func(ctx context.Context) // D3's mint asker (proofask.go); nil = not armed
	lastSerial   int64
	seeded       bool
	lastFull     time.Time
	notBefore    map[string]time.Time
	step         map[string]time.Duration
	restartHold  map[string]*restartFailure // hosts held out of the sweep after a failed restart; see noteRestartFailed
	serialBroken bool                       // last ReadSerial failed and was logged; reset on success
	serialNotify chan<- struct{}
	// policyRev takes the app-policy token from every successful serial
	// read, the seed included (#1357): policyRevNoter, set on a fleet box
	// only. nil: the token is not noted.
	policyRev func(string)

	// The change index (CARLOS_CHANGE_INDEX=read, S3 change-index design
	// §4.5); watch nil leaves the tick exactly as before. The watch is shared
	// with the record view, so Poll's moved list is advisory: the tick diffs
	// Observed against indexActed, the generations it last acted on, and
	// moves that map on only once a pass has covered them.
	watch       *release.ChangeWatch
	scopedPass  func(ctx context.Context, moved []string) // passLegs.scoped, or a test hook
	fullDue     *atomic.Bool                              // the backstop's request for a full pass; nil = none
	indexActed  map[string]uint64                         // nil until the first good observation seeds it
	indexBroken bool                                      // last Poll failed and was logged; reset on success

	// canaryGate gates the sweep's canary pointer reads (spec §5): a canary
	// route stays a member of every tick, but its group's pointer is read
	// only when the app's scope moved, the last read failed or is the
	// backstop's age, or a route of the group is not live on the head that
	// read returned (canaryHeads). nil: every pointer is read, as before.
	canaryGate  *release.ReadGate
	canaryHeads map[[3]string]canaryRead // (account, app, channel) -> its group's last good read

	// restartGain baselines, on every tick, the apps this box gained since
	// the agent armed (restartGainSeed), so the first restart request after
	// a fresh box comes up is acted on. nil = not armed.
	restartGain func(ctx context.Context, now time.Time)

	// managedReady is a joining managed box's ready leg (managedJoin.readyLeg),
	// asked after the serial read on every tick; nil on a BYO box.
	managedReady func(ctx context.Context, now time.Time, serial int64, serialOK bool)
	// signinMirror is the edge's sign-in mirror (armedSigninMirror.Load),
	// handed every serial the tick reads (observeSigninSerial); nil = none.
	signinMirror func() *edge.SigninMirror

	// startup times the parts of the first tick after the agent starts
	// (startuptiming.go); nil on every other tick, where its calls do
	// nothing.
	startup *startupSteps

	// serialAfter holds the serial unread, and so unseeded, until it is
	// closed: fastBoot closes it when the request baselines have read, so a
	// request they take as history has its serial bump taken as history too
	// (fastBoot's comment). nil: no hold.
	serialAfter <-chan struct{}
	// fullBeforeSeed is set when a full pass ran on a tick whose serial was
	// held: the seed asks for one more full pass, for whatever the bumps it
	// absorbed carried while that pass was running.
	fullBeforeSeed bool
}

// serialHeld reports whether this tick must leave the serial unread
// (serialAfter still open), and drops the hold once it has opened.
func (d *fastDeps) serialHeld() bool {
	if d.serialAfter == nil {
		return false
	}
	select {
	case <-d.serialAfter:
		d.serialAfter = nil
		return false
	default:
		return true
	}
}

// canaryRead is one canary group's last good pointer read: the head it
// returned, the app scope's generation captured before it, and when. The
// gate's mark is per app scope, so another channel of the same app can mark
// it; a group is settled only on its own read (final review R1, finding 6).
type canaryRead struct {
	head string
	gen  uint64
	at   time.Time
}

// restartFailure is one host's cross-pass memo of a version its restart
// refused: which version failed, the current hold step, and when the sweep
// may try that host again. Kept on the loop (fastDeps), never in
// release.Pass — the pass stays stateless; this loop is the caller whose
// cadence needs the bound.
type restartFailure struct {
	ver       string
	step      time.Duration
	notBefore time.Time
}
