package console

import (
	"errors"

	"github.com/carlosframework/platform/internal/identity"
)

// The console's one identity contract (H4-M11).
//
// The contract itself lives in internal/identity, shared with cmd/console
// and account minting. An identity is an address in canonical form: trimmed,
// printable ASCII only, ASCII letters lower-cased, <local>@<host>. Keymail's
// mailbox names are already lowercase ASCII; the host half is its
// KEYMAIL_HOST setting, which must therefore be lowercase ASCII too.
//
// Both sides of every identity decision go through it:
//
//   - PROOF sites (Keymail sign-in, step-up, demo-claim proof) REFUSE an
//     address that is not already canonical. They never lower-case what an
//     identity provider vouched for: the provider vouched for that string, not
//     for a neighbour of it.
//   - GRANT sites (operator allowlists, invites, `console member`, `console
//     grant`, account materialisation) and typed front doors (email sign-in)
//     canonicalise what an operator or person typed, and refuse what cannot
//     be canonical.
//   - CHECK sites then compare with ==. Both sides are canonical by
//     construction, so exact equality is the right test and no fold is ever
//     needed.
//   - STORED principals (operator rows, owners, memberships, the By of a
//     record) are matched exactly and never re-canonicalised: a legacy row
//     such as Sam@... is that principal, not its lower-case twin. Readers that
//     turn stored rows into recipients skip a non-canonical one.
//
// Never Unicode folding or Unicode lower-casing. strings.EqualFold makes
// U+017F (ſ) equal "s", and strings.ToLower maps U+212A (Kelvin sign) to an
// ASCII "k": either turns a different identity into this one. Refusing
// non-ASCII outright means no such character ever reaches a comparison.
// identity_guard_test.go parses the console, cmd/console and account
// minting and fails on any case fold outside the functions it lists as not
// identity decisions.

// canonicalIdentity is the shared contract's Canonical (internal/identity),
// under the name the console's grant sites use.
func canonicalIdentity(raw string) (string, bool) { return identity.Canonical(raw) }

// isCanonicalIdentity is the shared contract's IsCanonical: whether a is
// ALREADY canonical. Proof sites refuse, and stored-principal readers skip,
// an address that is not; neither ever rewrites it.
func isCanonicalIdentity(a string) bool { return identity.IsCanonical(a) }

// errNonCanonicalOwner refuses a mint for a stored principal that is not
// canonical: a legacy session or token from before the contract.
var errNonCanonicalOwner = errors.New("the owner is not a canonical identity")

// identityListed reports whether addr (a principal's canonical address) is on
// an operator-configured allowlist. Each entry is canonicalised the same way
// the principal's address was; an entry that cannot be canonical matches
// nobody. Exact equality after that, never a fold.
func identityListed(list []string, addr string) bool {
	for _, entry := range list {
		if c, ok := canonicalIdentity(entry); ok && c == addr {
			return true
		}
	}
	return false
}
