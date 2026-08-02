// Account identity is minted HERE, into the bucket, because the bucket is the
// control plane: the console mints from the web surface, `carlos accounts
// create` mints from a box with no console at all, and both must land on the
// same allocator. The registry and the console DB only ever materialize what
// the bucket says (Reconcile §1, console.MaterializeAccounts) — neither of
// them assigns.
package domains

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// AccountManifest is the wire shape at accounts/<sqid>/account.json — the one
// place account identity crosses between the console, the CLI and every box.
// The sqid is in the PATH as well as the body so a reader can list accounts
// without opening every object; the two must always agree, and both must equal
// Sqid(id).
type AccountManifest struct {
	ID   int64  `json:"id"`
	Sqid string `json:"sqid"`
	Name string `json:"name"`
	// Owner is the keymail address that owns the account, as named at
	// creation. Optional: every manifest written before this field existed
	// has none, and an account with no owner in the bucket is exactly what it
	// was before — unclaimed, and administrable only box-side. The console's
	// materialization pass turns a named owner into the account's first
	// membership.
	Owner     string    `json:"owner,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// AccountManifestKey is where an account's identity lives in the bucket.
func AccountManifestKey(sqid string) string { return "accounts/" + sqid + "/account.json" }

// ReservedAccountID is the built-in ops account, pinned on every deployment
// (console or not) so every app always has an account. Nothing else may ever
// hold it, which is why minting starts at 2.
const ReservedAccountID = 1

// mintAttempts bounds the create-only retry loop. A handful of losses means
// another minter is genuinely racing us; a store that conflicts forever is a
// broken deployment, and spinning on it hides that.
const mintAttempts = 5

// NextAccountID is the id a new account should take: one past the highest any
// manifest in the bucket claims, never 0 and never 1 (ops).
//
// Sequential, not random, and the reason is the sqid. The encoder is base-23
// over a 3-character floor, so a 40-bit random id encodes to NINE characters —
// kass.nyfbskdye.oncarlos.com — a hostname nobody can read out over a phone,
// type without a typo, or recognise as theirs. Sequential ids give bab, bac,
// bad…, and length grows one character per 23x accounts, so a deployment is
// years of growth away from a four-character sqid.
//
// This costs nothing in durability, which is the property the multi-account
// spec exists for. The bug that made randomness look load-bearing was the
// REGISTRY assigning ids in bucket-listing order, so a rebuild — or a second
// box listing in a different order — silently re-homed every platform domain.
// Durability comes from "minted once, recorded in the bucket manifest,
// materialized-never-assigned", and that is unchanged: sequential ids are
// exactly as durable as random ones.
//
// It buys nothing in secrecy either, and the old comments claiming otherwise
// were wrong. Sqids appear in platform hostnames, and every certificate issued
// for one is published in Certificate Transparency logs within seconds —
// crt.sh will list them for anybody who asks. A sqid was never secret, so
// making it unguessable protected nothing. Account existence is hidden where
// it can actually be hidden: the console answers a non-member with the same
// 404 a nonexistent page gets.
//
// A manifest that disagrees with itself still CONSUMES its id here (unlike
// materialization, which skips it): handing that id to somebody else would put
// two objects on one identity, which is the single thing this scheme exists to
// prevent.
func NextAccountID(ctx context.Context, s release.Store) (int64, error) {
	keys, err := s.List(ctx, "accounts/")
	if err != nil {
		return 0, fmt.Errorf("domains: list accounts: %w", err)
	}
	max := int64(ReservedAccountID)
	for _, key := range keys {
		if _, ok := AccountManifestSqid(key); !ok {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			// Unreadable is not "free": an id we cannot see is an id we must
			// not reuse, so a read failure fails the mint rather than risking
			// a collision.
			return 0, fmt.Errorf("domains: read %s: %w", key, err)
		}
		var m AccountManifest
		if err := json.Unmarshal(body, &m); err != nil {
			continue // unparseable: claims no id we can honour
		}
		if m.ID > max {
			max = m.ID
		}
	}
	return max + 1, nil
}

// MintAccount allocates the next free account id and publishes its manifest,
// returning the id and its frozen sqid.
//
// The listing NextAccountID does is not a lock, so the write is CREATE-ONLY
// (ifMatch ""): two boxes minting at the same moment both pick the same
// integer, and exactly one Put wins. The loser re-lists and takes the next id
// rather than overwriting — an overwrite would erase a live account's identity
// and re-home every platform domain it owns.
//
// The manifest lands BEFORE any local row exists, everywhere this is called,
// and that ordering is deliberate: a local row whose manifest never landed is
// an account that vanishes on the next rebuild, while a manifest with no local
// row is materialized back on the next pass.
func MintAccount(ctx context.Context, s release.Store, name string, created time.Time) (int64, string, error) {
	return MintAccountOwned(ctx, s, name, "", created)
}

// MintAccountOwned is MintAccount that also records WHO the account belongs
// to, in the manifest, where every box can see it.
//
// The owner has to travel with the identity rather than living only in the
// minter's local database, because the minter is frequently not the console:
// `carlos accounts create` writes the bucket and the registry and never opens
// console state at all. Before this, an account minted from the command line
// arrived at the console with no members, so the operator who created it could
// not open it — the account existed, held apps, and was unreachable. The
// console's materialization pass reads this field and makes that address the
// first owner.
//
// An empty owner stays legal and means exactly what it did before: nobody is
// claimed, and no membership is invented for the account. Every manifest
// written before this field existed is in that state.
func MintAccountOwned(ctx context.Context, s release.Store, name, owner string, created time.Time) (int64, string, error) {
	for attempt := 0; attempt < mintAttempts; attempt++ {
		id, err := NextAccountID(ctx, s)
		if err != nil {
			return 0, "", err
		}
		sqid := Sqid(id)
		body, err := json.Marshal(AccountManifest{ID: id, Sqid: sqid, Name: name, Owner: owner, CreatedAt: created.UTC()})
		if err != nil {
			return 0, "", err
		}
		_, err = s.Put(ctx, AccountManifestKey(sqid), body, "")
		if err == nil {
			return id, sqid, nil
		}
		if !errors.Is(err, release.ErrCASConflict) {
			return 0, "", fmt.Errorf("domains: write account manifest: %w", err)
		}
		// Somebody else took this id between our listing and our write. Re-list
		// and try the next one.
	}
	return 0, "", fmt.Errorf("domains: could not mint an account id in %d attempts — "+
		"another minter keeps taking the next free id, or the deployment bucket is rejecting "+
		"create-only writes", mintAttempts)
}
