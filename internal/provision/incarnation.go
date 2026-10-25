package provision

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/maintenanceguard"
)

// ErrMalformedIncarnation is Incarnation refusing a legacy identity whose
// account, app or host is not well formed.
var ErrMalformedIncarnation = errors.New("provision: malformed incarnation identity")

// Incarnation is an instance record's identity: what db forward and carlos
// run requests carry, and what the console and the box each compute and
// must agree on. A record with a zero CreatedAt (written before CreatedAt
// existed) gets the domain-separated legacy identity; any other gets
// maintenanceguard.RecordIdentity. It moved here from hostclaim in claims
// cleanup R1 with its bytes unchanged (incarnation_golden_test.go).
func Incarnation(account, app, host string, created time.Time) (string, error) {
	if created.IsZero() {
		if !controlname.ValidAccount(account) || !controlname.ValidApp(app) || !controlname.ValidHostShape(host) {
			return "", ErrMalformedIncarnation
		}
		sum := sha256.Sum256([]byte("carlos-legacy-incarnation-v1\x00" + account + "\x00" + app + "\x00" + host))
		return hex.EncodeToString(sum[:]), nil
	}
	return maintenanceguard.RecordIdentity(account, app, host, created)
}
