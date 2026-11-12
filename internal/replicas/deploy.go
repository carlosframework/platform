package replicas

import (
	"math"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
)

// DeployChange is one swap transition after a passed release. The
// coordinator writes order, permit, halt and done under its term. Only the
// box holding the permit writes ack, and an ack can only resolve that permit.
type DeployChange struct {
	Op       string `json:"op,omitempty"`
	ID       string `json:"id,omitempty"`
	Term     string `json:"term,omitempty"`
	Box      string `json:"box,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
	Target   Build  `json:"target,omitempty"`
	// Order and Bootstrap are filled by the console for op order.
	Order     []string `json:"order,omitempty"`
	Bootstrap bool     `json:"bootstrap,omitempty"`
	// Grant is the box a permit is granted to.
	Grant string `json:"grant,omitempty"`
	// Permit is the permit revision an ack resolves. Switched reports that
	// the box serves Target and proved its old generation stopped; an ack
	// without it reports the box kept its incumbent, which halts the swap.
	Permit   uint64 `json:"permit,omitempty"`
	Switched bool   `json:"switched,omitempty"`
	// WorkersFailed, with Switched, reports that the box switched but the
	// new build's workers crashed, restarted or did not all start within
	// the settle window. The ack resolves the permit and halts the deploy.
	WorkersFailed bool `json:"workers_failed,omitempty"`
	// WebFailed, with Switched, reports that the box switched but the new
	// build's web process then failed there (it exited, did not come back,
	// or stayed unhealthy), and its processes are proven stopped. Like
	// WorkersFailed, the ack resolves the permit and halts the deploy.
	WebFailed bool `json:"web_failed,omitempty"`
}

// ReleasePassed reports a phase whose release command succeeded.
func ReleasePassed(phase string) bool { return phase == "released" || phase == "done" }

// PermitOutstanding reports an unresolved permit, including a halted one.
func (d *Deploy) PermitOutstanding() bool { return d != nil && d.Swap.ActiveBox != "" }

// RetryRequested reports an explicit retry not yet consumed by a new attempt.
func RetryRequested(d *Deploy) bool { return d != nil && d.ID != "" && d.RetryOf == d.ID }

// Retryable reports an attempt an explicit retry may replace: a release that
// failed or whose result is unknown, or a halted swap with no open permit.
func Retryable(d *Deploy) bool {
	if d == nil || d.ID == "" || d.PermitOutstanding() {
		return false
	}
	return d.Phase == "failed" || d.Phase == "unknown" || (d.Phase == "released" && d.Swap.Halted)
}

// DurableAttempt returns old when the record's attempt is the one for this
// lifetime and target: every coordinator adopts it, in every phase, unless an
// unconsumed explicit retry asks for a new attempt.
func DurableAttempt(old *Deploy, incarnation string, target Build) *Deploy {
	if old == nil || old.ID == "" || old.Incarnation != incarnation || old.Target != target || RetryRequested(old) {
		return nil
	}
	return old
}

// NewAttemptAllowed judges a begin with a new ID against the record's
// attempt. A new ID needs a changed target or lifetime, or consumes an
// unconsumed retry of old; it never replaces an unresolved permit.
func NewAttemptAllowed(old *Deploy, next Deploy) error {
	if old == nil {
		if next.RetryOf != "" {
			return ErrInvalid
		}
		return nil
	}
	if old.PermitOutstanding() {
		return ErrFenced
	}
	if !ReleasePassed(old.Phase) && old.Phase != "failed" && old.Phase != "unknown" && !(old.Phase == "pending" && old.Term != next.Term) {
		return ErrInvalid
	}
	if next.RetryOf != "" {
		if !RetryRequested(old) || next.RetryOf != old.ID || !Retryable(old) || old.Incarnation != next.Incarnation || old.Target != next.Target {
			return ErrInvalid
		}
		return nil
	}
	if old.Incarnation == next.Incarnation && old.Target == next.Target {
		return ErrInvalid
	}
	return nil
}

// CarryLastGood is the LastGood a new attempt of incarnation inherits. A
// legacy released record without LastGood normalizes to its own target.
func CarryLastGood(old *Deploy, incarnation string) Build {
	if old == nil || old.Incarnation != incarnation {
		return Build{}
	}
	if ReleasePassed(old.Phase) {
		return old.Target
	}
	return old.LastGood
}

// CarryBaselines is the baseline a new attempt of incarnation inherits
// from old, per box: each box keeps the build it was authorised to run
// under old (old.Want), so a new attempt never authorises a build on a box
// that old did not. A box in old's Swap.Completed keeps old's target (it
// switched); every other box keeps old's baseline for it, whatever old's
// release did. previous is the baseline of a box old never named, and
// boxes lists only the boxes whose baseline differs from it.
//
// assigned says the record has a replica assignment. A record with none
// runs one copy, which runs whatever release passed without a permit, so
// its new attempt starts from CarryLastGood, as before copies.
//
// The result is explicit (the writer sets BaselineSet with it): an empty
// previous, or an empty entry, is kept as "may run nothing until it holds
// a permit", never read as LastGood. That is how a legacy or bootstrap
// record is normalised: a box it authorised to run nothing (old released
// with no Previous) keeps nothing through the new attempt's pending,
// releasing and failed phases (#511 micro-fix, P1a).
func CarryBaselines(old *Deploy, incarnation string, assigned bool) (previous Build, boxes map[string]Build) {
	if old == nil || old.Incarnation != incarnation {
		return Build{}, nil
	}
	if !assigned || old.Phase == "done" {
		return CarryLastGood(old, incarnation), nil
	}
	previous = old.Baseline("")
	named := slices.Clone(old.Swap.Completed)
	for box := range old.Baselines {
		named = append(named, box)
	}
	slices.Sort(named)
	for _, box := range slices.Compact(named) {
		if box == "" {
			continue
		}
		if b := old.Want(box); b != previous {
			if boxes == nil {
				boxes = map[string]Build{}
			}
			boxes[box] = b
		}
	}
	return previous, boxes
}

// Clone copies d without sharing its swap slices or its baselines.
func (d Deploy) Clone() Deploy {
	d.Swap.Order = slices.Clone(d.Swap.Order)
	d.Swap.Completed = slices.Clone(d.Swap.Completed)
	if d.Baselines != nil {
		baselines := make(map[string]Build, len(d.Baselines))
		for box, b := range d.Baselines {
			baselines[box] = b
		}
		d.Baselines = baselines
	}
	return d
}

// NextSwapBox is the first ordered box that has not completed, or "".
func (s Swap) NextSwapBox() string {
	for _, box := range s.Order {
		if !slices.Contains(s.Completed, box) {
			return box
		}
	}
	return ""
}

func validOrder(order []string) bool {
	if len(order) == 0 {
		return false
	}
	for i, box := range order {
		if !controlname.ValidLabel(box) || (i > 0 && order[i-1] >= box) {
			return false
		}
	}
	return true
}

// NextDeploy is the swap transition table. Every op names the exact attempt,
// pinned target and expected revision. Coordinator ops need the live term of
// the calling box. An ack needs the permit's box and revision and only clears
// that permit; nothing but a coordinator permit sets ActiveBox.
func NextDeploy(cur Deploy, change DeployChange, coordinator Coordinator, now time.Time) (Deploy, error) {
	if cur.ID == "" || change.ID != cur.ID || change.Target != cur.Target || change.Target.Digest == "" || change.Box == "" {
		return Deploy{}, ErrFenced
	}
	if change.Revision != cur.Revision || cur.Revision == math.MaxUint64 {
		return Deploy{}, ErrFenced
	}
	switch change.Op {
	case "order", "permit", "halt", "done":
		if change.Term == "" || coordinator.Term != change.Term || coordinator.Box != change.Box || !now.Before(coordinator.ExpiresAt) {
			return Deploy{}, ErrFenced
		}
	case "ack":
		if change.Term != "" || cur.Swap.ActiveBox == "" || change.Box != cur.Swap.ActiveBox || change.Permit != cur.Swap.Permit {
			return Deploy{}, ErrFenced
		}
	default:
		return Deploy{}, ErrInvalid
	}
	// Every swap op follows a passed release; done closes the attempt.
	if cur.Phase != "released" {
		return Deploy{}, ErrInvalid
	}
	next := cur.Clone()
	s := &next.Swap
	switch change.Op {
	case "order":
		if len(s.Order) != 0 || s.Halted || s.ActiveBox != "" || !validOrder(change.Order) || (change.Bootstrap && len(change.Order) != 1) {
			return Deploy{}, ErrInvalid
		}
		s.Order = slices.Clone(change.Order)
		s.Bootstrap = change.Bootstrap
	case "permit":
		if len(s.Order) == 0 || s.Halted || s.ActiveBox != "" || change.Grant == "" || change.Grant != s.NextSwapBox() {
			return Deploy{}, ErrInvalid
		}
		s.ActiveBox = change.Grant
		s.Permit = cur.Revision + 1
	case "ack":
		switch {
		case (change.WorkersFailed || change.WebFailed) && !change.Switched:
			return Deploy{}, ErrInvalid
		case change.Switched:
			s.Completed = append(s.Completed, s.ActiveBox)
			if change.WorkersFailed {
				// Switched, but its workers failed: no further permits.
				s.Halted, s.WorkersFailed = true, s.ActiveBox
			}
			if change.WebFailed {
				// Switched, but the new build then failed there: no
				// further permits; the copy is down until a retry, a fix
				// build or a rollback.
				s.Halted, s.WebFailed = true, s.ActiveBox
			}
		default:
			s.Halted = true
		}
		s.ActiveBox = ""
	case "halt":
		if len(s.Order) == 0 || s.Halted {
			return Deploy{}, ErrInvalid
		}
		// The permit stays unresolved until its box answers.
		s.Halted = true
	case "done":
		if len(s.Order) == 0 || s.Halted || s.ActiveBox != "" || s.NextSwapBox() != "" {
			return Deploy{}, ErrInvalid
		}
		next.Phase = "done"
	}
	next.Revision = cur.Revision + 1
	return next, nil
}

// Baseline is the build box runs while this attempt's target is not yet
// allowed on it, decided from the record alone, whatever box's pointer
// says. Once the deploy is done, and for a box that completed its switch,
// it is the target: the previous build is no longer that box's fallback,
// so returning to it is a new attempt (a rollback takes the same path as a
// promotion). For any other box it is that box's entry in Baselines, or
// else Previous: the per-box baseline the writer recorded at begin
// (CarryBaselines), so a box a halted attempt never switched keeps the
// build it ran, not the halted target. Both are explicit once the writer
// set them (BaselineSet): an empty one means the box may run nothing until
// it holds a permit, and never falls through to LastGood (#511 micro-fix,
// P1a). Only a legacy record (no BaselineSet) without Previous falls back
// to LastGood before its release passes. It is empty when no build of
// this lifetime ever passed a release.
func (d *Deploy) Baseline(box string) Build {
	switch {
	case d == nil:
		return Build{}
	case d.Phase == "done", ReleasePassed(d.Phase) && box != "" && slices.Contains(d.Swap.Completed, box):
		return d.Target
	}
	if b, ok := d.Baselines[box]; ok && box != "" {
		return b
	}
	if d.BaselineSet || ReleasePassed(d.Phase) || d.Previous != (Build{}) {
		return d.Previous
	}
	return d.LastGood
}

// TargetAllowed reports whether box may run this attempt's target: the
// release passed, and the deploy is done, the box completed its switch, or
// the box holds the outstanding permit (halted or not, its step is still
// unresolved and may already have switched).
func (d *Deploy) TargetAllowed(box string) bool {
	if d == nil || box == "" || !ReleasePassed(d.Phase) || d.Target.Digest == "" {
		return false
	}
	return d.Phase == "done" || d.Swap.ActiveBox == box || slices.Contains(d.Swap.Completed, box)
}

// Allows is the launch rule for a copy of an assigned instance: box may
// start the build with canonical manifestDigest in lifetime incarnation only
// when it is the target and TargetAllowed, or it is the Baseline. Every
// path onto a build asks it of the record it read; it is never a grant.
func (d *Deploy) Allows(box, incarnation, manifestDigest string) bool {
	if d == nil || manifestDigest == "" || incarnation == "" || d.Incarnation != incarnation {
		return false
	}
	if manifestDigest == d.Target.Digest && d.TargetAllowed(box) {
		return true
	}
	return manifestDigest == d.Baseline(box).Digest
}

// Want is the build box should run now: the target once it is allowed
// there, the baseline otherwise (empty when there is none).
func (d *Deploy) Want(box string) Build {
	if d.TargetAllowed(box) {
		return d.Target
	}
	return d.Baseline(box)
}
