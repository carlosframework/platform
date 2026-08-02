package console

import (
	"context"
	"encoding/json"
	"log"
	"strings"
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
		// writes at all: the console usually already knows every account.
		if a, err := st.AccountBySqid(sqid); err != nil {
			return n, err
		} else if a != nil {
			continue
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
		// The manifest's owner, when it names one, becomes the account's first
		// membership. This is what makes `carlos accounts create -owner <addr>`
		// (and a logged-in CLI's create) reach the console at all: without it
		// the account materializes with no members, and an account with no
		// members is one nobody can open — the exact failure this pass used to
		// leave behind. Only on the FIRST materialization, and only for an
		// address the sign-in form would accept: a typo'd owner is a grant
		// nobody could ever claim, and inventing it would just be a stranded
		// row with a confusing name on it.
		if m.Owner != "" {
			if !ValidAddress(m.Owner) {
				log.Printf("console: account %s names owner %q, which is not a keymail address — "+
					"nobody could sign in as it, so no membership was created. Fix it with: "+
					"console member -add <address> %s -role owner", m.Sqid, m.Owner, m.Sqid)
			} else if err := st.AddMember(m.ID, strings.ToLower(m.Owner), RoleOwner, created); err != nil {
				// Loud but not fatal: the account itself materialized, and an
				// operator can still add the owner box-side. Failing the whole
				// pass here would hide every other account behind one bad row.
				log.Printf("console: account %s materialized but its owner %s could not be recorded: %v — "+
					"add them with: console member -add %s %s -role owner", m.Sqid, m.Owner, err, m.Owner, m.Sqid)
			}
		}
		log.Printf("console: materialized account %s (%s) from the bucket", m.Sqid, m.Name)
		n++
	}
	return n, nil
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
