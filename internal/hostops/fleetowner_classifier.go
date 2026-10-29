package hostops

import (
	"fmt"
	"regexp"
	"slices"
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
// fleet, which a fleet box reads before it starts any rootfs app. Two shapes
// are admitted, both Puts of exactly accounts/<acct>/fleets/<fleet>.json
// whose body decodes strictly as a release.FleetOwner naming that same
// account and fleet:
//
//   - a create (no ETag, no existing object);
//   - the fleet secrets key append (spec §5.1, plan ruling R-4): an If-Match
//     Put over an existing record that also decodes strictly and names the
//     same account and fleet, where the new body keeps created_at and keeps
//     the old secrets_key_fps as its prefix, adding at least one
//     fingerprint at the end.
//
// Every fingerprint listed is "sha256:" and 64 lowercase hex characters,
// listed once. A record naming another account, any other replacement (a
// fingerprint removed, replaced or reordered, created_at moved), and every
// delete are refused: no fleet removal door exists yet, and the change that
// adds one reviews its own Delete arm.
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
	if t.Method != "Put" {
		return Classification{}, fmt.Errorf("%w: %s refuses deletes", ErrUnclassified, t.Key)
	}
	create := t.ETag == "" && len(t.Before) == 0
	update := t.ETag != "" && len(t.Before) != 0
	if !create && !update {
		return Classification{}, fmt.Errorf("%w: %s is a create or a key append", ErrUnclassified, t.Key)
	}
	rec, err := fleetOwnerBody(t.Key, t.After, acct, fleet)
	if err != nil {
		return Classification{}, err
	}
	if update {
		old, err := fleetOwnerBody(t.Key, t.Before, acct, fleet)
		if err != nil {
			return Classification{}, err
		}
		if !fleetOwnerKeyAppend(old, rec) {
			return Classification{}, fmt.Errorf("%w: %s: an update may only append secrets key fingerprints", ErrUnclassified, t.Key)
		}
	}
	return Classification{Family: "fleet-owner", NonApp: "the console's record of which account owns a fleet; holds no app record"}, nil
}

// fleetOwnerFPRe is a secrets key fingerprint as appconfig.KeyFingerprint
// renders it.
var fleetOwnerFPRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// fleetOwnerBody decodes one owner record strictly and checks it names acct
// and fleet and lists well-formed fingerprints, each once.
func fleetOwnerBody(key string, b []byte, acct, fleet string) (release.FleetOwner, error) {
	var rec release.FleetOwner
	if err := strictJSON(b, &rec); err != nil {
		return rec, fmt.Errorf("%w: %s: %v", ErrUnclassified, key, err)
	}
	if rec.Account != acct || rec.Fleet != fleet {
		return rec, fmt.Errorf("%w: %s: the record names another account or fleet", ErrUnclassified, key)
	}
	seen := make(map[string]bool, len(rec.SecretsKeyFPs))
	for _, fp := range rec.SecretsKeyFPs {
		if !fleetOwnerFPRe.MatchString(fp) || seen[fp] {
			return rec, fmt.Errorf("%w: %s: a secrets key fingerprint is malformed or listed twice", ErrUnclassified, key)
		}
		seen[fp] = true
	}
	return rec, nil
}

// fleetOwnerKeyAppend reports whether next is old with one or more
// fingerprints appended and nothing else changed.
func fleetOwnerKeyAppend(old, next release.FleetOwner) bool {
	if next.CreatedAt != old.CreatedAt || len(next.SecretsKeyFPs) <= len(old.SecretsKeyFPs) {
		return false
	}
	return slices.Equal(next.SecretsKeyFPs[:len(old.SecretsKeyFPs)], old.SecretsKeyFPs)
}
