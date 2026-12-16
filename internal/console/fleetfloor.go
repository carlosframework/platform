package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// The fleet forward floor at the console (fleet public routes spec §9):
// while any fleet exists, a system channel whose current pointer names
// release.FleetForwardFloor or later is never moved to a release below it,
// or to one whose version does not parse, and a channel with no pointer
// yet never gets a first release below it, unless the operator passes
// --allow-below-fleet-forward-floor. A hub below the floor serves a
// forward row (its fleet arm keys on placement) and cannot retire it, so
// after such a move a deleted or reassigned host would keep pointing at
// the old fleet.
//
// It sits at every door the other two floors sit on: the update door's
// preflight and promoteHostUpdate through systemFloorGate, and
// rollbackHostUpdate on the snapshot its target came from. Unlike them it
// judges a channel with no pointer (spec §9, R2-2): absence is not a pass.
// A rollback always has a pointer, so only update and promote can be first
// publications.
//
// The judgment that no fleet exists is not bound by the pointer's ETag: a
// fleet can be created while the pointer stands still. So it is made again
// under s.fleetFloorMu with the pointer write (fleetFloorPublish), as the
// regional floor's is under regionalMu; fleetFloorMu is taken first.

// consoleFleetFloorRefusal (FPR-C02) takes the channel, its current
// release, the floor and the target.
const consoleFleetFloorRefusal = "%s runs %s. this deployment has a customer fleet, so it must run %s or later. %s is not one. to move the channel there anyway, pass --allow-below-fleet-forward-floor"

// consoleFleetFloorFirstRefusal (FPR-C03) takes the channel, the floor and
// the target.
const consoleFleetFloorFirstRefusal = "%s has no release yet. this deployment has a customer fleet, so its first release must be %s or later. %s is not one. to publish it anyway, pass --allow-below-fleet-forward-floor"

// consoleFleetFloorOverride (FPR-C04) takes the target, the floor and the
// channel.
const consoleFleetFloorOverride = "moving to %s below %s on %s with --allow-below-fleet-forward-floor: the hub keeps serving fleet apps it can no longer retire. remove their routes first"

// errFleetFloorPromotion is a promotion the fleet forward floor refused.
var errFleetFloorPromotion = errors.New("fleet forward floor")

type fleetFloorError struct{ msg string }

func (e fleetFloorError) Error() string { return e.msg }
func (e fleetFloorError) Unwrap() error { return errFleetFloorPromotion }

// fleetForwardFloorJudge refuses moving channel from cur (nil: the channel
// has no pointer, and this is its first publication) to target while a
// fleet exists, unless allow, the operator's override, which is logged
// when it overrides. Three cases (spec §9):
//
//   - a pointer exists: release.FleetForwardFloorAllows decides on the
//     version alone first;
//   - no pointer: a target that parses at or above the floor passes on the
//     version alone;
//   - anything else is refused while a fleet exists.
//
// The fleets are listed only when the move does not pass on the version
// alone, from the console's own registry (no bucket read). A listing error
// refuses, override or not: the console cannot tell whether the move
// strands a forward row.
func (s *Server) fleetForwardFloorJudge(ctx context.Context, channel string, cur *release.SystemPointer, target string, allow bool) error {
	if cur != nil {
		if release.FleetForwardFloorAllows(cur.Current.Version, target) {
			return nil
		}
	} else if v, ok := release.ParseReleaseVersion(target); ok && v.Compare(release.FleetForwardFloor) >= 0 {
		return nil
	}
	_, fleets, err := s.systemFleets()
	if err != nil {
		return fmt.Errorf("fleet forward floor: cannot list fleets: %w", err)
	}
	if len(fleets) == 0 {
		return nil
	}
	floor := "v" + release.FleetForwardFloor.String()
	if allow {
		log.Printf("console: system: "+consoleFleetFloorOverride, target, floor, channel)
		return nil
	}
	if cur == nil {
		return fleetFloorError{msg: fmt.Sprintf(consoleFleetFloorFirstRefusal, channel, floor, target)}
	}
	return fleetFloorError{msg: fmt.Sprintf(consoleFleetFloorRefusal, channel, cur.Current.Version, floor, target)}
}

// fleetFloorPublish runs publish, the conditional write of channel's
// pointer, under s.fleetFloorMu, after judging the fleet forward floor
// again on the pointer current returns (the one the write replaces; nil
// for none, a first publication, which is judged and never skipped)
// moving to target, and then under signinFloorMu after the sign-in
// floor's channel judge (signinChannelJudge), which has no override. An earlier judgment (systemFloorGate, before any
// reservation) refuses early; this one is the one that binds. With allow
// nothing a new fleet does changes the answer, so current is not called.
// publish reserves the host activation first, where there is one to reserve,
// so a refusal here leaves none held.
// Callers pass their regionalFloorPublish call as publish, so fleetFloorMu
// is held before regionalMu.
func (s *Server) fleetFloorPublish(ctx context.Context, channel string, current func() (*release.SystemPointer, error), target string, allow bool, publish func() (*release.SystemPointer, error)) (*release.SystemPointer, error) {
	if hook := s.fleetFloorHooks.beforeLock; hook != nil {
		hook()
	}
	s.fleetFloorMu.Lock()
	defer s.fleetFloorMu.Unlock()
	if !allow {
		cur, err := current()
		if err != nil {
			return nil, err
		}
		if err := s.fleetForwardFloorJudge(ctx, channel, cur, target, false); err != nil {
			return nil, err
		}
	}
	// The sign-in floor's judge (sign-in gate spec §8): under
	// signinFloorMu, taken inside fleetFloorMu, with no override, whatever
	// allow says, held through the publication.
	floor := &s.signinShape().floorMu
	floor.Lock()
	defer floor.Unlock()
	if err := s.signinChannelJudge(ctx, channel, target); err != nil {
		return nil, err
	}
	if hook := s.fleetFloorHooks.locked; hook != nil {
		hook()
	}
	return publish()
}

// fleetFloorHooks are test seams: beforeLock runs in fleetFloorPublish
// after every earlier judgment and before fleetFloorMu is taken; locked runs under fleetFloorMu after the judgment and before the
// publication; createBeforeLock runs in the fleet-create door just before
// it takes fleetFloorMu.
type fleetFloorHooks struct {
	beforeLock, locked, createBeforeLock func()
}

// The barrier for the other order (spec §9): a fleet created while a
// channel's pointer stands below the floor would make that pointer a
// crossing nobody judged, since it was published with no fleet, and a box
// following it (now, or after its heartbeat has gone stale, or once it
// comes back) would run a hub that cannot retire forward rows. So the
// fleet-create door (handleAPIFleetNew, the only one) holds fleetFloorMu
// from its barrier through its registry write (createFleetAboveTheFloor),
// as every publication holds it from its judgment through its pointer
// write: either the pointer is published first and the barrier reads it,
// or the fleet is written first and the publication's judgment sees it.
//
// The barrier judges the published pointers themselves, every channel's,
// not the channels the heartbeats say are followed (Task 9 R1 P1): a box
// whose heartbeat is stale or missing still follows its channel. A pointer
// published with the signed override (AllowBelowFleetForwardFloor) passes:
// the operator has accepted that cost for that channel. An absent pointer
// passes (R2-2): nothing is on its way to the boxes, and any later
// publication on that channel, a first one included, is judged under the
// same mutex with this fleet visible. Existing fleets are unaffected, and
// the door repairs a caller's own existing row without the barrier, since
// a repair creates no fleet.

// consoleFleetCreateFloorRefusal (FPR-C06) takes the channel, its
// release, the floor and the floor.
const consoleFleetCreateFloorRefusal = "this deployment's %s channel is on %s, below %s. new fleets wait until every channel is on %s or later. try again after the deployment's next update"

// consoleFleetCreateUnreadable (FPR-C07).
const consoleFleetCreateUnreadable = "could not check this deployment's release channels. try again in a minute"

// fleetCreateFloorRefusal is the barrier, read under s.fleetFloorMu: one
// listing of the router's system pointers (control/system/router/, every
// page; the release identities are listed with them and skipped,
// systemChannelOf) and one GET per channel pointer found, two-segment
// channels (canary/<branch>) included. A pointer naming a
// release below release.FleetForwardFloor, or one that does not parse,
// and not published with the override, is a 409 FPR-C06 naming the first
// such channel in key order. A listing that fails, or a listed pointer
// that cannot be read or verified, is a 503 FPR-C07. A pointer deleted
// between the listing and its GET is absent, and passes. No pointer at all
// passes. No heartbeat is read.
func (s *Server) fleetCreateFloorRefusal(ctx context.Context) *doorRefusal {
	prefix, _ := strings.CutSuffix(release.SystemPointerKey(release.SystemComponentRouter, ""), ".json")
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		log.Printf("console: fleet create barrier: list %s: %v", prefix, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: consoleFleetCreateUnreadable}
	}
	var channels []string
	for _, key := range keys {
		if ch, ok := systemChannelOf(prefix, key); ok {
			channels = append(channels, ch)
		}
	}
	sort.Strings(channels)
	floor := "v" + release.FleetForwardFloor.String()
	for _, ch := range channels {
		p, _, err := release.GetSystemPointer(ctx, s.cfg.Releases, s.cfg.ReleasePub, release.SystemComponentRouter, ch)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("console: fleet create barrier: system pointer %s: %v", ch, err)
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: consoleFleetCreateUnreadable}
		}
		if p.AllowBelowFleetForwardFloor {
			continue
		}
		if v, ok := release.ParseReleaseVersion(p.Current.Version); !ok || v.Compare(release.FleetForwardFloor) < 0 {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(consoleFleetCreateFloorRefusal, ch, p.Current.Version, floor, floor)}
		}
	}
	return nil
}

// systemChannelOf names the channel whose router pointer key is, under
// prefix (the router's control/system/ directory), or reports false for
// an object there that is no channel pointer. The rules are release's
// own: a channel is what release.ValidChannel accepts, one segment or two
// (canary/<branch>), at release.SystemPointerKey; and a release identity,
// at release.IdentityKey(tag) (control/system/router/releases/<tag>.json),
// is not a channel pointer, though "releases/<tag>" is a valid channel
// name: the identity is a signed pointer for channel stable that no box
// following such a channel could verify, and the system doors publish
// only canary and stable. Identities are skipped unread, so a fleet
// create reads one object per channel, not one per release.
func systemChannelOf(prefix, key string) (string, bool) {
	ch, ok := strings.CutSuffix(strings.TrimPrefix(key, prefix), ".json")
	if !ok || !strings.HasPrefix(key, prefix) || !release.ValidChannel(ch) || release.SystemPointerKey(release.SystemComponentRouter, ch) != key {
		return "", false
	}
	if identity, err := release.IdentityKey(path.Base(ch)); err == nil && identity == key {
		return "", false
	}
	return ch, true
}

// createFleetAboveTheFloor runs create, the fleet-create door's registry
// write, under s.fleetFloorMu after the barrier passes. A refusal is
// returned and create is not called. Only the barrier's reads and the
// registry write are under the mutex; the door's bucket write (the fleet
// owner record) comes after it is released.
func (s *Server) createFleetAboveTheFloor(ctx context.Context, create func() (bool, error)) (bool, *doorRefusal, error) {
	if hook := s.fleetFloorHooks.createBeforeLock; hook != nil {
		hook()
	}
	s.fleetFloorMu.Lock()
	defer s.fleetFloorMu.Unlock()
	if ref := s.fleetCreateFloorRefusal(ctx); ref != nil {
		return false, ref, nil
	}
	created, err := create()
	return created, nil, err
}
