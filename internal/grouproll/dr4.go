package grouproll

import (
	"context"
	"strings"
)

// The DR-4 lock rule for a roll (group roll verb spec V13). Under DR-4 a
// roll restarts the member's edge with no drain, so only a member no lock
// names may roll ("Replace only lock-free members"). The script printed
// the rule and went on; the Go verb runs the departures' lock sweep
// (locksNamingMember) twice:
//
//   - up front, immediately before the first group write: a lock naming
//     the member, a config without data_bucket or data_prefix, or a sweep
//     that cannot read closes the transaction floor-refused with no group
//     write, as a preflight refusal closes. A resumed process sweeps again
//     before the next write that leads to Standby (lower-minimum or
//     enter), whatever intents the journal holds: an intent is written
//     before dispatch. A finding then sends no further write except the
//     restore of a minimum the group shows lowered, and closes
//     lock-refused;
//   - again immediately before the action, with the member in Standby and
//     the permit granted (the member may have taken a lease in between):
//     the same findings journal lock-refused and stop the mutation, and
//     the member returns unchanged through the failed drain's return (the
//     roll's return executor, chosen by Classify), which revokes the
//     permit, restores the shape and closes the transaction lock-refused.
//
// The drain rule is unchanged: H5 (preAction) covers it.

// dr4Applies: this transaction is a roll under DR-4 (the probe and the
// departures never reach here with a DR-4 rule to act on).
func (e *Engine) dr4Applies() bool {
	return !e.probe && e.kind() == "roll" && e.rule() == "dr4" && !e.seams.skipDR4Locks
}

// dr4Sweep is locksNamingMember, refusing floor_config when the config
// cannot name the data bucket and prefix to sweep: never roll blind.
func (e *Engine) dr4Sweep(ctx context.Context) ([]string, error) {
	if e.c.DataBucket == nil || e.c.DataPrefix == nil {
		return nil, refuse("floor_config")
	}
	return e.locksNamingMember(ctx)
}

// lockHeld is the lock_held refusal for the hosts (the first 20, as the
// H5 check names them).
func lockHeld(held []string) error {
	if len(held) > 20 {
		held = held[:20]
	}
	return refuse("lock_held", "hosts", strings.Join(held, ", "))
}

// dr4BeforeStandby is the sweep before a write that leads to Standby; g
// is the group read Classify chose the write from (the member serving,
// desired N). It returns nil when the member is lock free, and this
// process does not sweep again before Standby. Otherwise it closes the
// transaction, says the floor refusal and returns the finding (lock_held,
// floor_config, or the sweep's own refusal):
//
//   - floor-refused when the journal holds no group write intent;
//   - lock-refused when it does (a write that may have been sent). If g
//     shows the minimum lowered, the roll's own minimum call restores it
//     first; when that call fails the transaction stays open, and resume
//     sweeps and restores again.
//
// A journal failure or an interrupt is returned as itself and leaves the
// transaction open.
func (e *Engine) dr4BeforeStandby(ctx context.Context, g snapshotView) error {
	held, err := e.dr4Sweep(ctx)
	if err != nil && !refusalOrUncertain(err) {
		return err
	}
	if err == nil {
		if len(held) == 0 {
			e.dr4Clear = true
			return nil
		}
		err = lockHeld(held)
	}
	outcome := "floor-refused"
	if e.has("intent", map[string]any{"op": "minimum"}) || e.has("intent", map[string]any{"op": "enter"}) {
		outcome = "lock-refused"
		if n := e.hInt("n"); g.View.Minimum != n {
			if _, perr := e.event("phase", map[string]any{"phase": "restore-minimum"}); perr != nil {
				return perr
			}
			if serr := e.setMinimum(ctx, n); serr != nil {
				return serr
			}
		}
	}
	if _, jerr := e.event("done", map[string]any{"outcome": outcome, "reason": reasonOf(err)}); jerr != nil {
		return jerr
	}
	if ferr := e.s.Finish(); ferr != nil {
		return ferr
	}
	e.say("floor", Text("floor_refused"))
	return err
}

// dr4PreAction is the second sweep, immediately before the action. A
// finding journals lock-refused (its reason, and the hosts when locks
// named the member), says it, and stops lock-refused; the caller returns
// the member unchanged.
func (e *Engine) dr4PreAction(ctx context.Context) error {
	held, err := e.dr4Sweep(ctx)
	if err != nil && !refusalOrUncertain(err) {
		return err
	}
	if err == nil && len(held) == 0 {
		return nil
	}
	row := map[string]any{"hosts": nil}
	if err == nil {
		err = lockHeld(held)
		hosts := make([]any, len(held))
		for i, h := range held {
			hosts[i] = h
		}
		row["hosts"] = hosts
	}
	row["reason"] = reasonOf(err)
	if _, jerr := e.event("lock-refused", row); jerr != nil {
		return jerr
	}
	e.say("ALERT", reasonOf(err))
	return stopped("lock-refused", "floor_refused")
}

// lockRefusal is the refusal a lock-refused transaction closes with:
// lock_held naming the hosts, or floor_refused when the sweep could not
// read (its reason was said when it was journaled).
func (e *Engine) lockRefusal() error {
	row, _ := e.last("lock-refused", nil)
	raw, _ := row["hosts"].([]any)
	if len(raw) == 0 {
		return refuse("floor_refused")
	}
	held := make([]string, len(raw))
	for i, h := range raw {
		held[i] = pyStrOf(h)
	}
	return lockHeld(held)
}
