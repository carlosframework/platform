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
