package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// SystemHold is one per-box platform update hold (#1442, B1). It rides the
// channel's SystemPointer, which every box already reads, so a hold costs
// no new polling and no new per-box object. A box that finds its own Fleet
// and Label here with Until in the future does not ask root to apply.
//
// Fleet and Label are the box's identity exactly as the box knows itself:
// a fleet box's CARLOS_FLEET and its fleet label (resolveFleetIdentity), a
// platform box's "" and its heartbeat label (status.Label of its machine
// id). The box compares Until with its own clock, so a hold may end a
// little early or late on a box whose clock is off; Until is bounded by
// SystemHoldMax after SetAt, so a forgotten hold cannot leave a box stale.
type SystemHold struct {
	Fleet  string    `json:"fleet,omitempty"`
	Label  string    `json:"label"`
	SetBy  string    `json:"set_by"`
	SetAt  time.Time `json:"set_at"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason,omitempty"`
}

const (
	// SystemHoldDefault is how long a hold lasts when the operator gives
	// no --for.
	SystemHoldDefault = 2 * time.Hour
	// SystemHoldMax caps a hold's length: the console refuses longer, and
	// a box ignores a hold whose Until is further than this (plus
	// systemHoldSlack) after its SetAt.
	SystemHoldMax = 24 * time.Hour
	// SystemHoldsFloor is the first platform release whose boxes honour
	// holds. A box below it ignores the field, so `carlos system status`
	// flags a hold on such a box as not honoured. Provisional: the first
	// release cut from a main that contains this must be at or above it,
	// and no release without it may be numbered at or above it.
	//
	// Honouring holds is not enough to read hold edits safely: see
	// SystemMovedAtFloor, which is at or above this floor, and its rollout
	// rule.
	SystemHoldsFloor = "v0.44.0"
	// SystemMovedAtFloor is set to the first release containing moved_at
	// (SystemPointer.MovedAt, Moved): the first platform release whose
	// boxes tell a holds-only rewrite from a promote. A box below it keys
	// its pending update, deadline and terminal result on PromotedAt, so it
	// reads every hold edit (`carlos system hold` or `carlos system
	// release`) as a new promote of the same release: it redraws its
	// deadline, and if it rolled that release back it tries it again, once
	// per hold edit. So the hold and release doors refuse while any
	// reporting box on the channel is below this floor, naming the boxes,
	// unless the operator passes SystemHoldEditFloorOverrideFlag
	// (console/apisystemhold.go). `carlos system update --hold` is a
	// promote, which every box reads as one, and is not gated.
	//
	// Provisional, as SystemHoldsFloor: holds and moved_at are both
	// unreleased at the time of writing (latest tag v0.43.11), so this
	// names the same next minor. The first release cut from a main that
	// contains moved_at MUST be at or above it, and no release without
	// moved_at may be numbered at or above it; if v0.44.0 ships without
	// moved_at, raise this floor to the release that has it.
	//
	// Rollout, on a channel whose boxes are below this floor:
	//  1. Freeze hold edits: no `carlos system hold` or `carlos system
	//     release` on the channel.
	//  2. Upgrade every console that writes the channel to a release with
	//     moved_at.
	//  3. Upgrade every box that follows the channel through ordinary
	//     promotions (`carlos system update`), with no hold edits between
	//     them.
	//  4. Resume holds once `carlos system status` shows every box on the
	//     channel at or above this floor. The doors enforce the last step.
	SystemMovedAtFloor = "v0.44.0"
	// SystemHoldEditFloorOverrideFlag is the flag on `carlos system hold`
	// and `carlos system release` that writes a hold edit while a box on
	// the channel is below SystemMovedAtFloor. The console audits its use.
	SystemHoldEditFloorOverrideFlag = "allow-below-hold-edit-floor"
	// SystemHoldEditFloorOverrideUsage is that flag's help text, shared by
	// the two commands. A const cannot format, so the floor is written in;
	// TestSystemMovedAtFloorIsPinned holds the two together.
	SystemHoldEditFloorOverrideUsage = "change the holds even though a box on the channel runs a release before v0.44.0, which takes the change for a new update and tries again an update it rolled back"
	// SystemHoldReasonMax bounds the free-text reason.
	SystemHoldReasonMax = 200
	// SystemHoldsMax bounds the list on the pointer.
	SystemHoldsMax = 256
	// systemHoldSlack is the box's tolerance on SystemHoldMax.
	systemHoldSlack = time.Hour
)

var systemHoldNameRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// ErrSystemHoldsFull is the refusal of a write that would put more than
// SystemHoldsMax holds on one channel's pointer.
var ErrSystemHoldsFull = errors.New("a channel can hold at most 256 boxes")

// ErrSystemHoldExpired is the promote's refusal of a hold given with it
// that has already ended (an ingestion that outlasted a short --for): it
// would publish a hold no box obeys while the operator believes it set.
var ErrSystemHoldExpired = errors.New("a hold given with this update ended before the update was published, so nothing was published. update again")

// SystemHoldReport is one hold as the console reports it and the CLI reads
// it: the hold door's answer and each row of a status pointer's holds. One
// type for both sides, so the CLI never reads a field the console does not
// send. Honoured is false when the box's release (Release) is below
// SystemHoldsFloor, is not a release version, or is unknown.
type SystemHoldReport struct {
	Box      string    `json:"box"`
	Fleet    string    `json:"fleet"`
	Label    string    `json:"label"`
	SetBy    string    `json:"set_by"`
	SetAt    time.Time `json:"set_at"`
	Until    time.Time `json:"until"`
	Reason   string    `json:"reason"`
	Expired  bool      `json:"expired"`
	Release  string    `json:"release"`
	Honoured bool      `json:"honoured"`
}

// Report is h as a SystemHoldReport for a box running release, at now.
func (h SystemHold) Report(release string, now time.Time) SystemHoldReport {
	return SystemHoldReport{Box: h.Box(), Fleet: h.Fleet, Label: h.Label, SetBy: h.SetBy, SetAt: h.SetAt, Until: h.Until, Reason: h.Reason,
		Expired: !h.InForce(now), Release: release, Honoured: SystemHoldHonouredBy(release)}
}

// ErrSystemHoldNoPointer is SetSystemHolds' answer for a channel that has
// no release: there is nothing for a box to be held from.
var ErrSystemHoldNoPointer = errors.New("system pointer: the channel has no release to hold")

// Box is the hold's box as an operator types it: "<fleet>/<label>", or the
// bare label of a platform box.
func (h SystemHold) Box() string { return SystemHoldBox(h.Fleet, h.Label) }

// SystemHoldBox is the "<fleet>/<label>" (or bare label) form.
func SystemHoldBox(fleet, label string) string {
	if fleet == "" {
		return label
	}
	return fleet + "/" + label
}

// ParseSystemHoldBox reads "<fleet>/<label>" or a bare platform box label.
func ParseSystemHoldBox(box string) (fleet, label string, err error) {
	fleet, label, found := strings.Cut(box, "/")
	if !found {
		fleet, label = "", box
	}
	if (found && !systemHoldNameRe.MatchString(fleet)) || !systemHoldNameRe.MatchString(label) {
		return "", "", fmt.Errorf("%q is not a box: use <fleet>/<label> for a fleet box, or the label of a platform box", box)
	}
	return fleet, label, nil
}

// InForce reports whether the hold stops its box at now. An expired hold,
// or one longer than the cap allows, is not in force.
func (h SystemHold) InForce(now time.Time) bool {
	if h.Label == "" || h.Until.IsZero() || h.SetAt.IsZero() {
		return false
	}
	if h.Until.Sub(h.SetAt) > SystemHoldMax+systemHoldSlack {
		return false
	}
	return now.Before(h.Until)
}

// HoldFor is the hold on the box fleet/label in this pointer, if any,
// whether or not it is still in force.
func (p *SystemPointer) HoldFor(fleet, label string) (SystemHold, bool) {
	if p == nil {
		return SystemHold{}, false
	}
	for _, h := range p.Holds {
		if h.Fleet == fleet && h.Label == label {
			return h, true
		}
	}
	return SystemHold{}, false
}

// SystemHoldHonouredBy reports whether a box running build honours holds.
// A build that is not a release version (a commit, "dev", nothing) cannot
// be placed against the floor and counts as not honouring them: an
// operator must never believe a hold is in force when it is not.
func SystemHoldHonouredBy(build string) bool {
	floor, ok := ParseReleaseVersion(SystemHoldsFloor)
	if !ok {
		return false
	}
	v, ok := ParseReleaseVersion(build)
	return ok && v.Compare(floor) >= 0
}

// SystemHoldEditsReadBy reports whether a box running build tells a
// holds-only rewrite from a promote (SystemMovedAtFloor). A build that is
// not a release version cannot be placed against the floor and counts as
// not, the rule SystemHoldHonouredBy applies.
func SystemHoldEditsReadBy(build string) bool {
	floor, ok := ParseReleaseVersion(SystemMovedAtFloor)
	if !ok {
		return false
	}
	v, ok := ParseReleaseVersion(build)
	return ok && v.Compare(floor) >= 0
}

// systemNow is the clock hold expiry is judged on at write time; a test
// seam, time.Now in production.
var systemNow = time.Now

// ErrSystemHoldsWithReservations refuses holds on a write that goes through
// an activation reservation, and the start of reservations while a hold
// is live (#1442 round 3, ruling 3).
var ErrSystemHoldsWithReservations = errors.New("holds are not available on this deployment: it reserves each platform update for its boxes")

// ErrSystemHoldsLive refuses to start activation reservations (a host
// floor or actor roster) while any channel holds a box.
var ErrSystemHoldsLive = errors.New("a platform channel still holds boxes. release the holds, or let them expire, then try again")

// settleSystemHolds is the last word on next's holds, immediately before
// signing, after every blocking read: a hold the operator gave with this
// write (given) that has ended refuses the write, carried holds that have
// ended are dropped, and a reserved write (id set) carries none.
func settleSystemHolds(next *SystemPointer, given []SystemHold, id string) error {
	if id != "" {
		next.Holds = nil
		return nil
	}
	now := systemNow()
	for _, h := range given {
		if !h.InForce(now) {
			return ErrSystemHoldExpired
		}
	}
	next.Holds = liveSystemHolds(next.Holds, now)
	return nil
}

// LiveSystemHolds lists the boxes the router's canary and stable pointers
// hold at now, as "<channel> <box>". A channel with no pointer holds none.
// The host floor and actor roster consult it before they start
// reservations, and again after, so a hold racing their start is caught on
// one side or the other.
func LiveSystemHolds(ctx context.Context, s Store, pub ed25519.PublicKey, now time.Time) ([]string, error) {
	var out []string
	for _, ch := range []string{RungCanary, RungStable} {
		p, _, err := GetSystemPointer(ctx, s, pub, SystemComponentRouter, ch)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, h := range p.Holds {
			if h.InForce(now) {
				out = append(out, ch+" "+h.Box())
			}
		}
	}
	return out, nil
}

// ClearSystemHolds removes every hold from both router pointers: the
// reservations side's answer when it finds a hold that raced its start.
func ClearSystemHolds(ctx context.Context, s Store, sg Signer, now time.Time) error {
	for _, ch := range []string{RungCanary, RungStable} {
		_, err := SetSystemHolds(ctx, s, sg, SystemComponentRouter, ch, now, func([]SystemHold) ([]SystemHold, error) { return nil, nil })
		if err != nil && !errors.Is(err, ErrSystemHoldNoPointer) {
			return err
		}
	}
	return nil
}

// RefuseLiveSystemHolds is ErrSystemHoldsLive while any channel holds a
// box: the check a writer that starts reservations makes first.
func RefuseLiveSystemHolds(ctx context.Context, s Store, sg Signer) error {
	live, err := LiveSystemHolds(ctx, s, sg.verifyPub(), systemNow())
	if err != nil {
		return err
	}
	if len(live) > 0 {
		return fmt.Errorf("%w (%s)", ErrSystemHoldsLive, strings.Join(live, ", "))
	}
	return nil
}

// ClearRacingSystemHolds is the same writer's check after it has written:
// a hold that landed between its first check and its write is removed,
// since reservations now exist and holds are not coordinated with them.
// Together with the hold writers' own check after their write, one side
// always sees the other.
func ClearRacingSystemHolds(ctx context.Context, s Store, sg Signer) error {
	live, err := LiveSystemHolds(ctx, s, sg.verifyPub(), systemNow())
	if err != nil || len(live) == 0 {
		return err
	}
	return ClearSystemHolds(ctx, s, sg, systemNow())
}

// liveSystemHolds is holds without the ones expired at now, in a new slice.
// Every pointer write drops expired entries this way.
func liveSystemHolds(holds []SystemHold, now time.Time) []SystemHold {
	var out []SystemHold
	for _, h := range holds {
		if h.InForce(now) {
			out = append(out, h)
		}
	}
	return out
}

// mergeSystemHolds is have with each of add replacing any hold on the same
// box, in a new slice: have's order, then add's new boxes.
func mergeSystemHolds(have, add []SystemHold) []SystemHold {
	if len(add) == 0 {
		return have
	}
	replaced := map[string]bool{}
	for _, h := range add {
		replaced[h.Box()] = true
	}
	var out []SystemHold
	for _, h := range have {
		if !replaced[h.Box()] {
			out = append(out, h)
		}
	}
	return append(out, add...)
}

// MergeSystemHolds is mergeSystemHolds for the console's hold door.
func MergeSystemHolds(have, add []SystemHold) []SystemHold { return mergeSystemHolds(have, add) }

// validateSystemHolds is the write-side check. Boxes never refuse a pointer
// over its holds (a malformed entry is simply not in force for them); the
// writer refuses to sign one.
func validateSystemHolds(holds []SystemHold) error {
	if len(holds) > SystemHoldsMax {
		return ErrSystemHoldsFull
	}
	seen := map[string]bool{}
	for _, h := range holds {
		if h.Fleet != "" && !systemHoldNameRe.MatchString(h.Fleet) {
			return fmt.Errorf("system hold: fleet %q is not a fleet name", h.Fleet)
		}
		if !systemHoldNameRe.MatchString(h.Label) {
			return fmt.Errorf("system hold: label %q is not a box label", h.Label)
		}
		if seen[h.Box()] {
			return fmt.Errorf("system hold: %s is held twice", h.Box())
		}
		seen[h.Box()] = true
		if h.SetBy == "" || h.SetAt.IsZero() || !h.Until.After(h.SetAt) || h.Until.Sub(h.SetAt) > SystemHoldMax {
			return fmt.Errorf("system hold %s: needs who set it, when, and an end within %s", h.Box(), SystemHoldMax)
		}
		if len(h.Reason) > SystemHoldReasonMax || strings.IndexFunc(h.Reason, unicode.IsControl) >= 0 {
			return fmt.Errorf("system hold %s: the reason must be at most %d characters on one line", h.Box(), SystemHoldReasonMax)
		}
	}
	return nil
}

// SetSystemHolds rewrites the channel's pointer with edit's holds and
// nothing else changed, CAS-guarded on the pointer it read.
//
// THIS IS NOT A PROMOTION, though it is a new head. Like every system
// pointer signer it waits past the stamp of the pointer it replaces and
// signs a strictly later PromotedAt (waitPastSystemStamp), so a box whose
// replay floor admitted the old bytes and has not finished with them (a
// deferred or interrupted install) admits the rewrite as news, rather than
// refusing other bytes at the stamp it holds (RC-merge P1). MovedAt carries
// the promote's own stamp across the rewrite (SystemPointer.Moved), and
// that is what every box's pending check (systemLeg.observe: same version
// and move keeps its deadline), its install request, root's result and its
// request check (systemapply: the request must match the pointer's Version
// and Moved) key on. So a box mid-spread keeps its drawn deadline, a box
// that already applied sees nothing to do, a release that failed its gate
// on a box is not tried there again, and a request already handed to root
// still matches. ActivationID and CancellationID are kept too, so an
// activation's boxes still find their reservation. History, Audit and the
// floor override flags travel unchanged: the move they record is the same
// move.
//
// edit receives the unexpired holds (expired ones are dropped on every
// write) and returns the new list. A list the pointer already carries
// writes nothing: a rewrite is a new head, which a box from before holds
// reads as a promote of the version it may already run. A channel with no
// release is ErrSystemHoldNoPointer. now is the clock the expiry is judged
// on.
func SetSystemHolds(ctx context.Context, s Store, sg Signer, component, channel string, now time.Time, edit func([]SystemHold) ([]SystemHold, error)) (*SystemPointer, error) {
	key := SystemPointerKey(component, channel)
	body, etag, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrSystemHoldNoPointer
	}
	if err != nil {
		return nil, err
	}
	old, err := verifySystemPointer(sg.verifyPub(), body, component, channel)
	if err != nil {
		return nil, err
	}
	if old.CancellationID != "" && old.Current.Version == "" {
		return nil, ErrSystemHoldNoPointer
	}
	holds, err := edit(liveSystemHolds(old.Holds, now))
	if err != nil {
		return nil, err
	}
	if sameSystemHolds(old.Holds, holds) {
		return old, nil
	}
	if err := waitPastSystemStamp(ctx, channel, old.PromotedAt); err != nil {
		return nil, fmt.Errorf("system hold: %w", err)
	}
	next := *old
	next.identity = ""
	next.Holds = holds
	next.MovedAt = old.Moved()
	wrapper, err := signSystemPointer(sg, &next)
	if err != nil {
		return nil, err
	}
	if _, err := s.Put(ctx, key, wrapper, etag); err != nil {
		return nil, err
	}
	return &next, nil
}

// sameSystemHolds reports whether a and b are the same list, entry for
// entry, as they would be signed.
func sameSystemHolds(a, b []SystemHold) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	ra, err1 := json.Marshal(a)
	rb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ra, rb)
}

// sameSystemMoveExceptHolds reports whether a and b are holds-only
// rewrites apart: every field equal but Holds and the write's own stamp,
// with the same promote (Moved) under both. PublishSystemPublication uses
// it so a publication that landed and was then rewritten by a hold is
// still recognised as landed.
func sameSystemMoveExceptHolds(a, b *SystemPointer) bool {
	if a == nil || b == nil {
		return false
	}
	x, y := *a, *b
	x.Holds, y.Holds = nil, nil
	x.PromotedAt, y.PromotedAt = x.Moved(), y.Moved()
	x.MovedAt, y.MovedAt = time.Time{}, time.Time{}
	ra, err1 := json.Marshal(x)
	rb, err2 := json.Marshal(y)
	return err1 == nil && err2 == nil && bytes.Equal(ra, rb)
}
