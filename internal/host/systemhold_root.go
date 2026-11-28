package host

import (
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Root's half of the per-box update hold (#1442, B1; round 3 ruling 1).
// The agent's hold check is an early skip; correctness rests here. Root
// judges the hold on the pointer it has just read and verified for the
// request (runLocked, beside the tuple check), by its own clock, before
// anything that could stop the agent: no guard transaction, no staging, no
// drain, no install. It adds no store read: the pointer is the one
// verifyPointer already returned.
//
// The box's identity is root's own: CARLOS_FLEET and the fleet label from
// /etc/carlos/host.env (the unit's EnvironmentFile), or a platform box's
// status label from /etc/machine-id. Both are root-owned; neither is
// anything the agent, an app or a tenant can write.

// errSystemHeld is a hold deferral. It wraps errSystemDeferred, so every
// caller that treats a deferral as "nothing changed, ask again" does so,
// and record writes it as systemOutcomeHeld: not a failure, no backoff.
var errSystemHeld = fmt.Errorf("%w: held", errSystemDeferred)

// systemOutcomeHeld is root's answer for a request whose pointer holds this
// box. Not terminal: the agent asks again at its normal cadence.
const systemOutcomeHeld = "held"

// holdDefers is the one hold check every root path that can stop the agent
// for a promote passes through (TestRootHoldCheckGuardsEveryPromoteRestart).
// nil when the pointer does not hold this box at root's now.
func (a *systemApplier) holdDefers(p *release.SystemPointer) error {
	if a.holdLabel == "" || p == nil {
		return nil
	}
	h, ok := p.HoldFor(a.holdFleet, a.holdLabel)
	if !ok || !h.InForce(a.ops.now()) {
		return nil
	}
	return fmt.Errorf("%w until %s (set by %s)", errSystemHeld, h.Until.UTC().Format(time.RFC3339), h.SetBy)
}

// outcomeFor is record's outcome for err: held before deferred, since a
// hold is a deferral too.
func outcomeFor(err error) string {
	switch {
	case errors.Is(err, errSystemHeld):
		return systemOutcomeHeld
	case errors.Is(err, errSystemDeferred):
		return systemOutcomeDeferred
	}
	return systemOutcomeRefused
}
