// The cross-account domain claim (Task 17a, spec §4a) — added after review
// found a CRITICAL cross-tenant sending path in Task 17.
//
// SES identities are per-AWS-ACCOUNT, not per-tenant: a domain any CARLOS
// account has verified is verified GLOBALLY at SES. Before this file
// existed, EnsureDomain computed §4's IAM policy from a domain set that was
// never checked for ownership — a second account could call EnsureDomain on
// a domain the first account already controlled, obtain the SAME identity
// ARN with no proof of its own, and Enable would build it a policy granting
// ses:SendRawEmail with ses:FromAddress at that domain. Both of §4's rails
// (verified-only ARNs, From-address-must-match-a-granted-domain) held
// perfectly and the tenant boundary still fell, because both are computed
// downstream of a domain set nothing ever gated on ownership.
//
// The fix mirrors internal/domains/claims.go's discipline rather than
// inventing a second pattern: a create-only bucket key whose WRITE is the
// uniqueness check. domains.AttachClaim gates hostnames the same way, at
// the SAME key regardless of which account or app is asking, so two
// accounts racing for one host cannot both win — there is only ever one
// object to Put. This claim key is deliberately GLOBAL for the identical
// reason: keying it under an account prefix (accounts/<sqid>/email/...,
// the shape DomainKey already uses for the per-account identity record)
// would let every account hold its OWN claim on the same domain, and the
// whole point of this file is that they cannot.
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// domainClaimsPrefix is where every email domain claim lives — a namespace
// distinct from DomainsPrefix (which is per-account) precisely because this
// one is not.
const domainClaimsPrefix = "email/domain-claims/"

func domainClaimKey(domain string) string { return domainClaimsPrefix + domain + ".json" }

// DomainClaim is the wire shape at domainClaimKey(Domain) — the global
// record of which account claimed a sending domain first. Exported (unlike
// the rest of this file) so ListDomainClaims can hand it to a caller
// outside this package — I2's operator-visibility fix: until an
// operator-facing CLI/console verb is built on top of this (filed, not
// built here), this listing is the ONLY way to see or diagnose a claim
// that isn't the caller's own, short of a direct bucket read — which
// CLAUDE.md's operate-via-API rule treats as a product gap to close, not a
// workaround to reach for.
type DomainClaim struct {
	Schema  int    `json:"schema"` // 1
	Domain  string `json:"domain"`
	Account string `json:"account"`
	// App is the app that FIRST claimed the domain — attribution for the
	// orphan-claim sweep in Teardown (I1 round 2), and nothing else. It is
	// omitempty for wire-additivity: a claim written before this field
	// existed has none, and a legacy orphan with an empty App simply never
	// matches any real Teardown call (ValidApp requires a non-empty app),
	// which is the safe direction — unsweepable rather than swept by the
	// wrong caller.
	App       string    `json:"app,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ErrDomainClaimed is returned by EnsureDomain when the domain's global
// claim is held by a DIFFERENT account. Deliberately neutral — it never
// names the holder, so a caller cannot use this door as a cross-account
// oracle for who owns a domain they do not. The caller's OWN account
// holding the claim is never this error; see claimDomain.
var ErrDomainClaimed = errors.New("mail: domain is claimed")

// getDomainClaim reads domain's claim. A not-yet-claimed domain returns
// (nil, nil), matching GetDomain's convention rather than propagating
// os.ErrNotExist to every caller.
func getDomainClaim(ctx context.Context, s release.Store, domain string) (*DomainClaim, error) {
	c, _, err := getDomainClaimETag(ctx, s, domain)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return c, err
}

func getDomainClaimETag(ctx context.Context, s release.Store, domain string) (*DomainClaim, string, error) {
	raw, etag, err := s.Get(ctx, domainClaimKey(domain))
	if err != nil {
		return nil, "", err
	}
	var c DomainClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, "", fmt.Errorf("mail: domain claim %s: %w", domain, err)
	}
	// A schema newer than this binary understands is refused rather than
	// silently truncated by json.Unmarshal — domains.getClaimETag's
	// precedent for the same reason.
	if c.Schema > 1 {
		return nil, "", fmt.Errorf("mail: domain claim %s: schema %d is newer than this binary understands — upgrade carlos", domain, c.Schema)
	}
	return &c, etag, nil
}

// claimDomain is the gate: it must run, and succeed, before EnsureIdentity
// ever does. The bucket key is the cross-account uniqueness check, exactly
// as domains.AttachClaim's key is for hostnames — two accounts racing to
// claim one domain cannot both win, because there is only ever one object
// at domainClaimKey(domain) to Put.
//
// Same account re-claiming is idempotent success (a re-run of EnsureDomain
// by its own owner must never be refused by the gate it itself holds), and
// deliberately does NOT rewrite App on that no-op path — App records only
// who FIRST claimed the domain, for the orphan sweep's attribution (I1
// round 2), not who most recently retried it. Any other account gets
// ErrDomainClaimed, with no identity ever minted and no domain record ever
// written — the refusal happens before either exists.
func claimDomain(ctx context.Context, s release.Store, domain, acct, app string, now time.Time) error {
	body, err := json.Marshal(DomainClaim{Schema: 1, Domain: domain, Account: acct, App: app, CreatedAt: now})
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		cur, _, err := getDomainClaimETag(ctx, s, domain)
		if errors.Is(err, os.ErrNotExist) {
			if _, err := s.Put(ctx, domainClaimKey(domain), body, ""); err == nil {
				return nil
			} else if errors.Is(err, release.ErrCASConflict) && attempt == 0 {
				continue // lost the create race — re-read and judge the winner
			} else {
				return err
			}
		} else if err != nil {
			return err
		}
		if cur.Account != acct {
			return ErrDomainClaimed
		}
		return nil // already ours: idempotent no-op
	}
}

// releaseDomainClaim removes domain's claim, but only when it is held by
// acct — the same owner-gated neutrality domains.DetachClaim observes, so
// this can never be used to discover or disturb another account's claim.
// A claim already absent is a quiet no-op: release, like the claim itself,
// is idempotent.
//
// Callers: only ever the two CONDITIONS below, never a third. Releasing
// outside them would let a stranger claim a domain still backed by a live
// record.
//
//   - right after the identity/DNS for the LAST referring app is torn down
//     (the shared resource is gone by then, so releasing first is safe) —
//     detachDomainApp, shared by Teardown and RemoveDomain;
//   - for a claim this account holds with NO backing record at all
//     (reachable when EnsureDomain fails after claiming but before ever
//     writing a record) — Teardown's orphan-claim reconciliation pass, and
//     RemoveDomain's removeOrphanedClaim for the same state named one
//     domain at a time.
//
// It was ONLY Teardown until `carlos email domains rm` (RemoveDomain) was
// built, and that was the defect: Teardown is reached solely by
// PERMANENTLY DELETING an app, so a domain claimed by the wrong app stayed
// unavailable to every other account — its rightful owner included — for
// the life of the deployment.
func releaseDomainClaim(ctx context.Context, s release.Store, domain, acct string) error {
	cur, err := getDomainClaim(ctx, s, domain)
	if err != nil {
		return err
	}
	if cur == nil || cur.Account != acct {
		return nil
	}
	return s.Delete(ctx, domainClaimKey(domain))
}

// ListDomainClaims returns every valid domain claim in the bucket — global,
// not scoped to any one account, mirroring domains.ListClaims. This is I2's
// fix (review follow-up): before this existed, there was no way to see or
// diagnose a claim that was not the caller's own short of reading the
// bucket directly, which CLAUDE.md's operate-via-API rule treats as a
// product gap to close rather than a workaround to reach for. It is also
// what makes Teardown's orphan-claim reconciliation possible at all — that
// pass has no other way to enumerate an account's claims.
//
// An unparseable or newer-schema object is logged and skipped, the same
// discipline domains.ListClaims applies — one bad claim must never take
// the whole listing down.
//
// The RELEASE half of the door this was written for now exists — `carlos
// email domains rm` (RemoveDomain), which frees a claim without deleting
// the app that holds it. A READ verb, listing claims an operator does not
// hold, is still owed: this function remains the read path such a door
// would call, and nothing but Teardown's own sweep calls it yet.
func ListDomainClaims(ctx context.Context, s release.Store) ([]DomainClaim, error) {
	keys, err := s.List(ctx, domainClaimsPrefix)
	if err != nil {
		return nil, fmt.Errorf("mail: list domain claims: %w", err)
	}
	var claims []DomainClaim
	for _, key := range keys {
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("mail: domain claim %s: %v", key, err)
			continue
		}
		var c DomainClaim
		if err := json.Unmarshal(raw, &c); err != nil {
			log.Printf("mail: domain claim %s: unparseable: %v", key, err)
			continue
		}
		if c.Schema > 1 {
			log.Printf("mail: domain claim %s: schema %d is newer than this binary understands, skipping", key, c.Schema)
			continue
		}
		claims = append(claims, c)
	}
	return claims, nil
}
