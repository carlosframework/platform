package hostactors

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"math"

	"github.com/carlosframework/platform/internal/release"
)

// CensusKeyBinding is approved by the root enrollment coordinator after its
// authenticated box session supplies a proof of possession. It is not an
// unauthenticated enrollment request or a console-generated box report.
type CensusKeyBinding struct {
	Bucket     string            `json:"bucket"`
	Box        string            `json:"box"`
	Enrollment string            `json:"enrollment"`
	PublicKey  ed25519.PublicKey `json:"public_key"`
}

func (d Directory) BindCensusKey(ctx context.Context, signer release.Signer, before Observed, binding CensusKeyBinding, proof []byte) (Observed, error) {
	b, ok := before.Roster.Boxes[binding.Box]
	if !ok || binding.Bucket != d.Bucket || binding.Enrollment != b.Enrollment || len(binding.PublicKey) != ed25519.PublicKeySize || before.ETag == "" || before.Roster.Revision == math.MaxUint64 {
		return Observed{}, ErrRoster
	}
	raw, err := json.Marshal(binding)
	if err != nil {
		return Observed{}, err
	}
	if !ed25519.Verify(binding.PublicKey, raw, proof) {
		return Observed{}, ErrRoster
	}
	if len(b.CensusPublicKey) != 0 {
		if bytes.Equal(b.CensusPublicKey, binding.PublicKey) {
			return before, nil
		}
		return Observed{}, ErrRoster
	}
	// One write-once extension to an existing enrollment. Ordinary Replace
	// continues to reject changes to this field, including deletion/rotation.
	next := Clone(before.Roster)
	b.CensusPublicKey = append(ed25519.PublicKey(nil), binding.PublicKey...)
	next.Boxes[binding.Box] = b
	next.Revision++
	if err = next.Validate(d.Bucket); err != nil {
		return Observed{}, err
	}
	wire, err := release.SignRootEnvelope(signer, next)
	if err != nil {
		return Observed{}, err
	}
	tag, err := d.Store.Put(ctx, Key, wire, before.ETag)
	if err != nil {
		return Observed{}, err
	}
	return Observed{Roster: next, ETag: tag}, nil
}
