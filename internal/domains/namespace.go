package domains

// Account namespace claims: account subdomains (spec
// docs/superpowers/specs/2026-11-11-account-subdomains-design.md §4.1-4.2).
// An account that holds the name N has its apps served at
// <app>.N.<apps-domain> beside <app>.<sqid>.<apps-domain>. The record is a
// Claim at ClaimKey("*.N.<apps-domain>") with AccountNamespace set and
// nothing else, so the bucket key is the uniqueness gate exactly as it is for
// the instance catch-all on the same parent.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// SubdomainRefusal says why a name cannot be an account's subdomain. The
// values are internal codes the console maps to approved copy; they are
// never shown as they are. "" means allowed.
type SubdomainRefusal string

const (
	// SubdomainShape: not one DNS label in the account-name shape, or an
	// "xn--" style label (hyphens in positions 3 and 4).
	SubdomainShape SubdomainRefusal = "shape"
	// SubdomainSqidShaped: a short frozen-alphabet word that the sqid
	// minter could hand to a future account (spec §4.2 rule 2).
	SubdomainSqidShaped SubdomainRefusal = "sqid_shaped"
	// SubdomainReserved: in ReservedSqids (spec §4.2 rule 3).
	SubdomainReserved SubdomainRefusal = "reserved"
	// SubdomainHeld: a sqid an account holds, live or deleted (rule 1), or
	// a name another account holds. Answered by the console, which can read
	// accounts.
	SubdomainHeld SubdomainRefusal = "held"
	// SubdomainUnreadable: a read the decision needs failed; retryable.
	SubdomainUnreadable SubdomainRefusal = "unreadable"
	// SubdomainInfrastructure: the deployment stands on the name (rule 4).
	SubdomainInfrastructure SubdomainRefusal = "infrastructure"
	// SubdomainOccupied: another account already has something there
	// (rule 5), or the key holds a claim of another kind.
	SubdomainOccupied SubdomainRefusal = "occupied"
	// SubdomainAccountHasOne: the account already holds a name.
	SubdomainAccountHasOne SubdomainRefusal = "account_has_one"
	// SubdomainRolledBack: the assignment door's re-read found a conflict
	// after its write and removed its own claim again.
	SubdomainRolledBack SubdomainRefusal = "rolled_back"
	// SubdomainRetiredCooldown: another account removed the name less than
	// NamespaceCooldown ago (spec §4.3, rev 4).
	SubdomainRetiredCooldown SubdomainRefusal = "retired_cooldown"
)

// sqidShapedFloor is the length from which a frozen-alphabet word is allowed
// as a name: a 7-letter sqid needs an account id past 23⁶ − 529, about 148
// million accounts (spec §4.2 rule 2).
const sqidShapedFloor = 7

// subdomainLabelOK is the name shape: one DNS label in the account-name
// shape (accountNameRe), refusing "xn--" style labels, which IDNA reserves.
func subdomainLabelOK(name string) bool {
	if !accountNameRe.MatchString(name) {
		return false
	}
	return !(len(name) >= 4 && name[2] == '-' && name[3] == '-')
}

// NormalizeSubdomain trims and lowercases raw and reports whether the result
// has the name shape. It says nothing about whether the name is allowed
// (SubdomainRuleRefusal) or free.
func NormalizeSubdomain(raw string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if !subdomainLabelOK(name) {
		return "", false
	}
	return name, true
}

// SubdomainRuleRefusal applies the rules of spec §4.2 that need no store: the
// shape, the reserved labels and the sqid-shaped floor. It expects a
// normalised name (an unnormalised one is refused for shape). "" means these
// rules allow it; the console still checks held sqids, the deployment's own
// hosts and what already lives under the name.
func SubdomainRuleRefusal(name string) SubdomainRefusal {
	switch {
	case !subdomainLabelOK(name):
		return SubdomainShape
	case IsReservedSqid(name):
		return SubdomainReserved
	case ValidSqid(name) && len(name) < sqidShapedFloor:
		return SubdomainSqidShaped
	}
	return ""
}

// NamespaceHost is the claim host of name's account namespace under
// appsDomain: "*.<name>.<appsDomain>".
func NamespaceHost(name, appsDomain string) string {
	return "*." + name + "." + appsDomain
}

// ParseNamespaceHost is NamespaceHost's inverse: it reports whether host is
// "*.<name>.<appsDomain>" with name one label in the name shape, and returns
// name. Matching is exact (claim hosts are stored normalised), so an instance
// catch-all deeper under the apps domain ("*.team.bdq.<appsDomain>") or an
// ordinary host is not a namespace host.
func ParseNamespaceHost(host, appsDomain string) (name string, ok bool) {
	if appsDomain == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(host, "*.")
	if !ok {
		return "", false
	}
	name, ok = strings.CutSuffix(rest, "."+appsDomain)
	if !ok || !subdomainLabelOK(name) {
		return "", false
	}
	return name, true
}

// AttachAccountNamespace writes name's namespace claim for account,
// create-only by key, and answers the ETag of its write, which a caller that
// may have to undo the write conditions the undo on (DetachAccountNamespaceAt).
// created is false with a nil error (and no ETag) when the key already holds
// a claim of any kind (this account's namespace, active or retired, another
// account's, or an instance catch-all on the same parent): the caller reads
// the key to tell those apart. A lost create race answers the same way.
//
// Only the name's shape is checked here. The rules of spec §4.2 are the
// console door's (SubdomainRuleRefusal and the store reads it adds).
//
// Not wrapped in release.WithAppMutation, unlike the claim writers in
// claims.go: the record is account-level and names no app, the host-claim
// mutation boundary refuses an empty app (hostops app_mutation_runner,
// mutation_classifier), and the console door refuses while host claims are
// on. The same holds for every namespace writer below.
func AttachAccountNamespace(ctx context.Context, s release.Store, name, appsDomain, account, createdAt, createdBy string) (etag string, created bool, err error) {
	host, err := namespaceHostChecked(name, appsDomain, account)
	if err != nil {
		return "", false, err
	}
	rev, err := newNamespaceRevision()
	if err != nil {
		return "", false, err
	}
	body, err := json.Marshal(Claim{
		Schema: 1, Host: host, Account: account,
		CreatedAt: createdAt, CreatedBy: createdBy, AccountNamespace: true, Revision: rev,
	})
	if err != nil {
		return "", false, err
	}
	if _, _, err := getClaimETag(ctx, s, host); err == nil {
		return "", false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	etag, err = s.Put(ctx, ClaimKey(host), body, "")
	if errors.Is(err, release.ErrCASConflict) {
		return "", false, nil // lost a create race: the key is someone's now
	} else if err != nil {
		return "", false, err
	}
	return etag, true, nil
}

// DetachAccountNamespaceAt deletes name's namespace claim only when it is
// still account's namespace claim and its ETag is etag: the set door's
// rollback of its own fresh create, conditioned on the ETag that create
// answered. Remove never deletes (it retires, RetireAccountNamespace). The delete is release.DeleteIfMatch, so a claim
// replaced between the read here and the delete is not removed either. Any
// other claim at the key (an instance catch-all), a changed or an absent one
// answers removed=false. A store that cannot delete conditionally refuses
// (release.ErrConditionalDeleteUnsupported): never an unconditional delete.
//
// Not wrapped in release.WithAppMutation, for the reason
// AttachAccountNamespace gives.
func DetachAccountNamespaceAt(ctx context.Context, s release.Store, name, appsDomain, account, etag string) (bool, error) {
	host, err := namespaceHostChecked(name, appsDomain, account)
	if err != nil {
		return false, err
	}
	cur, curETag, err := getClaimETag(ctx, s, host)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if curETag != etag || cur.Account != account || !cur.AccountNamespace {
		return false, nil
	}
	err = release.DeleteIfMatch(ctx, s, ClaimKey(host), etag)
	if errors.Is(err, release.ErrCASConflict) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// namespaceHostChecked is NamespaceHost for the two writers, refusing what no
// door should hand them: a name not in the name shape, an apps domain that is
// not a hostname, or an account that is not a bucket account segment.
func namespaceHostChecked(name, appsDomain, account string) (string, error) {
	if !subdomainLabelOK(name) {
		return "", fmt.Errorf("domains: account namespace %q: not a valid name", name)
	}
	if !validHostShape(appsDomain) {
		return "", fmt.Errorf("domains: account namespace %q: apps domain %q is not a hostname", name, appsDomain)
	}
	if !release.ValidAccount(account) {
		return "", fmt.Errorf("domains: account namespace %q: account %q is not valid", name, account)
	}
	return NamespaceHost(name, appsDomain), nil
}

// NamespaceCooldown is how long a retired name stays out of every other
// account's reach (spec §4.3, rev 4): a create its old holder started before
// the removal lands within one request (the console reads a body within 5
// minutes), so after the hour the occupancy walk sees it, and boxes have
// dropped the old rows, before the name can change hands.
const NamespaceCooldown = time.Hour

// ErrNamespaceCooling is ReplaceRetiredAccountNamespace's refusal of a
// retired claim whose cooldown has not run.
var ErrNamespaceCooling = errors.New("domains: account namespace: retired less than NamespaceCooldown ago")

// RetiredNamespace is a retired namespace claim: the account that held the
// name and when it removed it.
type RetiredNamespace struct {
	Account   string
	RetiredAt time.Time
}

// AvailableAt is when another account may take the name.
func (r RetiredNamespace) AvailableAt() time.Time { return r.RetiredAt.Add(NamespaceCooldown) }

// RetireAccountNamespace stamps name's namespace claim retired at retiredAt
// and answers the ETag of that write. It writes only when the claim is still
// account's active namespace claim, one AccountNamespaces trusts, at etag,
// the revision the caller read and judged; the write is conditional on that
// revision too. Anything else at the key, a changed or an absent claim
// answers retired=false. The claim stays at its key: nothing deletes a
// retired claim but an operator's direct bucket write. The set door's
// rollback of an unretire or a replace retires through this too, at its
// own write's ETag and the door's now, so the cooldown restarts.
func RetireAccountNamespace(ctx context.Context, s release.Store, name, appsDomain, account, etag string, retiredAt time.Time) (newETag string, retired bool, err error) {
	host, err := namespaceHostChecked(name, appsDomain, account)
	if err != nil {
		return "", false, err
	}
	cur, ok, err := namespaceAt(ctx, s, host, etag)
	if err != nil || !ok || cur.Account != account || cur.RetiredAt != "" || !trustedNamespace(*cur, name, appsDomain) {
		return "", false, err
	}
	next := *cur
	next.RetiredAt = retiredAt.UTC().Format(time.RFC3339)
	return putNamespace(ctx, s, host, next, etag)
}

// UnretireAccountNamespace clears the retirement of name's namespace claim
// for the account that retired it, and answers the ETag of that write: the
// same account may set its name again at once (spec §4.3). It writes only
// when the claim at etag is account's retired namespace claim
// (RetiredAccountNamespaces trusts it), conditional on that revision;
// anything else answers unretired=false.
//
// The claim is stamped with now and createdBy as a fresh set is, saying who
// set the name last. Its Revision is fresh (putNamespace), so even an
// unretire in the same second by the same operator never writes the bytes,
// and so the ETag, of an earlier revision back.
func UnretireAccountNamespace(ctx context.Context, s release.Store, name, appsDomain, account, etag string, now time.Time, createdBy string) (newETag string, unretired bool, err error) {
	host, err := namespaceHostChecked(name, appsDomain, account)
	if err != nil {
		return "", false, err
	}
	cur, ok, err := namespaceAt(ctx, s, host, etag)
	if err != nil || !ok || cur.Account != account {
		return "", false, err
	}
	if _, ok := retiredNamespace(*cur, name, appsDomain); !ok {
		return "", false, nil
	}
	next := *cur
	next.RetiredAt = ""
	next.CreatedAt, next.CreatedBy = now.UTC().Format(time.RFC3339), createdBy
	return putNamespace(ctx, s, host, next, etag)
}

// ReplaceRetiredAccountNamespace gives name to account in place of another
// account's retired namespace claim, and answers the ETag of that write. It
// writes only when the claim at etag is a retired namespace claim
// (RetiredAccountNamespaces trusts it) of another account, conditional on
// that revision, and only from NamespaceCooldown after its RetiredAt:
// earlier is ErrNamespaceCooling, nothing written. Anything else at the key
// answers replaced=false. The new claim is a fresh one, as
// AttachAccountNamespace writes it; nothing of the old holder's survives.
func ReplaceRetiredAccountNamespace(ctx context.Context, s release.Store, name, appsDomain, account, etag string, now time.Time, createdBy string) (newETag string, replaced bool, err error) {
	host, err := namespaceHostChecked(name, appsDomain, account)
	if err != nil {
		return "", false, err
	}
	cur, ok, err := namespaceAt(ctx, s, host, etag)
	if err != nil || !ok || cur.Account == account {
		return "", false, err
	}
	r, ok := retiredNamespace(*cur, name, appsDomain)
	if !ok {
		return "", false, nil
	}
	if now.Before(r.AvailableAt()) {
		return "", false, ErrNamespaceCooling
	}
	return putNamespace(ctx, s, host, Claim{
		Schema: 1, Host: host, Account: account,
		CreatedAt: now.UTC().Format(time.RFC3339), CreatedBy: createdBy, AccountNamespace: true,
	}, etag)
}

// namespaceAt reads the namespace claim at host when its ETag is etag: ok is
// false with a nil error when the key is empty, holds another revision or a
// claim that is not an AccountNamespace one.
func namespaceAt(ctx context.Context, s release.Store, host, etag string) (*Claim, bool, error) {
	cur, curETag, err := getClaimETag(ctx, s, host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if curETag != etag || !cur.AccountNamespace {
		return nil, false, nil
	}
	return cur, true, nil
}

// putNamespace writes c at host conditional on etag, with a fresh
// Revision: a lost CAS answers written=false with a nil error.
func putNamespace(ctx context.Context, s release.Store, host string, c Claim, etag string) (string, bool, error) {
	rev, err := newNamespaceRevision()
	if err != nil {
		return "", false, err
	}
	c.Revision = rev
	body, err := json.Marshal(c)
	if err != nil {
		return "", false, err
	}
	newETag, err := s.Put(ctx, ClaimKey(host), body, etag)
	if errors.Is(err, release.ErrCASConflict) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return newETag, true, nil
}

// newNamespaceRevision is a fresh Claim.Revision: 128 random bits, hex.
func newNamespaceRevision() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("domains: account namespace revision: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// AccountNamespaces folds claims into the namespaces in force under
// appsDomain: byName maps a name to its account's sqid, byAccount a sqid to
// its name. Only claims trustedNamespace accepts count, and of those only
// the ones not retired (RetiredAt unset): a retired name serves nothing and
// is nobody's (RetiredAccountNamespaces lists those).
//
// The door leaves an account at most one name. Should a store-mode write
// leave it two, byName keeps both and byAccount keeps the lexically first,
// so every reader picks the same one whatever order the claims came in.
func AccountNamespaces(claims []Claim, appsDomain string) (byName, byAccount map[string]string) {
	byName = map[string]string{}
	byAccount = map[string]string{}
	for _, c := range claims {
		if c.RetiredAt != "" {
			continue
		}
		name, ok := ParseNamespaceHost(c.Host, appsDomain)
		if !ok || !trustedNamespace(c, name, appsDomain) {
			continue
		}
		byName[name] = c.Account
		if cur, ok := byAccount[c.Account]; !ok || name < cur {
			byAccount[c.Account] = name
		}
	}
	return byName, byAccount
}

// RetiredAccountNamespaces is the retired namespace claims among claims, by
// name: the ones trustedNamespace accepts whose RetiredAt is set and is an
// RFC 3339 time. A retired claim whose RetiredAt does not parse is neither
// in force nor retired: a reader that must know (the console) counts it as
// unread.
func RetiredAccountNamespaces(claims []Claim, appsDomain string) map[string]RetiredNamespace {
	out := map[string]RetiredNamespace{}
	for _, c := range claims {
		name, ok := ParseNamespaceHost(c.Host, appsDomain)
		if !ok {
			continue
		}
		if r, ok := retiredNamespace(c, name, appsDomain); ok {
			out[name] = r
		}
	}
	return out
}

// retiredNamespace is c as a retired namespace claim for name.
func retiredNamespace(c Claim, name, appsDomain string) (RetiredNamespace, bool) {
	if c.RetiredAt == "" || !trustedNamespace(c, name, appsDomain) {
		return RetiredNamespace{}, false
	}
	at, err := time.Parse(time.RFC3339, c.RetiredAt)
	if err != nil {
		return RetiredNamespace{}, false
	}
	return RetiredNamespace{Account: c.Account, RetiredAt: at.UTC()}, true
}

// trustedNamespace reports whether c is a namespace claim for name every
// reader may trust, retired or not: AccountNamespace set, verified (not
// Pending), at name's namespace host under appsDomain, naming a valid
// account and carrying nothing a namespace claim never has (an App, Route,
// Wildcard, Catchall, Paths, Instances or Placements: no door writes such a
// claim, so it is not trusted to be one). A name SubdomainRuleRefusal
// refuses (a bad shape, a reserved label, a sqid-shaped word shorter than
// the floor) is not trusted either: the console door never assigns one, so
// a claim at *.bdq.<apps> or *.www.<apps> is a direct bucket write, and
// honouring it would serve another account's apps inside bdq's own sqid
// namespace, or under a platform label.
func trustedNamespace(c Claim, name, appsDomain string) bool {
	if !c.AccountNamespace || c.Pending || !namespaceOnly(c) || !release.ValidAccount(c.Account) {
		return false
	}
	if got, ok := ParseNamespaceHost(c.Host, appsDomain); !ok || got != name {
		return false
	}
	return SubdomainRuleRefusal(name) == ""
}

// namespaceOnly reports whether c carries nothing but the namespace.
func namespaceOnly(c Claim) bool {
	return c.App == "" && c.Route == "" && !c.Wildcard && !c.Catchall &&
		len(c.Paths) == 0 && !c.Instances && len(c.Placements) == 0
}
