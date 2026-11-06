package demobuild

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"

	"github.com/carlosframework/platform/internal/demo"
)

// Retirement is console authority to stop and purge one permanently reserved
// host. It has no expiry: an offline assigned box must still consume it.
type Retirement struct {
	Reason    string          `json:"reason,omitempty"`
	Demo      demo.Descriptor `json:"demo"`
	Account   string          `json:"account"`
	App       string          `json:"app"`
	Fleet     string          `json:"fleet"`
	Box       string          `json:"box"`
	Tombstone int64           `json:"tombstone"`
	Jobs      []string        `json:"jobs"`
}

const retirementDomain = "carlos-demo-retirement-v1\x00"

func (r Retirement) valid() bool {
	if demo.ValidateBinding(r.Demo, r.Account, r.App, r.Demo.Host, r.Demo.Lifetime, r.Fleet) != nil || r.Tombstone <= 0 || (r.Reason != "" && r.Reason != "expired" && r.Reason != "operator" && r.Reason != "claimed") || (r.Reason != "operator" && r.Reason != "claimed" && r.Tombstone < r.Demo.ExpiresAt) || len(r.Jobs) > 61 {
		return false
	}
	for _, id := range r.Jobs {
		if !ValidJobID(id) {
			return false
		}
	}
	return true
}
func SignRetirement(key ed25519.PrivateKey, r Retirement) ([]byte, error) {
	if len(key) != ed25519.PrivateKeySize || !r.valid() {
		return nil, ErrJob
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	p := base64.StdEncoding.EncodeToString(b)
	return json.Marshal(signedJob{Payload: p, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(retirementDomain+p)))})
}
func VerifyRetirement(key ed25519.PublicKey, wire []byte) (Retirement, error) {
	var e signedJob
	var r Retirement
	if len(key) != ed25519.PublicKeySize || len(wire) > MaxJobWire || strictJobJSON(wire, &e) != nil {
		return r, ErrJob
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(e.Sig)
	if err != nil || !ed25519.Verify(key, []byte(retirementDomain+e.Payload), sig) {
		return r, ErrJob
	}
	b, err := base64.StdEncoding.Strict().DecodeString(e.Payload)
	if err != nil || strictJobJSON(b, &r) != nil || !r.valid() {
		return Retirement{}, ErrJob
	}
	return r, nil
}
