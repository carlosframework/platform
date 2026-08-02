package console

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// MaterializeAccounts teaches the console about accounts it did not mint.
//
// The bucket is the control plane, and the console is NOT the only minter:
// `carlos accounts create` writes accounts/<sqid>/account.json and a registry
// row without ever opening this database — deliberately, because the carlos
// binary has no business inside console state. The consequence, before this,
// was a console that would refuse `member -add … <sqid>` for an account that
// demonstrably exists on the very box that created it. The agent's reconcile
// pass (internal/domains §1) already materializes exactly these manifests into
// the registry; this is the same pass for the console's own tables, reading
// the same objects through the same key parser.
//
// The id in the manifest is TAKEN AS GIVEN. Nothing here ever mints or
// reassigns one: the id is what the sqid encodes, the sqid is in every
// platform domain and every bucket key, and inventing one would re-home an
// account's whole world. A manifest that disagrees with itself — path sqid,
// body sqid and Sqid(id) must all be the same string — is corruption, not a
// new account, and is skipped loudly.
//
// INSERT-only: an account the console already knows keeps its row, name and
// members. Returns how many were newly materialized.
//
// Best-effort by design. A nil store (no CARLOS_DEPLOYMENT_BUCKET/DIR on this
// box) and a failed listing are both "nothing to catch up on", not errors: an
// unreachable bucket must never be what stops an operator removing a
// membership, which is the emergency this whole verb family exists for.
func MaterializeAccounts(ctx context.Context, s release.Store, st *Store) (int, error) {
	if s == nil {
		return 0, nil
	}
	keys, err := s.List(ctx, "accounts/")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, key := range keys {
		sqid, ok := domains.AccountManifestSqid(key)
		if !ok {
			continue
		}
		// Cheap short-circuit, and the reason a steady-state pass does no
		// writes and no object reads at all: the console usually already knows
		// every account, AND somebody owns it.
		//
		// "and somebody owns it" is not belt-and-braces — it is the upgrade path
		// for a live failure. The flagship materialized kass's and keymail's
		// accounts with a console that had no notion of a manifest owner, so
		// their rows exist with no members and the operator could not open
		// either. Short-circuiting on existence alone would leave exactly those
		// two accounts stranded forever, and fix only accounts created after the
		// deploy.
		existing, err := st.AccountBySqid(sqid)
		if err != nil {
			return n, err
		}
		if existing != nil {
			owned, err := st.HasOwner(existing.ID)
			if err != nil {
				return n, err
			}
			if owned {
				continue
			}
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("console: skipping %s: read failed: %v", key, err)
			continue
		}
		var m accountManifest
		if err := json.Unmarshal(body, &m); err != nil || m.ID <= 0 || m.Sqid == "" {
			log.Printf("console: skipping %s: malformed account manifest: %v", key, err)
			continue
		}
		if m.Sqid != sqid || domains.Sqid(m.ID) != sqid {
			log.Printf("console: skipping %s: sqid %q/%q is not Sqid(%d)=%q — that is corruption, "+
				"not a new account", key, sqid, m.Sqid, m.ID, domains.Sqid(m.ID))
			continue
		}
		created := m.CreatedAt
		if created.IsZero() {
			created = time.Now()
		}
		if existing == nil {
			added, err := st.EnsureAccount(m.ID, m.Sqid, m.Name, created)
			if err != nil {
				return n, err
			}
			if !added {
				// The sqid was free but the id was not: some other row already
				// holds it. Loud, because two accounts cannot share an id and one
				// of these two is wrong.
				log.Printf("console: did not materialize %s: account id %d is already taken here", key, m.ID)
				continue
			}
			log.Printf("console: materialized account %s (%s) from the bucket", m.Sqid, m.Name)
			n++
		}
		materializeOwner(st, key, m, created)
	}
	return n, nil
}

// materializeOwner turns the manifest's `owner` into the account's first owner
// membership — the console half of the fix for `carlos accounts create` making
// unreachable accounts (see Store.AdoptManifestOwner for the production
// failure this comes from).
//
// Identity and authority stay SEPARATE decisions, which is why this runs after
// the account row rather than inside EnsureAccount: an old manifest with no
// owner materializes exactly as it always did, and a manifest with an owner
// keymail could never authenticate still yields a perfectly good account. One
// unusable string must not hide an account from the console entirely.
//
// Best-effort and never fatal, like the rest of this pass: an account that
// materialized but could not be given its owner is recoverable with `console
// member -add`, whereas a console that refuses to boot is not.
func materializeOwner(st *Store, key string, m accountManifest, created time.Time) {
	owner := domains.NormalizeAddress(m.Owner)
	if owner == "" {
		return // ownerless by design: every manifest written before the field existed
	}
	if !domains.ValidAddress(owner) {
		log.Printf("console: %s names owner %q, which is not a keymail address — "+
			"materializing the account without it; give it one with `console member -add <address> %s -role owner`",
			key, m.Owner, m.Sqid)
		return
	}
	adopted, err := st.AdoptManifestOwner(m.ID, owner, created)
	if err != nil {
		log.Printf("console: could not adopt %s as owner of %s: %v", owner, m.Sqid, err)
		return
	}
	if adopted {
		log.Printf("console: %s is the owner of %s (%s), from the account manifest", owner, m.Sqid, m.Name)
	}
}

// materializeQuietly is the call site every entry point actually wants: catch
// up if we can, log and carry on if we cannot. Separated from
// MaterializeAccounts so the failure policy lives in ONE place rather than
// being re-decided by the server, the member verb and whatever comes next.
func materializeQuietly(ctx context.Context, s release.Store, st *Store) {
	if _, err := MaterializeAccounts(ctx, s, st); err != nil {
		log.Printf("console: could not materialize accounts from the bucket: %v", err)
	}
}
