package democlaim

import "github.com/carlosframework/platform/internal/demobuild"

const (
	BoxClaimsPath        = "/api/box/demo-claims/"
	SnapshotSHA256Header = "Carlos-Demo-Claim-SHA256"
	SnapshotBytesHeader  = "Carlos-Demo-Claim-Bytes"
)

// BoxPath accepts only an operation ID and one fixed protocol verb.
func BoxPath(id, verb string) (string, error) {
	if !demobuild.ValidJobID(id) || (verb != "pickup" && verb != "snapshot" && verb != "ack") {
		return "", ErrWork
	}
	return BoxClaimsPath + id + "/" + verb, nil
}

// Pickup returns 200 with the same signed Work. A superseded,
// aborted or committed action is refused, never refreshed into authority.
type PickupRequest struct {
	Action     string `json:"action"`
	Generation uint64 `json:"generation"`
}

type PickupResponse struct {
	Work []byte `json:"work"`
	// RollbackProven is required for abort. It never permits resuming an
	// expired source and does not override an independent retirement.
	RollbackProven bool `json:"rollbackProven,omitempty"`
}

// Ack returns 204 only after recording completion of this exact action.
// Snapshot returns 204 only after checking its digest and byte count and
// storing the raw application/vnd.sqlite3 body. Neither response commits a claim.
type AckRequest struct {
	Action     string `json:"action"`
	Generation uint64 `json:"generation"`
}
