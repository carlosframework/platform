package secretstatus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/secretseal"
)

// fleetOwner is release.FleetOwner's fields, decoded here so this package
// does not import internal/release (the code-health release-importers
// ratchet). Every field is kept, not just SecretsKeyFPs, so a record with
// a mistyped field fails to parse exactly as it would as a
// release.FleetOwner. TestFleetKeyFPsIsReadOnly writes its records with
// release.FleetOwner, so a renamed JSON field fails there.
type fleetOwner struct {
	Fleet         string   `json:"fleet"`
	Account       string   `json:"account"`
	CreatedAt     int64    `json:"created_at,omitempty"`
	SecretsKeyFPs []string `json:"secrets_key_fps,omitempty"`
}

// FleetKeyFPs reads every fleet owner record in st
// (accounts/<account>/fleets/<fleet>.json, release.FleetOwnerKey) and
// returns the well-formed fingerprints in their SecretsKeyFPs. That list
// is the append-only registration history, which also keeps a key whose
// registration never committed, so a match says only that a fingerprint is
// in the history, never that a fleet holds the key.
//
// It only lists and reads, and it credits only a record the console would
// have written there (Server.recordFleetKeyFP): the account and fleet in
// its key pass their shape checks before anything reads it, and the record
// names that same account and fleet. A record under a name that fails
// them is a NotRead naming nothing, and is never read. One that cannot be
// read or parsed, or that names another account or fleet, is a NotRead
// naming it by account and fleet. A failed listing is a *ListError.
func FleetKeyFPs(ctx context.Context, st Store) (map[string]bool, []NotRead, error) {
	const prefix = "accounts/"
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, nil, &ListError{Folder: prefix, Err: err}
	}
	slices.Sort(keys)
	fps := map[string]bool{}
	unread := []NotRead{}
	for _, key := range keys {
		p := strings.Split(key, "/")
		if len(p) != 4 || p[0] != "accounts" || p[1] == "" || p[2] != "fleets" || !strings.HasSuffix(p[3], ".json") {
			continue
		}
		acct, fleet := p[1], strings.TrimSuffix(p[3], ".json")
		if !controlname.ValidAccount(acct) || !registry.ValidTunnelName(fleet) {
			unread = append(unread, NotRead{Reason: ReasonFleetRecord})
			continue
		}
		body, _, err := st.Get(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			continue // removed since the listing
		}
		var rec fleetOwner
		if err == nil {
			err = json.Unmarshal(body, &rec)
		}
		if err != nil || rec.Account != acct || rec.Fleet != fleet {
			unread = append(unread, NotRead{What: acct + "/" + fleet, Reason: ReasonFleetRecord})
			continue
		}
		for _, fp := range rec.SecretsKeyFPs {
			if secretseal.ValidFingerprint(fp) {
				fps[fp] = true
			}
		}
	}
	return fps, unread, nil
}
