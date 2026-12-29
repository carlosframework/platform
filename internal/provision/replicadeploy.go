package provision

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// SetRecordReplicaRelease persists one-copy release evidence through the judged
// record CAS. Every retry checks the lifetime, current term and pinned build.
func SetRecordReplicaRelease(ctx context.Context, s release.Store, id replicas.Identity, expectedRevision uint64, next replicas.Deploy, proof ...SoleFleetBox) (*Record, error) {
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.SetRecordReplicaRelease", func(ctx context.Context) error {
		ctx = context.WithValue(ctx, replicaWriteKey{}, "replica_deploy")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			// A store conflict reruns this closure with the original request.
			next := next
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			// The writer owns the swap, LastGood, Previous and a consumed
			// retry; a release change carries none of them except a begin's
			// RetryOf. A Previous the box copied from the record is ignored.
			if next.Incarnation != id.Incarnation || next.ID == "" || next.Term == "" || next.Target.Version == "" || next.Target.Digest == "" || !swapEmpty(next.Swap) || next.LastGood != (replicas.Build{}) || next.RetryRequest != "" || (next.RetryOf != "" && next.Phase != "pending") {
				return replicas.ErrInvalid
			}
			if len(proof) != 0 && (len(proof) != 1 || rec.Coordinator == nil || !proof[0].matches(rec, rec.Coordinator.Box)) {
				return replicas.ErrFenced
			}
			old := rec.ReplicaDeploy
			// A committed success is evidence even when its reply was lost. Do not
			// advance either revision or record sequence on this exact replay.
			if old != nil && replicas.ReleasePassed(old.Phase) && next.Phase == "released" && old.ID == next.ID && old.Incarnation == next.Incarnation && old.Term == next.Term && old.Target == next.Target {
				return errRecordUnchanged
			}
			c := rec.Coordinator
			if c == nil || c.Term != next.Term || !time.Now().Before(c.ExpiresAt) || (rec.ReplicaAssignment != nil && ReplicaCoordinatorBox(rec, time.Now()) != c.Box) || (rec.ReplicaAssignment == nil && ((rec.FleetBox != "" && rec.FleetBox != c.Box) || (rec.FleetBox == "" && len(rec.Region) >= 6 && rec.Region[:6] == "fleet/" && len(proof) == 0))) {
				return replicas.ErrFenced
			}
			revision := uint64(0)
			if old != nil {
				revision = old.Revision
			}
			// An identical begin can be replayed after a lost reply, including
			// with the pre-commit revision carried by that attempt.
			if old != nil && old.Phase == "pending" && next.Phase == "pending" && old.ID == next.ID && old.Term == next.Term && old.Incarnation == next.Incarnation && old.Target == next.Target {
				return errRecordUnchanged
			}
			if revision != expectedRevision || revision == math.MaxUint64 {
				return replicas.ErrFenced
			}
			if old == nil || old.ID != next.ID {
				// R9 and R2: the durable attempt wins, and a new ID never
				// replaces an unresolved permit. Old boxes are bound here too.
				if next.Phase != "pending" {
					return replicas.ErrInvalid
				}
				if rec.HA {
					// Every build of an HA instance runs under its lease,
					// its release command included (#2202). A box that asks
					// for one beside it has a row from before the record.
					return replicas.ErrFenced
				}
				if err := replicas.NewAttemptAllowed(old, next); err != nil {
					return err
				}
				next.LastGood = replicas.CarryLastGood(old, id.Incarnation)
				// The attempt's baseline (Deploy.Baseline), per box: copies
				// not yet allowed its target keep running the build each was
				// authorised to run under the attempt it replaces, after its
				// release passes and LastGood moves to the target. A box a
				// halted swap switched keeps that target; every other box
				// keeps that attempt's baseline, never a target it was not
				// permitted. The writer owns it.
				next.Previous, next.Baselines = replicas.CarryBaselines(old, id.Incarnation, rec.ReplicaAssignment != nil)
				// Explicit (#511 micro-fix, P1a): an empty baseline is kept
				// as "may run nothing until permitted", never read as
				// LastGood. A legacy record is normalised here.
				next.BaselineSet = true
				if next.RetryOf != "" {
					// The consuming attempt keeps the request that asked for it.
					next.RetryRequest = old.RetryRequest
				}
			} else {
				if old.Incarnation != next.Incarnation || old.Target != next.Target {
					return replicas.ErrFenced
				}
				// Previous and Baselines are the writer's, set at begin; a
				// box's copy of them is ignored.
				next.Previous, next.Baselines, next.BaselineSet = old.Previous, old.Clone().Baselines, old.BaselineSet
				if next.RetryOf != "" && next.RetryOf != old.RetryOf {
					return replicas.ErrInvalid
				}
				next.RetryOf, next.RetryRequest = old.RetryOf, old.RetryRequest
				next.LastGood = old.LastGood
				if next.Phase == "released" {
					next.LastGood = next.Target
					if rec.ReplicaAssignment == nil {
						// One copy (no assignment): the box that ran the
						// release runs its target with no permit, so the
						// record says so (#511 drill 1, R18). When copies
						// are raised, that box keeps serving and is never
						// ordered a permit; only the boxes the assignment
						// adds join (replicas.Swap.NextSwapBox).
						next.Swap.Completed = []string{c.Box}
					}
				}
				// Pending precedes command admission: a successor may retake it.
				// Releasing may only be closed as unknown by a successor.
				retake := old.Phase == "pending" && old.Term != next.Term && next.Phase == "pending"
				if old.Term != next.Term && !retake && !(old.Phase == "releasing" && next.Phase == "unknown") {
					return replicas.ErrFenced
				}
				legal := retake || old.Phase == "pending" && (next.Phase == "releasing" || next.Phase == "released" || next.Phase == "failed") || old.Phase == "releasing" && (next.Phase == "released" || next.Phase == "failed" || next.Phase == "unknown")
				if !legal {
					return replicas.ErrInvalid
				}
			}
			next.Revision = revision + 1
			rec.ReplicaDeploy = &next
			return nil
		})
		return err
	})
	return result, err
}

func swapEmpty(s replicas.Swap) bool {
	return len(s.Order) == 0 && len(s.Completed) == 0 && s.ActiveBox == "" && s.Permit == 0 && !s.Halted && !s.Bootstrap
}

// SetRecordReplicaDeploy persists one swap transition (replicas.NextDeploy)
// through the judged record CAS. Coordinator ops recheck the live term and the
// coordinator box on every retry, exactly as SetRecordReplicaRelease does; an
// ack rechecks that its box is still assigned or retiring. Ordered and
// granted boxes must be assigned. Only records with an assignment swap.
func SetRecordReplicaDeploy(ctx context.Context, s release.Store, id replicas.Identity, expectedRevision uint64, change replicas.DeployChange, now time.Time, proof ...SoleFleetBox) (*Record, error) {
	started := time.Now()
	change.Revision = expectedRevision
	change.Order = slices.Clone(change.Order)
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.SetRecordReplicaDeploy", func(ctx context.Context) error {
		ctx = context.WithValue(ctx, replicaWriteKey{}, "replica_deploy")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			at := now.Add(time.Since(started))
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			if len(proof) != 0 && (len(proof) != 1 || rec.Coordinator == nil || !proof[0].matches(rec, rec.Coordinator.Box)) {
				return replicas.ErrFenced
			}
			d, a := rec.ReplicaDeploy, rec.ReplicaAssignment
			if d == nil || d.Incarnation != id.Incarnation || a == nil || a.HasUnknownFields() || replicas.ValidateAssignment(*a) != nil {
				return replicas.ErrFenced
			}
			var coordinator replicas.Coordinator
			if change.Op == "ack" {
				if !a.Contains(change.Box) && !slices.Contains(a.Retiring, change.Box) {
					return replicas.ErrFenced
				}
			} else {
				c := rec.Coordinator
				if c == nil || ReplicaCoordinatorBox(rec, at) != c.Box {
					return replicas.ErrFenced
				}
				coordinator = *c
			}
			for _, box := range change.Order {
				if !a.Contains(box) {
					return replicas.ErrInvalid
				}
			}
			if change.Op == "permit" && !a.Contains(change.Grant) {
				return replicas.ErrInvalid
			}
			next, err := replicas.NextDeploy(*d, change, coordinator, at)
			if err != nil {
				return err
			}
			rec.ReplicaDeploy = &next
			return nil
		})
		return err
	})
	return result, err
}

// RequestRecordReplicaRetry durably asks, for the explicit retry request
// named request, for one retry of the record's failed, unknown or halted
// attempt deployID, the attempt the request validated. The coordinator
// consumes it once by writing a new pending attempt that carries RetryOf
// and the request. A record this request already reached (asked or
// consumed), or whose current attempt is newer than deployID, is left
// unchanged: a replay of the request finishes only what it has not reached
// and never arms an attempt that began after it.
func RequestRecordReplicaRetry(ctx context.Context, s release.Store, id replicas.Identity, deployID, request string) (*Record, error) {
	if deployID == "" || request == "" {
		return nil, replicas.ErrInvalid
	}
	var result *Record
	err := release.WithAppMutation(ctx, s, id.Account, id.App, "provision.RequestRecordReplicaRetry", func(ctx context.Context) error {
		ctx = context.WithValue(ctx, replicaWriteKey{}, "replica_deploy")
		var err error
		result, err = updateRecord(ctx, s, id.Account, id.App, id.Host, func(rec *Record) error {
			if err := replicaIdentity(rec, id); err != nil {
				return err
			}
			d := rec.ReplicaDeploy
			if d == nil || d.Incarnation != id.Incarnation {
				return replicas.ErrFenced
			}
			if d.RetryRequest == request || d.ID != deployID || replicas.RetryRequested(d) {
				return errRecordUnchanged
			}
			if d.PermitOutstanding() {
				return ErrReplicaSwitchOpen
			}
			if !replicas.Retryable(d) || d.Revision == math.MaxUint64 {
				return replicas.ErrInvalid
			}
			next := d.Clone()
			next.RetryOf, next.RetryRequest = d.ID, request
			next.Revision++
			rec.ReplicaDeploy = &next
			return nil
		})
		return err
	})
	return result, err
}

// ErrReplicaSwitchOpen refuses an explicit retry while a copy's switch is
// unresolved: the new attempt could not start until its box answers.
// copy SR-4-C31
var ErrReplicaSwitchOpen = errors.New("another deploy is still finishing a copy's switch. wait for it to finish before deploying again")

// ErrReplicaRetryUnreadable refuses an explicit retry when an instance
// record of the app could not be read or decoded: it could hold an open
// switch, so nothing is retried.
// copy SR-4-C41
var ErrReplicaRetryUnreadable = errors.New("an instance record could not be read, so nothing was retried. try again")

// ErrReplicaRetryStale refuses a replay of a retry request when the
// instances it has not reached changed since it was made: another request
// retried them, or a new build is deploying. Nothing is written.
// copy SR-4-C42
var ErrReplicaRetryStale = errors.New("the instances changed since this retry was requested, so nothing was retried. run the retry again")

// ReplicaRetryTargets is the read-only half of the explicit retry request
// named request, over build: the records among recs (on channel and
// unpinned, unless channel is "") whose replicated attempt for build can be
// retried and that this request has not reached yet. recs must be the whole
// app, read strictly; unreadable names records that were not, and any
// refuses. It refuses with ErrReplicaSwitchOpen, having written nothing,
// when any record it would retry has an unresolved permit, so a refused
// retry never leaves part of its intent behind.
//
// A request that already reached a record is being replayed. A replay is
// refused whole, with ErrReplicaRetryStale, when any record it has not
// reached carries retry intent or an attempt from another request, or is
// deploying another build: it finishes only what it would have done, or
// nothing. Records it reached stay as they are.
func ReplicaRetryTargets(recs []Record, unreadable map[string]bool, channel, build, request string) ([]Record, error) {
	if len(unreadable) != 0 {
		return nil, ErrReplicaRetryUnreadable
	}
	inScope := func(rec Record) bool {
		return rec.ReplicaDeploy != nil && (channel == "" || (rec.Channel == channel && rec.Pin == ""))
	}
	replay := false
	for _, rec := range recs {
		if request != "" && inScope(rec) && rec.ReplicaDeploy.RetryRequest == request {
			replay = true
		}
	}
	var out []Record
	for _, rec := range recs {
		if !inScope(rec) {
			continue
		}
		d := rec.ReplicaDeploy
		if request != "" && d.RetryRequest == request {
			continue
		}
		if replay && (d.RetryRequest != "" || d.Target.Version != build) {
			return nil, ErrReplicaRetryStale
		}
		if d.Target.Version != build {
			continue
		}
		if d.PermitOutstanding() {
			return nil, ErrReplicaSwitchOpen
		}
		if replicas.Retryable(d) && !replicas.RetryRequested(d) {
			out = append(out, rec)
		}
	}
	return out, nil
}

// RequestReplicaRetries arms, for request, the retries ReplicaRetryTargets
// chose, each against the attempt it validated, after the caller's own
// preconditions passed. Running the same request again, with the same
// key, finishes a partly written one and never re-arms a record it reached.
func RequestReplicaRetries(ctx context.Context, s release.Store, targets []Record, request string) error {
	for _, rec := range targets {
		inc, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		if err != nil {
			return err
		}
		id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
		if _, err := RequestRecordReplicaRetry(ctx, s, id, rec.ReplicaDeploy.ID, request); err != nil {
			return err
		}
	}
	return nil
}
