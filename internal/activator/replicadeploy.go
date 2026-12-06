// replicadeploy.go is the box side of a replicated deploy (stateless
// replicas Plan 4, Task 2): which build a copy of an assigned instance (a
// set row, rt.FleetBoxes != "") may start, and the permitted overlap step
// whose proven outcome is the only thing a box acknowledges.
//
// The launch rule is replicas.(*Deploy).Allows, always asked of the record:
//
//   - statelessFinalRecord, the final exec gate, asks it of the record it
//     reads fresh at every stateless exec: a planned or cold wake, its
//     fallback, a hold's pinned wake, an overlap successor and a restart all
//     end there, so no set row's generation starts without it.
//   - prepareStateless takes a set row's baseline from the record's deploy,
//     never from the box's local good build (ruling D4), and never begins a
//     release for a build the pointer does not name.
//   - Swap refuses a hold early, and refuses a target the observed policy
//     (SetReplicaDeploy) does not allow, so a waiting copy raises no parent
//     and spawns nothing. The policy is an observation, never a grant: the
//     exec gate decides.
//
// ReplicaSwap is the permitted step. Its order of proof, which the ACK
// waits on (the host's swap worker sends it only for a Proven result):
//
//  1. the permit is this box's, unresolved and not halted, for this build;
//  2. the release is an overlap: a hold is refused before anything runs;
//  3. the tenant start gates (W6 TenantStartsClosed, the §25 retained start
//     fence) admit a start: a refused start answers nothing;
//  4. the successor passes GET / and the normal settle window (Canary);
//  5. it is switched in, the workers are handed over and the retiring
//     generation's stop is proven: replicaSwitchProof. Workers that
//     failed still answer switched, marked workers failed, which halts
//     the deploy.
//
// A step that ends anywhere short of 5 leaves the permit open. Asking
// again after the box already switched (a lost reply, an agent restart)
// re-proves 4 and 5 on the running generation and never swaps twice.
package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// replicaRefusal is a set row's launch refusal. It is ErrFenced to the
// classifiers (verdictOf, classifyStep), so nothing of the build ran and
// nothing is recorded as the build's failure.
type replicaRefusal struct{ msg string }

func (e replicaRefusal) Error() string        { return e.msg }
func (e replicaRefusal) Is(target error) bool { return target == ErrFenced }

var (
	// errReplicaTurn: the record does not allow this copy the build yet.
	// copy SR-4-C43
	errReplicaTurn error = replicaRefusal{"this copy keeps its current build until its turn to switch"}
	// errReplicaHold: copies switch builds only by overlap.
	// copy SR-4-C44
	errReplicaHold error = replicaRefusal{"copies above 1 switch builds one box at a time while the old build keeps serving, so this release's hold was refused. the current build keeps serving"}
)

// replicaPolicy is the newest deploy the swap worker observed for a set
// row, and this box's label.
type replicaPolicy struct {
	deploy replicas.Deploy
	box    string
}

// SetReplicaDeploy records the deploy observed on host's record for box,
// this box: an observed policy update that lets Swap refuse early. It is
// not a grant and substitutes for no launch gate. An empty deploy forgets
// the host. An older revision of the same attempt never replaces a newer.
func (a *Service) SetReplicaDeploy(host string, deploy replicas.Deploy, box string) {
	a.mu.Lock()
	// An older revision of the attempt held is ignored first: it neither
	// replaces the newer nor lifts a fence (round 2).
	if cur, ok := a.replicaPolicies[host]; ok && deploy.ID != "" && box != "" && cur.deploy.ID == deploy.ID && cur.deploy.Incarnation == deploy.Incarnation && cur.deploy.Revision > deploy.Revision {
		a.mu.Unlock()
		return
	}
	// A kept answer's fence stays until its ACK commits or its permit
	// changes (#511 drill 1 round 1, Astra A1): lifted once the record no
	// longer holds that permit open for this box.
	var keptGen uint64
	keptOwner := a.fenceOwners[host]
	if strings.HasPrefix(keptOwner, replicaKeptFencePrefix) && (deploy.Swap.ActiveBox != box || !replicaKeptFor(keptOwner, deploy.ID, deploy.Swap.Permit)) {
		keptGen = a.fences[host]
	}
	defer func() {
		a.mu.Unlock()
		if keptGen != 0 {
			a.LiftFenceAs(host, keptGen, keptOwner)
		}
	}()
	if deploy.ID == "" || box == "" {
		delete(a.replicaPolicies, host)
		return
	}
	if a.replicaPolicies == nil {
		a.replicaPolicies = make(map[string]replicaPolicy)
	}
	a.replicaPolicies[host] = replicaPolicy{deploy: deploy.Clone(), box: box}
	a.bindInstallTargetLocked(host, deploy.Incarnation, deploy.Target.Version)
}

// ReplicaHeld reports whether the service holds replica state for host
// that SetReplicaDeploy with an empty deploy would change: an observed
// replica policy, or a kept answer's fence (replicaKeptFencePrefix).
func (a *Service) ReplicaHeld(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, policy := a.replicaPolicies[host]
	return policy || strings.HasPrefix(a.fenceOwners[host], replicaKeptFencePrefix)
}

// replicaPolicyAllows is Allows over the observed policy for rt's lifetime
// and the build with canonical digest, on this box.
func (a *Service) replicaPolicyAllows(rt registry.Route, digest string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.replicaPolicies[rt.Host]
	return ok && p.box != "" && p.box == a.Fleet.Label && p.deploy.Allows(p.box, rt.ReplicaIncarnation, digest)
}

// replicaSwapRefusal refuses, before anything runs, an attempt a set row
// can never take: a stateful build, or anything but an overlap (a hold
// demand, an app hold policy, a foreign layout that would run as a hold).
func (a *Service) replicaSwapRefusal(at Attempt, stateless bool) error {
	if !stateless {
		return ErrFenced
	}
	if at.Mode != ModeOverlap || at.Demand == release.DemandHold || a.foreignRow(at.Host) {
		return errReplicaHold
	}
	return nil
}

// replicaStepKey names one permit: an attempt and the revision that granted
// its permit to this box.
type replicaStepKey struct {
	id     string
	permit uint64
}

// ReplicaSwap runs this box's permitted step of deploy: the overlap swap of
// at onto the deploy's target, under the existing overlap (never stop then
// start). Only a result with Proven set may be acknowledged; see the file
// comment for what it proves and in which order. box is this box's label.
//
// The answers, each only with Proven:
//   - SwapDone: switched. The target is current, healthy through its
//     settle window, its workers started and alive, and every older
//     generation and worker proven stopped (replicaSwitchProof), with
//     WorkersFailed set when its workers failed (the deploy halts).
//   - SwapFailed: kept. The successor failed and its stop is proven: the
//     incumbent is current and nothing else is left (replicaKeptProven).
//   - SwapAbandoned: kept, by a proof-only step that ran nothing (below).
//
// Two kinds of step swap nothing and so skip the start gates, because
// nothing starts: a copy that already switched (a lost reply, an agent
// restart) re-proves the switch; a halted permit, or one whose successor
// already failed here, proves what the copy kept. Neither ever swaps.
func (a *Service) ReplicaSwap(ctx context.Context, at Attempt, deploy replicas.Deploy, box string, newest func(string) uint64) SwapResult {
	a.SetReplicaDeploy(at.Host, deploy, box)
	key := replicaStepKey{deploy.ID, deploy.Swap.Permit}
	// 1. The permit: this box's, still unresolved, for this build.
	if box == "" || box != a.Fleet.Label || deploy.Phase != "released" || deploy.Swap.ActiveBox != box || at.Build != deploy.Target.Version {
		return abandon(errReplicaTurn)
	}
	// A copy that woke at copies 1 takes its row's assignment first.
	a.adoptReplicaRow(at.Host)
	a.mu.Lock()
	e := a.entries[at.Host]
	var route registry.Route
	if e != nil {
		route = e.route
	}
	failedHere := a.replicaFailed[at.Host] == key
	sw, switched := a.replicaSwitched[at.Host]
	switched = switched && sw.key == key
	if e != nil && e.state == actAwake {
		// A live generation: the restarted holder's clock starts again
		// if the copy is ever left with none (replicaRestartedFailure).
		delete(a.replicaNoGen, at.Host)
	}
	a.mu.Unlock()
	if switched {
		// This copy switched under this permit. A switched generation that
		// failed since (exited, gone, unhealthy past its bound) answers
		// switched with the build failed, once its stop is proven.
		if res, decided := a.replicaSwitchFailure(ctx, at.Host, sw); decided {
			return res
		}
	} else if e == nil && !failedHere {
		// No in-memory evidence (an agent restart cleared it) and no
		// generation at all: the evidence is rebuilt from the record and
		// this box's state, past a bound (#511 micro-fix, P1b).
		if res, decided := a.replicaRestartedFailure(ctx, at, deploy, key); decided {
			return res
		}
	}
	if e == nil || at.ProofOnly {
		// A proof-only step (a sleeping copy's: nothing staged or hashed
		// for it) never goes past the proofs above; a copy that woke since
		// gets a full step, with its build verified, on a later pass.
		return abandon(errSwapNotAwake)
	}
	if route.FleetBoxes == "" {
		return abandon(ErrFenced)
	}
	// Proof only: the copy already switched.
	if cur, ok := a.Current(at.Host); ok && cur.Build == at.Build && cur.Digest == at.Digest {
		if !switched {
			// First seen after an agent restart, or a cold wake the permit
			// allowed: its failure bound counts from now.
			a.noteReplicaSwitch(at.Host, key, route)
		}
		return a.replicaSettle(ctx, at.Host, cur)
	}
	// Proof only: the step may not, or need not, swap again.
	if deploy.Swap.Halted || failedHere {
		res := abandon(errReplicaTurn)
		res.Proven = a.replicaKeptProven(at.Host, at.Build)
		if res.Proven {
			res.Reason = "this copy kept its current build"
		}
		return res
	}
	// 2. Overlap only.
	if at.Mode != ModeOverlap || at.Demand == release.DemandHold || a.foreignRow(at.Host) {
		return abandon(errReplicaHold)
	}
	// 3. The start gates.
	if err := a.tenantStartRefusal(route); err != nil {
		return abandon(err)
	}
	// 4 and 5: the overlap, as a canary (the settle window), then the proof.
	at.Canary = true
	res := a.Swap(ctx, at, newest)
	switch res.Outcome {
	case SwapDone:
		a.noteReplicaSwitch(at.Host, key, route)
		// The workers were only registered at the switch: a later step
		// judges them (replicaSwitchProof), unless one has already failed.
		res.Proven, res.WorkersFailed = a.replicaSwitchProof(at.Host, res.Gen)
		if !res.Proven && res.Reason == "" {
			res.Reason = "the switch is not yet proven; the step stays open"
		}
	case SwapFailed:
		// The successor's own stop must be proven before the copy answers
		// kept: an unproven one stays in the operation set, and the sweep
		// proves it. The step is not run again for this permit.
		a.mu.Lock()
		if a.replicaFailed == nil {
			a.replicaFailed = make(map[string]replicaStepKey)
		}
		a.replicaFailed[at.Host] = key
		a.mu.Unlock()
		res.Proven = a.replicaKeptProven(at.Host, at.Build)
	}
	return res
}

// replicaSettle re-proves a step whose switch already happened: g, host's
// current generation, answers GET / and stays up through the settle
// window, and nothing older is left. Anything short of that abandons, and
// the permit stays open.
func (a *Service) replicaSettle(ctx context.Context, host string, g Gen) SwapResult {
	a.mu.Lock()
	e := a.entries[host]
	if e == nil || e.state != actAwake || e.gen.N != g.N || e.proc == nil {
		a.mu.Unlock()
		return abandon(errSwapNotAwake)
	}
	rt, proc := e.route, e.proc
	a.mu.Unlock()
	if err := a.genHealthy(ctx, rt, g); err != nil {
		return abandon(fmt.Errorf("health: %w", err))
	}
	if observeSettle(ctx, proc, swapSettle) != settleOK {
		return abandon(errSwapStopped)
	}
	res := SwapResult{Outcome: SwapDone, Gen: g}
	res.Proven, res.WorkersFailed = a.replicaSwitchProof(host, g)
	if !res.Proven {
		res.Reason = "the switch is not yet proven; the step stays open"
	}
	return res
}

// replicaSwitchProof is a switch's last proof. proven needs g to be host's
// current, live, awake generation, no other generation left in the
// operation set (a retiring one whose stop was not proven stays there until
// the sweep proves it), and no worker of another generation, stray
// included. The new generation's workers then decide:
//   - any worker that crashed or restarted (restarts > 0, a crash loop, or
//     an exit after it started): switched, workers failed, at once;
//   - any worker start in flight, or a worker not started yet (a gate's
//     refusal, startFailed with restarts == 0, is not yet a failure):
//     not proven, no answer, until residentPoll + workerStartBound have
//     passed since its registration; then it never started, and the
//     answer is switched, workers failed;
//   - every worker started and alive: switched, clean.
//
// The wait is bounded by workerStartBound, so a worker never leaves a
// permit open for long: a worker failure is still an answer, whose ack
// resolves the permit and halts the deploy. Nothing here restarts a
// worker to try for a clean proof.
func (a *Service) replicaSwitchProof(host string, g Gen) (proven, workersFailed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	if e == nil || e.state != actAwake || e.gen.N != g.N || e.proc == nil || e.proc.Exited() {
		return false, false
	}
	if len(e.ops.members) != 0 || len(e.strayRootfsWorkers) != 0 {
		return false, false
	}
	if e.workersUnregistered == g.N {
		// Its declared workers could not be registered (an unreadable or
		// invalid declaration): unknown workers are not healthy workers
		// (#511 final wave, item 4). Not an empty declaration.
		return true, true
	}
	now, open := a.now(), false
	for _, wk := range e.rootfsWorkers {
		switch {
		case wk.gen != g.N:
			return false, false
		case wk.restarts != 0 || wk.crashLoop || (wk.proc != nil && wk.proc.Exited()):
			workersFailed = true
		case wk.starting:
			open = true
		case wk.proc == nil && now.Before(wk.registered.Add(residentPoll+workerStartBound)):
			open = true
		case wk.proc == nil:
			workersFailed = true // never started within its bound
		}
	}
	if workersFailed {
		return true, true
	}
	return !open, false
}

// replicaKeptProven is a "kept" answer's proof: host's current generation
// is awake, live and not of build target, and nothing else is left in the
// operation set, so no process of the target outlives the answer.
func (a *Service) replicaKeptProven(host, target string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	return e != nil && e.state == actAwake && e.proc != nil && !e.proc.Exited() && e.gen.Build != target && len(e.ops.members) == 0
}

// replicaWebFailBound is how long a switched generation may stay unhealthy
// before its step answers switched with the build failed: the same bound
// the step gives its workers (replicaSwitchProof).
var replicaWebFailBound = residentPoll + workerStartBound

// replicaSwitch is one permit's switch on this box (Service.replicaSwitched).
type replicaSwitch struct {
	key replicaStepKey
	at  time.Time
	// resident: the row is always on, so a switched copy that is not awake
	// did not hibernate: its generation exited or did not come back.
	resident bool
}

// noteReplicaSwitch records that host switched under key, unless it
// already did.
func (a *Service) noteReplicaSwitch(host string, key replicaStepKey, rt registry.Route) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur, ok := a.replicaSwitched[host]; ok && cur.key == key {
		return
	}
	if a.replicaSwitched == nil {
		a.replicaSwitched = make(map[string]replicaSwitch)
	}
	a.replicaSwitched[host] = replicaSwitch{key: key, at: a.now(), resident: rt.Resident()}
}

// replicaSwitchFailure decides, for a copy that switched under sw's permit
// before its ACK, whether its new generation has failed (#511 final wave,
// item 3; Astra I3): the web process exited, the copy is no longer awake
// (its cold recovery failed or it is still being recycled; only for an
// always-on row, which never hibernates), or it has been unhealthy past
// replicaWebFailBound since the switch. A failed one is stopped with
// proof (FenceAndStopAs, the fence lifted again after), and the answer is
// switched with the build failed: Proven and WebFailed. The ACK resolves
// the permit and halts the deploy, as a worker failure does; the copy is
// down until a retry, a fix build or a rollback. An unproven stop answers
// nothing, and the permit stays open until a later step proves it.
// decided is false when the generation has not failed: the step goes on.
func (a *Service) replicaSwitchFailure(ctx context.Context, host string, sw replicaSwitch) (SwapResult, bool) {
	a.mu.Lock()
	e := a.entries[host]
	// Snapshotted under a.mu: e.state moves with stop transitions.
	awake := e != nil && e.state == actAwake
	failed := false
	switch {
	case !awake:
		failed = sw.resident
	case e.proc == nil || e.proc.Exited():
		failed = true
	}
	var (
		rt  registry.Route
		gen Gen
	)
	if e != nil {
		rt, gen = e.route, e.gen
	}
	past := !a.now().Before(sw.at.Add(replicaWebFailBound))
	a.mu.Unlock()
	if !failed {
		if !past || !awake {
			return SwapResult{}, false
		}
		if err := a.genHealthy(ctx, rt, gen); err == nil {
			return SwapResult{}, false
		}
	}
	owner := fmt.Sprintf("replica-switch:%s:%d", sw.key.id, sw.key.permit)
	sctx, cancel := context.WithTimeout(ctx, replicaWebFailBound)
	_, err := a.FenceAndStopAs(sctx, host, sw.key.permit, owner)
	cancel()
	// The fence only proves the stop; the copy may come back afterwards.
	a.LiftFenceAs(host, sw.key.permit, owner)
	if err != nil {
		res := abandon(err)
		res.Reason = "the new build failed on this copy after it switched; its stop is not proven yet, so the step stays open"
		return res, true
	}
	return SwapResult{Outcome: SwapAbandoned, Proven: true, WebFailed: true, Reason: "the new build failed on this copy after it switched; its processes are proven stopped"}, true
}

// replicaRestartBound is how long an always-on permit holder may be left
// with no generation at all, after its agent restarted, before its step
// answers switched with the build failed: the bound the step gives a
// switched copy's web and workers (replicaWebFailBound).
var replicaRestartBound = residentPoll + workerStartBound

// replicaRestartedFailure resolves a permit whose in-memory switch
// evidence is gone (an agent restart before the ACK) and whose copy cannot
// come back (#511 micro-fix, P1b; Astra I3). The evidence is rebuilt from
// the record and this box's state alone:
//   - the record's ActiveBox is this box (ReplicaSwap's step 1) and key is
//     the permit of this deploy revision;
//   - the row is always on, a copy of this deploy's lifetime;
//   - the target is staged here (a stat of at.StagedPath; nothing is read
//     or hashed);
//   - there is no generation at all (no entry: nothing awake, waking or
//     stopping), so termination is trivially proven.
//
// The bound counts from the first step that finds it so, and holds while
// the copy's cold wakes keep failing; any awake generation resets it
// (ReplicaSwap). A copy waiting for its configuration or for its build's
// install keeps the step open past it, each up to its own bound (below).
// Past it, the answer is switched, failed, once the stop is
// proven (below): the ACK resolves the permit and halts the
// deploy, and a retry, a fix build or a rollback can begin. decided is
// false when the evidence does not hold: the step goes on.
func (a *Service) replicaRestartedFailure(ctx context.Context, at Attempt, deploy replicas.Deploy, key replicaStepKey) (SwapResult, bool) {
	if a.Routes == nil || key.id == "" || key.permit == 0 || key.permit > deploy.Revision || at.StagedPath == "" {
		return SwapResult{}, false
	}
	rt, err := a.Routes.Get(at.Host)
	if err != nil || rt == nil || !rt.Resident() || rt.FleetBoxes == "" || rt.ReplicaIncarnation != deploy.Incarnation {
		return SwapResult{}, false
	}
	if fi, err := os.Stat(at.StagedPath); err != nil || !fi.Mode().IsRegular() {
		return SwapResult{}, false
	}
	a.mu.Lock()
	for _, why := range []string{keptSecrets, keptConfig, keptInstall} {
		if a.fences[at.Host] == key.permit && a.fenceOwners[at.Host] == replicaKeptOwner(why, key.id, key.permit) {
			// Already answered kept for this permit, its fence held since.
			a.mu.Unlock()
			return replicaKeptAnswer(why), true
		}
	}
	if a.entries[at.Host] != nil {
		a.mu.Unlock()
		return SwapResult{}, false
	}
	since, ok := a.replicaNoGen[at.Host]
	if !ok || since.key != key {
		if a.replicaNoGen == nil {
			a.replicaNoGen = make(map[string]replicaSwitch)
		}
		since = replicaSwitch{key: key, at: a.now(), resident: true}
		a.replicaNoGen[at.Host] = since
	}
	past := !a.now().Before(since.at.Add(replicaRestartBound))
	// A copy waiting for its configuration (round 2, Fable (a) and Astra
	// M8) keeps its step open up to releaseConfigBound from its first
	// such refusal, never switched-failed; past it, it answers kept
	// (below) with the configuration's reason.
	var configSince time.Time
	if st := a.residents[at.Host]; st != nil {
		configSince = st.configSince
	}
	// The install wait, for this row lifetime and target (installKeyLocked:
	// SetReplicaDeploy above observed this deploy).
	installSince := a.installWaitLocked(*rt)
	if !configSince.IsZero() && a.now().Before(configSince.Add(releaseConfigBound)) {
		a.mu.Unlock()
		res := abandon(errSwapNotAwake)
		res.Reason = "this copy holds the permit and waits for its configuration; the step stays open"
		return res, true
	}
	// A copy whose wakes are refused because no build is installed on its
	// box yet (#1061: a join onto a fresh box, root's install not stamped)
	// keeps its step open likewise, up to releaseInstallBound from its
	// first such refusal; past it, it answers kept with the install's
	// reason, so the ACK halts the join without blaming the build. While
	// the wait is set it is never answered switched-failed (fix round 2):
	// only a started generation, its crash, or a new row lifetime or
	// target clears it.
	if !installSince.IsZero() && a.now().Before(installSince.Add(releaseInstallBound)) {
		a.mu.Unlock()
		res := abandon(errSwapNotAwake)
		res.Reason = "this copy holds the permit and waits for its build to be installed; the step stays open"
		return res, true
	}
	a.mu.Unlock()
	if !past {
		res := abandon(errSwapNotAwake)
		res.Reason = "this copy holds the permit with nothing running; the step waits for its bound before it answers"
		return res, true
	}
	// The stop proof, under a fence so no wake starts meanwhile: a stop
	// FenceAndStopAs proves, or no generation, no release command and no
	// stop left unproven (StopUncertain), which is all a restarted agent
	// with no stop history can show, and all there is when nothing runs.
	// A copy whose wakes were refused for the instance's shared secrets
	// answers kept (below), and its fence is kept with it: owned by its
	// permit, held until its ACK commits or the permit changes
	// (SetReplicaDeploy), so the target cannot start between the answer
	// and the ACK (#511 drill 1 round 1, Astra A1).
	a.mu.Lock()
	st := a.residents[at.Host]
	installing := !a.installWaitLocked(*rt).IsZero()
	why := ""
	switch {
	case st != nil && !st.secretsSince.IsZero():
		why = keptSecrets
	case st != nil && !st.configSince.IsZero():
		why = keptConfig
	case installing:
		why = keptInstall
	}
	a.mu.Unlock()
	owner := fmt.Sprintf("replica-restart:%s:%d", key.id, key.permit)
	if why != "" {
		owner = replicaKeptOwner(why, key.id, key.permit)
	}
	sctx, cancel := context.WithTimeout(ctx, replicaWebFailBound)
	_, err = a.FenceAndStopAs(sctx, at.Host, key.permit, owner)
	cancel()
	a.mu.Lock()
	releasing := a.releaseOps[at.Host] != nil
	a.mu.Unlock()
	proven := err == nil || errors.Is(err, ErrStopUnproven) && !releasing && !a.StopUncertain(at.Host)
	if !proven || why == "" {
		a.LiftFenceAs(at.Host, key.permit, owner)
	}
	if !proven {
		res := abandon(err)
		res.Reason = "this copy holds the permit with nothing running; its stop is not proven yet, so the step stays open"
		return res, true
	}
	if why != "" {
		// Its wakes were refused for the instance's shared secrets (a
		// joining copy whose escrow is not complete; #511 drill 1, R21),
		// or for its configuration past releaseConfigBound (round 2), or
		// for its build's install past releaseInstallBound (#1061): the
		// target never started here. The answer is kept, not switched, so
		// the ACK resolves the permit and halts the deploy, and this copy
		// is not left allowed a build it cannot start.
		return replicaKeptAnswer(why), true
	}
	return SwapResult{Outcome: SwapAbandoned, Proven: true, WebFailed: true, Reason: "the new build failed on this copy after it switched and did not come back; nothing of it runs"}, true
}

// replicaKeptFencePrefix owns the fence of a kept answer (replicaKeptOwner).
const replicaKeptFencePrefix = "replica-kept:"

// Why a permitted step answered kept: the shared secrets, the
// configuration (round 2), or the build's install (#1061).
const (
	keptSecrets = "secrets"
	keptConfig  = "config"
	keptInstall = "install"
)

// releaseInstallBound is how long a joining copy's permitted step waits,
// from its first wake refused because no build is installed on its box
// yet, before it answers kept (#1061): an image download onto a fresh box
// plus the agent's stage-request retries. Past it the join halts and the
// existing copies keep serving; it is never answered switched.
var releaseInstallBound = 10 * time.Minute

// replicaKeptOwner is the owner of the kept answer's fence, for why, for
// permit of attempt id.
func replicaKeptOwner(why, id string, permit uint64) string {
	return fmt.Sprintf("%s%s:%s:%d", replicaKeptFencePrefix, why, id, permit)
}

// replicaKeptFor reports whether owner is a kept fence of permit of id.
func replicaKeptFor(owner, id string, permit uint64) bool {
	return owner == replicaKeptOwner(keptSecrets, id, permit) || owner == replicaKeptOwner(keptConfig, id, permit) ||
		owner == replicaKeptOwner(keptInstall, id, permit)
}

// replicaKeptAnswer is a permitted step's proven kept answer, for why.
func replicaKeptAnswer(why string) SwapResult {
	reason := replicaSecretsRefusal
	switch why {
	case keptConfig:
		reason = replicaConfigRefusal
	case keptInstall:
		reason = replicaInstallRefusal
	}
	return SwapResult{Outcome: SwapAbandoned, Proven: true, Reason: reason}
}

// replicaConfigRefusal is the kept answer of a copy that never started
// because its configuration was not written on its box within
// releaseConfigBound (round 2). copy SR-4-C92
const replicaConfigRefusal = "the new copy's configuration was not written on its box in time, so it did not start. existing copies keep serving"

// replicaInstallRefusal is the kept answer of a copy that never started
// because no build was installed for it on its box within
// releaseInstallBound (#1061). copy SR-6-C01
const replicaInstallRefusal = "the new copy's build was not installed on its box within 10 minutes, so it did not start. existing copies keep serving"

// replicaSecretsRefusal is the answer of a copy that never started for
// want of the instance's shared secrets: its permitted step's, which halts
// the deploy, and, past replicaRestartBound, its wakes' (secretsRefusal).
// copy SR-4-C83
const replicaSecretsRefusal = "the new copy could not get the instance's shared secrets, so it did not start. existing copies keep serving"

// secretsRefused is a wake refused for the instance's shared secrets past
// replicaRestartBound since the first such refusal (#511 drill 1, R21b):
// a copy that joined with no permit (a deploy already done) says plainly
// that it cannot start, and asks again only every configRefusedRetryAfter.
// It wraps the refusal it replaces, so it is the same refusal to every
// classifier.
type secretsRefused struct{ err error }

func (e *secretsRefused) Error() string { return replicaSecretsRefusal }
func (e *secretsRefused) Unwrap() error { return e.err }

// secretsRefusal is err, a stateless wake's refusal, said as
// replicaSecretsRefusal once host's wakes have been refused for the shared
// secrets for replicaRestartBound.
func (a *Service) secretsRefusal(host string, err error) error {
	if !errors.Is(err, errStatelessSecretsWaiting) {
		return err
	}
	a.mu.Lock()
	var since time.Time
	if st := a.residents[host]; st != nil {
		since = st.secretsSince
	}
	expired := !since.IsZero() && !a.now().Before(since.Add(replicaRestartBound))
	a.mu.Unlock()
	if !expired {
		return err
	}
	return &secretsRefused{err: err}
}
