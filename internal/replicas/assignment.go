package replicas

import "encoding/json"

// Assignment is the requested placement of one instance's copies.
type Assignment struct {
	Revision uint64   `json:"revision,omitempty"`
	Desired  int      `json:"desired,omitempty"`
	Boxes    []string `json:"boxes,omitempty"`
	Retiring []string `json:"retiring,omitempty"`
	// Unknown members survive ordinary record edits. Ambiguous wire shapes
	// retain their original JSON so decoding never repairs them into authority.
	extra   map[string]json.RawMessage
	invalid json.RawMessage
}

// Expect identifies the lifetime and revisions an assignment edit observed.
type Expect struct {
	Incarnation string `json:"incarnation,omitempty"`
	Region      string `json:"region,omitempty"`
	Revision    uint64 `json:"revision,omitempty"`
	RecordSeq   uint64 `json:"record_seq,omitempty"`
}
