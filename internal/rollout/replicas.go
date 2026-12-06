// replicas.go is the scheduler's part in a replicated deploy (stateless
// replicas Plan 4, Task 2). A copy of an assigned instance (a set row) is
// one host slot on each of several boxes, so this box's scheduler must not
// move it onto a new build in parallel with the other boxes. The record's
// deploy, observed through NoteReplicaDeploy, decides instead:
//
//   - a build whose release has not begun gets one ordinary attempt: that
//     is how the coordinator's release runs (the activator then refuses the
//     move itself until this copy's turn);
//   - while that release runs, and after it passes, the adoption waits;
//   - the copy holding the permit runs one step, ReplicaSwap, as a settled
//     canary through the ordinary slot, intent and failure book; its
//     outcome is what the swap worker acknowledges (ReplicaOutcome);
//   - once the copy completed its switch or the deploy is done, a copy not
//     yet on the target joins it as an ordinary move: no new release;
//   - a new build waits while another attempt's step is open (R2).
//
// The scheduler only holds while a release is pending or running. The
// coordinator's swap worker drives durable release intent on its fast
// tick (DriveReplicaRelease, #511 final wave item 2): a pending or
// releasing attempt whose driver is gone, and an unconsumed retry, even
// when this copy already serves the target and no swap is due.
//
// The cohort's canary and halt rules do not order these steps: the permit
// does. Restart and config attempts on the serving build go on as before.
// A wake is planned from the same record (replicaWant): the baseline while
// the target is not allowed, never the row's local good build (D4).
package rollout

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// ReplicaActivator is the activator's replica half (activator.Service).
// A manager whose activator lacks it runs no permitted step.
type ReplicaActivator interface {
	SetReplicaDeploy(host string, deploy replicas.Deploy, box string)
	ReplicaSwap(ctx context.Context, at activator.Attempt, deploy replicas.Deploy, box string, newest func(string) uint64) activator.SwapResult
}

// ReplicaAnswer is this box's proven answer to one permit: switched (its
// new workers possibly failed, which halts the deploy), or kept.
type ReplicaAnswer struct {
	Switched      bool
	WorkersFailed bool
	// WebFailed: switched, and the new build then failed here with its
	// processes proven stopped (activator.SwapResult.WebFailed).
	WebFailed bool
}

// replicaOutcome is this box's answer to one permit.
type replicaOutcome struct {
	id     string
	permit uint64
	answer ReplicaAnswer
}

// replicaNoBuildRefusal refuses a copy's wake when its record names no
// build that passed a release for it to run.
// copy SR-4-C45
const replicaNoBuildRefusal = "this copy waits for a release to pass before it starts"

// NoteReplicaDeploy is the record observation the agent's reconcile pass
// fans out (R7): the newest deploy of a set row this box is assigned. It
// keeps the deploy for the scheduler and the planner, hands it to the
// activator as policy, and wakes the host's scheduler. A record that is
// not, or no longer, such a row forgets the host. An older revision of
// the attempt already held is ignored.
func (m *Manager) NoteReplicaDeploy(rec provision.Record) {
	a, d := rec.ReplicaAssignment, rec.ReplicaDeploy
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	keep := err == nil && a != nil && d != nil && d.Incarnation == inc && a.Contains(m.d.Box)
	m.replicaMu.Lock()
	cur, had := m.replicaNotes[rec.Host]
	if keep && had && cur.ID == d.ID && cur.Incarnation == d.Incarnation && cur.Revision > d.Revision {
		m.replicaMu.Unlock()
		return
	}
	if keep {
		if m.replicaNotes == nil {
			m.replicaNotes = map[string]replicas.Deploy{}
		}
		m.replicaNotes[rec.Host] = d.Clone()
		// An answer stands only for the permit it answered.
		if out, ok := m.replicaOutcomes[rec.Host]; ok && (out.id != d.ID || out.permit != d.Swap.Permit || d.Swap.ActiveBox != m.d.Box) {
			delete(m.replicaOutcomes, rec.Host)
		}
	} else {
		delete(m.replicaNotes, rec.Host)
		delete(m.replicaOutcomes, rec.Host)
	}
	m.replicaMu.Unlock()
	if ra, ok := m.d.Act.(ReplicaActivator); ok {
		if keep {
			ra.SetReplicaDeploy(rec.Host, *d, m.d.Box)
		} else {
			ra.SetReplicaDeploy(rec.Host, replicas.Deploy{}, m.d.Box)
		}
	}
	if s := m.schedulerOf(rec.Host); s != nil {
		s.poke()
	}
}

// ReplicaHeld reports whether the manager, or its activator's replica
// half, holds per-host replica state for host that NoteReplicaDeploy would
// change: a noted deploy or a kept outcome here, a replica policy or a kept
// replica fence in the activator. The agent's reconcile judges such a
// host's records on every pass (S3 polling part 4, rule 5), so the
// observation that forgets the host still arrives.
func (m *Manager) ReplicaHeld(host string) bool {
	m.replicaMu.Lock()
	_, noted := m.replicaNotes[host]
	_, answered := m.replicaOutcomes[host]
	m.replicaMu.Unlock()
	if noted || answered {
		return true
	}
	h, ok := m.d.Act.(interface{ ReplicaHeld(string) bool })
	return ok && h.ReplicaHeld(host)
}

// ReplicaOutcome is this box's answer to permit of attempt id on host, once
// its step has one: ok false while it has none, and the permit stays open.
func (m *Manager) ReplicaOutcome(host, id string, permit uint64) (ReplicaAnswer, bool) {
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	out, ok := m.replicaOutcomes[host]
	if !ok || out.id != id || out.permit != permit {
		return ReplicaAnswer{}, false
	}
	return out.answer, true
}

// replicaDecision is the queue's question for host (appQueue.replica),
// asked under the scheduler's lock: step names the build of this box's
// permitted step, hold says the adoption of want waits. Neither: an
// ordinary attempt. replicaMu is a leaf, so this takes no other lock.
func (m *Manager) replicaDecision(host, serving, want string) (step string, hold bool) {
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	d, ok := m.replicaNotes[host]
	if !ok {
		return "", false
	}
	box := m.d.Box
	if d.Swap.ActiveBox == box {
		// This box's step, once per permit; an answered one waits for its
		// ACK to land. A halted permit is stepped too: the activator then
		// only proves what the copy runs (switched or kept) and swaps
		// nothing, so a permit whose answer was lost still resolves.
		out, answered := m.replicaOutcomes[host]
		if d.Phase != "released" || (answered && out.id == d.ID && out.permit == d.Swap.Permit) {
			return "", true
		}
		return d.Target.Version, false
	}
	if want == "" || want == serving {
		return "", false
	}
	switch {
	case d.PermitOutstanding():
		// Another copy's step is open: this copy waits, whatever it wants.
		return "", true
	case want != d.Target.Version, replicas.RetryRequested(&d):
		// Its release has not begun, or an explicit retry asks for a new
		// attempt: one ordinary attempt runs it.
		return "", false
	case d.Phase == "failed" || d.Phase == "unknown":
		// The ordinary attempt meets the durable result and is held (F10).
		return "", false
	case d.TargetAllowed(box):
		// Switched already, or the deploy is done: join the target.
		return "", false
	}
	// The release is pending or running, or passed and this copy waits for
	// its permit.
	return "", true
}

// replicaStep runs host's permitted step, a, through the activator, and
// keeps its answer for the swap worker.
func (m *Manager) replicaStep(ctx context.Context, a activator.Attempt, newest func(string) uint64) activator.SwapResult {
	ra, ok := m.d.Act.(ReplicaActivator)
	m.replicaMu.Lock()
	d, noted := m.replicaNotes[a.Host]
	m.replicaMu.Unlock()
	if !ok || !noted || d.Swap.ActiveBox != m.d.Box {
		return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "this box holds no permit for the instance"}
	}
	res := ra.ReplicaSwap(ctx, a, d, m.d.Box, newest)
	if !res.Proven {
		// Refused, abandoned, or a switch or a failure whose stop is not
		// proven: no answer yet, and the permit stays open.
		return res
	}
	// SwapDone with proof: switched, its workers possibly failed. SwapFailed
	// with proof (the failed successor proven stopped) or a proof-only step
	// (SwapAbandoned, ran nothing): kept.
	// A proven WebFailed: switched, its new generation then failed and is
	// proven stopped (SwapAbandoned, nothing serving to record).
	answer := ReplicaAnswer{Switched: res.Outcome == activator.SwapDone || res.WebFailed, WebFailed: res.WebFailed}
	answer.WorkersFailed = answer.Switched && res.WorkersFailed
	m.replicaMu.Lock()
	if cur, ok := m.replicaNotes[a.Host]; ok && cur.ID == d.ID && cur.Swap.Permit == d.Swap.Permit {
		if m.replicaOutcomes == nil {
			m.replicaOutcomes = map[string]replicaOutcome{}
		}
		m.replicaOutcomes[a.Host] = replicaOutcome{id: d.ID, permit: d.Swap.Permit, answer: answer}
	}
	m.replicaMu.Unlock()
	return res
}

// proofOnlyAttempt is a sleeping copy's replica step (dispatch.ProofOnly)
// without resolve: no artifact read, no manifest read, no hash. StagedPath
// is set only when the target's staged file is present (a stat), which is
// the activator's "staged here" evidence for a restarted permit holder
// (ReplicaSwap); Digest stays empty, so nothing can be run on it.
func (m *Manager) proofOnlyAttempt(d dispatch, rt registry.Route) activator.Attempt {
	a := activator.Attempt{Host: d.ID.Host, Cause: d.ID.Cause, Build: d.ID.Build, SchedRev: d.SchedRev, Canary: d.Canary, Mode: activator.ModeOverlap, ProofOnly: true}
	path := release.VersionPath(m.d.OptDir, release.RouteAccount(rt), d.ID.Build, rt.App)
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		a.StagedPath = path
	}
	return a
}

// replicaWant is the build a wake of rt, a set row with a noted deploy for
// its lifetime, may boot on this box (replicas.Deploy.Want). ok false: no
// such row or note; the exec gate still asks the record.
func (m *Manager) replicaWant(rt registry.Route) (replicas.Build, bool) {
	if rt.FleetBoxes == "" {
		return replicas.Build{}, false
	}
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	d, ok := m.replicaNotes[rt.Host]
	if !ok || d.Incarnation != rt.ReplicaIncarnation {
		return replicas.Build{}, false
	}
	return d.Want(m.d.Box), true
}

// ReplicaReleaser is the activator's release-only drive of a set row
// (activator.Service.ReplicaRelease, ReplicaReleaseBusy).
type ReplicaReleaser interface {
	ReplicaReleaseBusy(host string) bool
	ReplicaRelease(ctx context.Context, at activator.Attempt) error
}

// DriveReplicaRelease is the coordinator's tick duty for rec's durable
// release intent (#511 final wave, item 2): it runs the release of the
// record's target through the activator, with no process swap, whether or
// not this copy serves that build. The swap worker calls it, on the
// existing fast tick, only on the record's coordinator box and only for a
// pending or releasing attempt or an unconsumed explicit retry; a release
// already in flight here costs nothing. Its result is on the record; the
// error is for the log.
func (m *Manager) DriveReplicaRelease(ctx context.Context, rec provision.Record) error {
	ra, ok := m.d.Act.(ReplicaReleaser)
	d := rec.ReplicaDeploy
	if !ok || d == nil || d.Target.Version == "" {
		return nil
	}
	if ra.ReplicaReleaseBusy(rec.Host) {
		return nil
	}
	if !m.enter(true) {
		return nil
	}
	defer m.leave()
	rt, err := m.d.Routes.Get(rec.Host)
	if err != nil {
		return err
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		return err
	}
	if rt == nil || !Managed(*rt) || rt.FleetBoxes == "" || rt.ReplicaIncarnation != inc || d.Incarnation != inc || release.RouteAccount(*rt) != rec.Account || rt.App != rec.App {
		return nil
	}
	a, err := m.resolve(ctx, dispatch{ID: Identity{Host: rec.Host, Cause: activator.CauseRelease, Build: d.Target.Version}}, *rt)
	if err != nil {
		return err
	}
	err = ra.ReplicaRelease(ctx, a)
	if err != nil {
		m.d.Logf("rollout: %s: the coordinator's release of %s for attempt %s: %v", rec.Host, d.Target.Version, d.ID, err)
	}
	return err
}
