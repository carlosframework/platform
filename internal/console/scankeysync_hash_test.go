package console

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
)

func TestScanSecretHashIgnoresSealedTo(t *testing.T) {
	a := appconfig.Var{Kind: "secret", Envelope: "ZW52ZWxvcGU="}
	b := a
	b.SealedTo = "sha256:abc"
	if scanSecretHash(a) == "" || scanSecretHash(a) != scanSecretHash(b) {
		t.Fatalf("hash differs with SealedTo: %q vs %q", scanSecretHash(a), scanSecretHash(b))
	}
	// A var with no SealedTo hashes as it did before the field existed, so
	// deliveries already recorded are not re-sent.
	old, _ := json.Marshal(struct {
		Kind     string `json:"kind"`
		Value    string `json:"value,omitempty"`
		Envelope string `json:"envelope,omitempty"`
	}{Kind: a.Kind, Envelope: a.Envelope})
	sum := sha256.Sum256(old)
	if got := scanSecretHash(a); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %q, want the pre-SealedTo hash %q", got, hex.EncodeToString(sum[:]))
	}
}
