package edgesfile

import (
	"bytes"
	"encoding/json"
)

// AdmissionFields leaves malformed additions available to the serving
// projection without discarding a file needed to diagnose a lease holder.
type AdmissionFields struct {
	BoxRole  json.RawMessage `json:"box_role,omitempty"`
	Admitted json.RawMessage `json:"admitted,omitempty"`
	Drained  json.RawMessage `json:"drained,omitempty"`
}

func admissionField[T any](raw json.RawMessage, dst *T) bool {
	return len(raw) == 0 || (!bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && json.Unmarshal(raw, dst) == nil)
}
func (f AdmissionFields) HomeEligible() bool {
	role, admitted, drained := "serve", true, false
	if len(f.BoxRole) > 0 || len(f.Admitted) > 0 {
		if len(f.BoxRole) == 0 || len(f.Admitted) == 0 || len(f.Drained) == 0 {
			return false
		}
	}
	return admissionField(f.BoxRole, &role) && admissionField(f.Admitted, &admitted) && admissionField(f.Drained, &drained) && role == "serve" && admitted && !drained
}

// FleetServing reads a file's "fleet_serving" (hub HA spec §3.3): the hub
// says it while it serves fleet names, booting included. True only for a
// JSON true; absent, null, false or any other value is false.
func FleetServing(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("true"))
}

// ClaimEligible is a home entry's service eligibility on a file f whose
// dial address is addr (hub HA spec §3.3). A fleet entry ("fleet": true, a
// name the hub serves through a fleet's or a link's channel) needs the
// file's fleet_serving and an address, not its tenant admission, so a
// booting hub's fleet names stay eligible. Every other entry needs
// HomeEligible and an address. The edge's fold and the home election both
// ask it, so the two cannot disagree.
func (f AdmissionFields) ClaimEligible(fleet, fleetServing bool, addr string) bool {
	if addr == "" {
		return false
	}
	if fleet {
		return fleetServing
	}
	return f.HomeEligible()
}
