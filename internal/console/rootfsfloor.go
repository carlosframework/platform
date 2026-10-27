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
// (promoteHostUpdate, rollbackHostUpdate) asks rootfsFloorGate first,
// before any activation reservation exists, so no box is ever handed a
// pointer it would refuse and no reservation waits on one.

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

// rootfsFloorGate refuses moving component/channel to target while the
// channel's current pointer is at or above the floor and target is below
// it or does not parse; allow is the operator's override, which is logged.
// A channel with no pointer yet has nothing to protect. A pointer that
// cannot be read refuses: the promotion cannot tell what it would replace.
//
// It returns the ETag of the pointer snapshot it judged ("" for none). A
// caller that goes on to publish passes it as the preparation's expected
// ETag, so the decision covers exactly the state the publication replaces:
// a channel that moved in between (say to the floor) fails the CAS, never
// takes a release nobody checked against it (whole-branch review P1-3).
func (s *Server) rootfsFloorGate(ctx context.Context, component, channel, target string, allow bool) (string, error) {
	cur, etag, err := release.GetSystemPointer(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key).RootPublicKey(), component, channel)
	if errors.Is(err, os.ErrNotExist) {
		return etag, nil
	}
	if err != nil {
		return "", err
	}
	return etag, rootfsFloorJudge(channel, cur, target, allow)
}

// rootfsFloorJudge is rootfsFloorGate's decision on a pointer already read
// (rollbackHostUpdate judges the snapshot its target came from).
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
