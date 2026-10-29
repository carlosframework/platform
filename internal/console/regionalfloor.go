package console

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/carlosframework/platform/internal/release"
)

// The regional floor at the console (#447 W7, spec §10.2; Paul's ruling 2):
// while a regional claim exists, a system channel whose current pointer
// names release.RegionalDomainsFloor or later is never moved to a release
// below it, or to one whose version does not parse, unless the operator
// passes --allow-below-regional-floor. A box below the floor serves a
// regional claim as nothing at all, so moving a channel below it stops
// serving every regional name on that channel's boxes.
//
// It sits at every door the rootfs floor sits on (rootfsfloor.go): the
// update door's preflight and promoteHostUpdate through systemFloorGate,
// and rollbackHostUpdate on the snapshot its target came from. Both judges
// decide on the one pointer read, so the ETag the publication is bound to
// covers both decisions. The override is signed onto the pointer and is
// part of an activation request's identity, as the rootfs one is; boxes
// do not read it.

// (#447 T10 R1 P1) A judgment that no regional claim exists is not bound
// by the pointer's ETag: a claim can appear while the pointer stands
// still. So the judgment that counts is made again under s.regionalMu,
// the mutex the placements PUT holds from its evidence to its claim write,
// and the pointer is written before the mutex is released
// (regionalFloorPublish). The PUT's barrier reads the system pointers
// under the same mutex (regionalChannelRefusal), so either the downgrade
// is published first and the PUT sees it, or the claim is written first
// and the judgment sees it. The console is one process per deployment, so
// an in-process mutex is the whole exclusion. regionalMu is taken last:
// no caller of regionalFloorPublish holds the app, host or plan locks, and
// nothing under it takes them.

// consoleRegionalFloorRefusal (RD-30) takes the channel, its current
// release, the floor and the target.
const consoleRegionalFloorRefusal = "%s runs %s. this deployment has a regional domain, so it must run %s or later. %s is not one. to move the channel there anyway, pass --allow-below-regional-floor"

// consoleRegionalFloorOverride (RD-31) takes the target, the floor and the
// channel.
const consoleRegionalFloorOverride = "moving to %s below %s on %s with --allow-below-regional-floor: servers on that channel cannot read regional domains and stop serving them"

// errRegionalFloorPromotion is a promotion the regional floor refused.
var errRegionalFloorPromotion = errors.New("regional floor")

type regionalFloorError struct{ msg string }

func (e regionalFloorError) Error() string { return e.msg }
func (e regionalFloorError) Unwrap() error { return errRegionalFloorPromotion }

// regionalFloorJudge refuses moving channel from cur to target where
// release.RegionalFloorAllows says no and a regional claim exists; allow
// is the operator's override, which is logged when it overrides.
//
// The claims are read only when the move crosses the floor (spec §11: an
// update that does not cross it reads none), through the claims listing:
// a listing error refuses, override or not, since the console cannot tell
// whether the move stops serving anything; and a claim the listing shows
// but nobody could read counts as regional, since it might be one.
func (s *Server) regionalFloorJudge(ctx context.Context, channel string, cur *release.SystemPointer, target string, allow bool) error {
	if release.RegionalFloorAllows(cur.Current.Version, target) {
		return nil
	}
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		return fmt.Errorf("regional floor: cannot list domain claims: %w", err)
	}
	regional := len(unread) > 0
	for _, c := range claims {
		if c.Regional() {
			regional = true
			break
		}
	}
	if !regional {
		return nil
	}
	floor := "v" + release.RegionalDomainsFloor.String()
	if allow {
		log.Printf("console: system: "+consoleRegionalFloorOverride, target, floor, channel)
		return nil
	}
	return regionalFloorError{msg: fmt.Sprintf(consoleRegionalFloorRefusal, channel, cur.Current.Version, floor, target)}
}

// regionalFloorHooks are test seams: beforeLock runs after every earlier
// judgment and reservation and before regionalMu is taken; locked runs
// under regionalMu after the judgment and before the publication.
type regionalFloorHooks struct {
	beforeLock, locked func()
}

// regionalFloorPublish runs publish, the conditional write of channel's
// pointer, under s.regionalMu, after judging the regional floor again on
// the pointer current returns (the one the write replaces; nil for none)
// moving to target. An earlier judgment (systemFloorGate, before any
// reservation) refuses early; this one is the one that binds. With allow
// nothing a new claim does changes the answer, so current is not called
// and the claims are not read again; nor are they when the move does not
// cross the floor (regionalFloorJudge reads none). Only the judgment and
// the write are under the mutex, never a download or a reservation.
func (s *Server) regionalFloorPublish(ctx context.Context, channel string, current func() (*release.SystemPointer, error), target string, allow bool, publish func() (*release.SystemPointer, error)) (*release.SystemPointer, error) {
	if hook := s.regionalFloorHooks.beforeLock; hook != nil {
		hook()
	}
	s.regionalMu.Lock()
	defer s.regionalMu.Unlock()
	if !allow {
		cur, err := current()
		if err != nil {
			return nil, err
		}
		if cur != nil {
			if err := s.regionalFloorJudge(ctx, channel, cur, target, false); err != nil {
				return nil, err
			}
		}
	}
	if hook := s.regionalFloorHooks.locked; hook != nil {
		hook()
	}
	return publish()
}

// judgedPointer is a regionalFloorPublish current for a pointer already
// read and bound by the publication's expected ETag.
func judgedPointer(p *release.SystemPointer) func() (*release.SystemPointer, error) {
	return func() (*release.SystemPointer, error) { return p, nil }
}
