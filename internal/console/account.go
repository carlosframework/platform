// Account identity: minted here, written to the bucket, materialized by the
// registry. The console is where an account is born — the id is a random
// 40-bit integer, not a row number — because identity has to survive a
// registry rebuild and be identical on every box in a deployment. See
// docs/superpowers/specs/2026-08-02-multi-account-design.md §1.
package console

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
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

// accountSqid is the account's public identity: the FROZEN encoder over its
// id (internal/domains). Wrapped here so every mint in the console goes
// through one place — the encoding is what every platform domain and every
// bucket key embeds, and it can never be recomputed differently.
func accountSqid(id int64) string { return domains.Sqid(id) }

// AccountManifestKey is where an account's identity lives in the bucket. The
// sqid is in the PATH as well as the body so the agent can list accounts
// without opening every object.
func AccountManifestKey(sqid string) string { return "accounts/" + sqid + "/account.json" }

// accountManifest is the wire shape at that key. The agent's reconcile pass
// materializes exactly this and assigns nothing.
type accountManifest struct {
	ID        int64     `json:"id"`
	Sqid      string    `json:"sqid"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// WriteAccountManifest publishes an account into the deployment bucket — the
// one place account identity crosses from the console to every box. The
// registry only ever reads this; it never assigns an id of its own, which is
// what makes the identity survive a registry rebuild.
//
// Overwrite-safe (read etag, put, one retry), the same shape the fleet
// snapshot publisher uses: the store's Put is CAS-only, so a rename racing
// another of the owner's own tabs must retry rather than fail.
func WriteAccountManifest(ctx context.Context, s release.Store, id int64, sqid, name string, created time.Time) error {
	body, err := json.Marshal(accountManifest{
		ID: id, Sqid: sqid, Name: name, CreatedAt: created.UTC(),
	})
	if err != nil {
		return err
	}
	key := AccountManifestKey(sqid)
	put := func() error {
		etag := ""
		if _, cur, err := s.Get(ctx, key); err == nil {
			etag = cur
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_, err := s.Put(ctx, key, body, etag)
		return err
	}
	if err := put(); errors.Is(err, release.ErrCASConflict) {
		return put() // one retry on a lost race; a second loss surfaces
	} else if err != nil {
		return err
	}
	return nil
}
