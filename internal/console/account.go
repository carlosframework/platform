// Account identity: minted here, written to the bucket, materialized by the
// registry. The console is where an account is born — the id is a random
// 40-bit integer, not a row number — because identity has to survive a
// registry rebuild and be identical on every box in a deployment. See
// docs/superpowers/specs/2026-08-02-multi-account-design.md §1.
package console

import (
	"crypto/rand"
	"encoding/binary"
)

// accountIDBits is the width of a minted account id. 40 bits is ~1.1e12
// values: with the ~thousands of accounts a deployment plausibly holds, a
// collision is negligible, while the sqid stays short enough to live
// comfortably in a hostname label.
const accountIDBits = 40

// NewAccountID mints an account id: 40 random bits, never 0 and never 1 (id 1
// is the built-in ops account on every deployment, pinned by registry
// migration). Randomness is not just uniqueness — it makes sqids
// non-enumerable, so nobody can walk bab, bac, bad to discover who else is on
// a deployment.
//
// crypto/rand.Read cannot fail on any platform this runs on (Go 1.24 made it
// infallible); a defensive retry loop would be untestable dead code, so a
// draw of 0 or 1 simply redraws.
func NewAccountID() int64 {
	for {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			continue
		}
		id := int64(binary.BigEndian.Uint64(b[:]) & ((1 << accountIDBits) - 1))
		if id > 1 {
			return id
		}
	}
}
