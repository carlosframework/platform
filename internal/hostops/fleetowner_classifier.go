package hostops

import (
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// isFleetOwnerShape routes a key to classifyFleetOwner: four segments,
// accounts/<x>/fleets/<y>. classifyFleetOwner then judges every part.
func isFleetOwnerShape(p []string) bool {
	return len(p) == 4 && p[0] == "accounts" && p[2] == "fleets"
}

// classifyFleetOwner admits the fleet owner record (rootfs apps Plan 4 D7,
// release.FleetOwnerKey): the console's record of which account owns a
// fleet, which a fleet box reads before it starts any rootfs app. The
// console only ever creates it, so the one admitted shape is a create-only
// Put (no ETag, no existing object) of exactly
// accounts/<acct>/fleets/<fleet>.json, whose body decodes strictly as a
// release.FleetOwner naming that same account and fleet. A record naming
// another account, a replacement, and every delete are refused: no fleet
// removal door exists yet, and the change that adds one reviews its own
// Delete arm.
func classifyFleetOwner(t MutationTarget) (Classification, error) {
	p := strings.Split(t.Key, "/")
	if !isFleetOwnerShape(p) {
		return Classification{}, fmt.Errorf("%w: %s", ErrUnclassified, t.Key)
	}
	acct := p[1]
	fleet, ok := strings.CutSuffix(p[3], ".json")
	if !ok || !controlname.ValidAccount(acct) || !registry.ValidTunnelName(fleet) || t.Key != release.FleetOwnerKey(acct, fleet) {
		return Classification{}, fmt.Errorf("%w: %s", ErrUnclassified, t.Key)
	}
	if t.Method != "Put" || t.ETag != "" || len(t.Before) != 0 {
		return Classification{}, fmt.Errorf("%w: %s is create-only", ErrUnclassified, t.Key)
	}
	var rec release.FleetOwner
	if err := strictJSON(t.After, &rec); err != nil {
		return Classification{}, fmt.Errorf("%w: %s: %v", ErrUnclassified, t.Key, err)
	}
	if rec.Account != acct || rec.Fleet != fleet {
		return Classification{}, fmt.Errorf("%w: %s: the record names another account or fleet", ErrUnclassified, t.Key)
	}
	return Classification{Family: "fleet-owner", NonApp: "the console's record of which account owns a fleet; holds no app record"}, nil
}
