package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
)

type ClaimRoleAssembly struct {
	Manager              *cgroup.Manager
	Journal              *hostbox.LaunchJournal
	Inventory            *hostbox.StopInventoryDB
	ManagedRoots         map[string]string
	Identity             hostbox.IdentityProvider
	BootID, ControllerID string
}

func claimContainmentName(target hostguard.FenceTarget) string {
	identity := struct {
		Host, Incarnation                 string
		Stamp, Session                    uint64
		Box, Enrollment, Boot, Controller string
	}{target.Host, target.Incarnation, target.Stamp, target.Session, target.Box, target.Enrollment, target.BootID, target.ControllerID}
	raw, _ := json.Marshal(identity)
	sum := sha256.Sum256(raw)
	return "claim-" + hex.EncodeToString(sum[:24]) + ".local"
}

// launchTarget binds the observed session to this controller's verified tuple.
func (a *ClaimRoleAssembly) launchTarget(ctx context.Context, o hostclaim.Observed) (hostguard.FenceTarget, error) {
	if a == nil || a.BootID == "" || a.ControllerID == "" || o.Claim == nil || o.Claim.Holder == nil {
		return hostguard.FenceTarget{}, hostwrite.ErrUnavailable
	}
	actor, err := a.Identity.Verify(ctx)
	if err != nil {
		return hostguard.FenceTarget{}, err
	}
	h := o.Claim.Holder
	return hostguard.FenceTarget{Region: actor.Region, Host: o.Host, Incarnation: h.Incarnation, Stamp: h.Stamp, Session: h.Session, Op: o.Claim.Op.ID, Phase: o.Claim.Op.Phase, Box: actor.Box, Enrollment: actor.Enrollment, BootID: a.BootID, ControllerID: a.ControllerID, ClaimETag: o.ETag, DirectoryRevision: strconv.FormatUint(actor.Revision, 10)}, nil
}
