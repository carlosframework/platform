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
		// writes and no object reads at all: the console usually already knows
		// every account.
		//
		// This is ALSO the security boundary for the owner field, so it must
		// stay an unconditional "already known, stop here". See materializeOwner
		// for why an account the console has seen before is never revisited.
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
		// A retired account stays retired. Without this, deletion would be a
		// lie that lasts until the next console start: this pass would find the
		// manifest, see no local row, and re-create the account together with
		// the owner membership the manifest names — which after an ownership
		// transfer is not even the person who deleted it.
		if m.Deleted() {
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
		// ONLY here — on the pass that created the row, never on a later one.
		materializeOwner(st, key, m, created)
	}
	return n, nil
}

// materializeOwner turns the manifest's `owner` into the account's first owner
// membership — the console half of the fix for `carlos accounts create` making
// unreachable accounts (see Store.AdoptManifestOwner for the production failure
// this comes from).
//
// IT RUNS EXACTLY ONCE PER ACCOUNT: on the pass that first creates the console's
// row, and never again. That is the whole security argument for the field, and
// it is deliberately structural rather than a check inside this function.
//
// The reason is that the manifest is NOT write-once. MintAccount claims the
// object with a create-only Put, but that is a convention of one code path, not
// a property of the object: release.Store.Put takes its ifMatch from the caller,
// the deployment bucket has no Object Lock, and the host IAM role holds
// unconditional s3:PutObject across the bucket with nothing excluding
// accounts/*/account.json. Anyone who can write to the bucket can rewrite a live
// account's manifest.
//
// If adoption happened on any pass, that rewrite would BE an authority grant:
// name yourself owner of a vacant account, wait for the next console start or
// `console member` invocation — both run this pass — and you own a live account
// and everything deployed in it. That is a real widening of the trust model, not
// something bucket write access already implied: forging a channel pointer needs
// CARLOS_RELEASE_KEY, which most bucket-writers do not hold, and this path needs
// no key at all. AdoptManifestOwner's transactional vacancy check does not cover
// it either — it is TOCTOU-safe, but the account was LEGITIMATELY vacant and it
// is the manifest that changed afterwards.
//
// Adopting only at birth is safe precisely because `-owner` is now REQUIRED on
// `carlos accounts create`: manifests are born carrying their owner, so there is
// no legitimate case of one arriving later.
//
// THE TRADE-OFF, stated plainly: an owner added to a manifest AFTER the account
// first materialized is deliberately NOT adopted, however well-meant the edit.
// Editing the bucket is not how you grant console authority; `console member
// -add <address> <sqid> -role owner` is, and it is box-side for exactly this
// reason. The same applies to an account that materialized ownerless from a
// pre-`owner` manifest — it stays ownerless until an operator says otherwise.
//
// Identity and authority stay SEPARATE decisions, which is why this runs after
// the account row rather than inside EnsureAccount: a manifest with an owner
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
