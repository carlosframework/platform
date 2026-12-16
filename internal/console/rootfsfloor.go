package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

// The rootfs floor at the console (rootfs apps spec §5.6; Paul's ruling,
// Task 15 round 4): a channel whose current pointer names
// release.RootfsLifecycleFloor or later is never moved to a release below
// it, or to one whose version does not parse, unless the operator passes
// --allow-below-rootfs-floor. Every promotion that publishes a pointer
// (promoteHostUpdate, rollbackHostUpdate) asks systemFloorGate first,
// before any activation reservation exists, so no box is ever handed a
// pointer it would refuse and no reservation waits on one. The regional
// floor (regionalfloor.go) is judged on the same pointer read.

// consoleRootfsFloorRefusal (RFS-3-C30) takes the channel, its current
// release, the floor and the target.
const consoleRootfsFloorRefusal = "%s runs %s, so it takes only %s or later, the releases that run rootfs instances. %s is not one. to move it there anyway, pass --allow-below-rootfs-floor"

// consoleRootfsFloorOverride (RFS-3-C31) takes the target, the floor, the
// channel and the target again.
const consoleRootfsFloorOverride = "moving to %s below %s on %s with --allow-below-rootfs-floor: boxes on it may have rootfs instances that %s cannot run"

// errRootfsFloorPromotion is a promotion the rootfs floor refused.
var errRootfsFloorPromotion = errors.New("rootfs floor")

type rootfsFloorError struct{ msg string }

func (e rootfsFloorError) Error() string { return e.msg }
func (e rootfsFloorError) Unwrap() error { return errRootfsFloorPromotion }

// systemFloorGate refuses moving component/channel to target where any
// floor refuses it: the rootfs floor (rootfsFloorJudge, allowRootfs its
// override), the regional floor (regionalFloorJudge, allowRegional) and
// the fleet forward floor (fleetForwardFloorJudge, allowFleet), all judged
// on the ONE pointer read, so the ETag it returns covers exactly the state
// they decided on. A channel with no pointer yet has nothing for the
// rootfs and regional floors to protect; the fleet forward floor judges
// its first publication all the same (fleetfloor.go). A pointer that
// cannot be read refuses: the promotion cannot tell what it would replace.
//
// It returns the ETag of the pointer snapshot it judged ("" for none). A
// caller that goes on to publish passes it as the preparation's expected
// ETag, so the decision covers exactly the state the publication replaces:
// a channel that moved in between (say to the floor) fails the CAS, never
// takes a release nobody checked against it (whole-branch review P1-3).
func (s *Server) systemFloorGate(ctx context.Context, component, channel, target string, allowRootfs, allowRegional, allowFleet bool) (string, error) {
	_, etag, err := s.systemFloorSnapshot(ctx, component, channel, target, allowRootfs, allowRegional, allowFleet)
	return etag, err
}

// systemFloorSnapshot is systemFloorGate returning the judged pointer too
// (nil for none): promoteHostUpdate judges the fleet forward, replicas and
// regional floors on it again under fleetFloorMu, replicaFloorMu and
// regionalMu just before it publishes (fleetFloorPublish,
// replicaFloorPublish, regionalFloorPublish). The stateless replicas floor
// (replicaFloorJudge, no override) and the sign-in floor
// (signinChannelJudge, no override) judge both a pointer and a first
// publication.
func (s *Server) systemFloorSnapshot(ctx context.Context, component, channel, target string, allowRootfs, allowRegional, allowFleet bool) (*release.SystemPointer, string, error) {
	cur, etag, err := release.GetSystemPointer(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key).RootPublicKey(), component, channel)
	if errors.Is(err, os.ErrNotExist) {
		// A first publication: the rootfs and regional floors have nothing
		// to protect, the fleet forward floor still judges it (spec §9).
		if err := s.fleetForwardFloorJudge(ctx, channel, nil, target, allowFleet); err != nil {
			return nil, etag, err
		}
		if err := s.replicaFloorJudge(ctx, channel, nil, target); err != nil {
			return nil, etag, err
		}
		return nil, etag, s.signinChannelJudge(ctx, channel, target)
	}
	if err != nil {
		return nil, "", err
	}
	if err := rootfsFloorJudge(channel, cur, target, allowRootfs); err != nil {
		return cur, etag, err
	}
	if err := s.regionalFloorJudge(ctx, channel, cur, target, allowRegional); err != nil {
		return cur, etag, err
	}
	if err := s.fleetForwardFloorJudge(ctx, channel, cur, target, allowFleet); err != nil {
		return cur, etag, err
	}
	if err := s.replicaFloorJudge(ctx, channel, cur, target); err != nil {
		return cur, etag, err
	}
	// The sign-in floor's judge, early and unlocked, so a refused move
	// reserves no activation; fleetFloorPublish judges again under
	// signinFloorMu.
	return cur, etag, s.signinChannelJudge(ctx, channel, target)
}

// rootfsFloorJudge is the rootfs half of systemFloorGate's decision, on a
// pointer already read (rollbackHostUpdate judges the snapshot its target
// came from).
func rootfsFloorJudge(channel string, cur *release.SystemPointer, target string, allow bool) error {
	if release.RootfsFloorAllows(cur.Current.Version, target) {
		return nil
	}
	floor := "v" + release.RootfsLifecycleFloor.String()
	if allow {
		log.Printf("console: system: "+consoleRootfsFloorOverride, target, floor, channel, target)
		return nil
	}
	return rootfsFloorError{msg: fmt.Sprintf(consoleRootfsFloorRefusal, channel, cur.Current.Version, floor, target)}
}
