// Global hostname claims — the desired-state object behind attaching an
// extra hostname to a route (#151). A claim lives at ClaimKey(host), the
// SAME key regardless of which account or app is asking, so the bucket key
// itself is the cross-account uniqueness gate: two accounts racing for the
// same host cannot both win, because there is only ever one object to Put.
// Later tasks derive registry rows from these claims; nothing here talks to
// the registry.
package domains

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// ClaimsPrefix is where every hostname claim lives.
const ClaimsPrefix = "domains/"

// ClaimKey is the bucket key for host's claim.
func ClaimKey(host string) string { return ClaimsPrefix + host + ".json" }

// Claim is the wire shape at ClaimKey(Host) — the global record of who owns
// an extra hostname attached to a route. Route is omitempty because a claim
// can exist ahead of the route it will back (reserved but not yet wired);
// CreatedBy is omitempty because a claim minted by a box-side process, not a
// human door, has no operator to name.
type Claim struct {
	Schema    int    `json:"schema"` // 1
	Host      string `json:"host"`
	Account   string `json:"account"`
	App       string `json:"app"`
	Route     string `json:"route,omitempty"`
	CreatedAt string `json:"created_at"`
	CreatedBy string `json:"created_by,omitempty"`
	// Wildcard and Catchall are the woodstar-carloku branch's two claim
	// capabilities (its migration spec §4-5 gives them meaning; nothing in
	// this package acts on either). They are deliberately orthogonal:
	// Wildcard opts the domain into a delegated-ACME wildcard cert (one
	// *.<host> cert covering named aliases, no per-host CT-logged certs);
	// Catchall derives the *.<host> catch-all alias entry to the primary
	// route, and the attach surface refuses it without Wildcard (a
	// catch-all nobody can serve TLS for is a config error, not a state).
	// Both are declared here so a converge rewrite by this binary
	// round-trips them instead of stripping fields it doesn't know — the
	// additive-wire rule applied to writers, not just readers. Converge
	// preserves only DECLARED fields (json.Unmarshal drops unknown ones),
	// which is exactly why any future claim field must be added here in
	// the same change that first writes it.
	Wildcard bool `json:"wildcard,omitempty"`
	Catchall bool `json:"catchall,omitempty"`
	// Paths splits this hostname's traffic by leading URL segment: a bare
	// first segment ("paulca", never "/paulca") mapped to the HOSTNAME of the
	// route that serves it. Absent or empty means this host routes by
	// hostname alone — the behaviour of every host today, and the reason this
	// field is additive in the strongest sense: no row, no map, no change.
	//
	// This is a THIRD claim capability alongside Wildcard/Catchall, and it is
	// declared here for the reason stated above them — converge preserves only
	// DECLARED fields, so an undeclared field would be stripped by any binary
	// that rewrote the claim.
	//
	// The writer is the tenant's own platform, publishing the whole map
	// regenerated from its own database. Deltas were rejected deliberately: a
	// lost delta desyncs the two systems silently, whereas a wholesale
	// republish is always a full repair.
	Paths map[string]string `json:"paths,omitempty"`
}

// ErrHostUnavailable is returned by AttachClaim when host is already claimed
// by a different account or app. Deliberately neutral: it never names the
// current holder, so a caller cannot use this door to discover who owns a
// hostname they do not.
var ErrHostUnavailable = errors.New("hostname unavailable")

// getClaimETag reads and parses host's claim, carrying the etag it was read
// under. Not-found stays os.ErrNotExist-wrapped. A schema newer than this
// binary understands is refused rather than silently truncated by
// json.Unmarshal — the GetManifestETag precedent (provision.go).
func getClaimETag(ctx context.Context, s release.Store, host string) (*Claim, string, error) {
	raw, etag, err := s.Get(ctx, ClaimKey(host))
	if err != nil {
		return nil, "", err
	}
	var c Claim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, "", fmt.Errorf("domains: claim %s: %w", host, err)
	}
	if c.Schema > 1 {
		return nil, "", fmt.Errorf("domains: claim %s: schema %d is newer than this binary understands — upgrade carlos", host, c.Schema)
	}
	return &c, etag, nil
}

// GetClaim reads host's claim. Not-found stays os.ErrNotExist-wrapped.
func GetClaim(ctx context.Context, s release.Store, host string) (*Claim, error) {
	c, _, err := getClaimETag(ctx, s, host)
	return c, err
}

// AttachClaim writes host's global claim, create-only by key: the bucket
// key IS the cross-account uniqueness gate. Same owner re-attaching is
// idempotent (converging Route in place); any other owner gets
// ErrHostUnavailable — deliberately neutral, never naming the holder.
//
// created reports that this call brought the claim into existence; changed
// reports that it WROTE — a create or a route converge, and false for the
// pure no-op where the stored claim already said what the caller asked for.
// The two are separate answers because they drive different things: created
// is what the door tells the caller, changed is what the door audits and
// bumps control/serial on. Callers that re-attach on a loop (titogo's router
// re-attaches every hostname on each reload pass) make no-op attaches the
// steady state, and a serial that moved for a call that wrote nothing would
// send every box in the fleet looking for a change that isn't there.
func AttachClaim(ctx context.Context, s release.Store, c Claim) (created, changed bool, err error) {
	c.Schema = 1
	body, err := json.Marshal(c)
	if err != nil {
		return false, false, err
	}
	for attempt := 0; ; attempt++ {
		cur, etag, err := getClaimETag(ctx, s, c.Host)
		if errors.Is(err, os.ErrNotExist) {
			if _, err := s.Put(ctx, ClaimKey(c.Host), body, ""); err == nil {
				return true, true, nil
			} else if errors.Is(err, release.ErrCASConflict) && attempt == 0 {
				continue // lost the create race — re-read and judge the winner
			} else {
				return false, false, err
			}
		} else if err != nil {
			return false, false, err
		}
		if cur.Account != c.Account || cur.App != c.App {
			return false, false, ErrHostUnavailable
		}
		if cur.Route == c.Route {
			return false, false, nil // nothing to write: this call is a no-op
		}
		// Converge repoints Route and nothing else: the stored claim keeps
		// its CreatedAt (the claim's age) and Wildcard (TLS opt-in state a
		// route repoint has no business clearing). Writing the caller's
		// whole claim here would strip both.
		next := *cur
		next.Route = c.Route
		nbody, err := json.Marshal(next)
		if err != nil {
			return false, false, err
		}
		if _, err := s.Put(ctx, ClaimKey(c.Host), nbody, etag); err == nil {
			return false, true, nil // not a create, but a real write
		} else if errors.Is(err, release.ErrCASConflict) && attempt == 0 {
			continue // converge race — one retry, then surface
		} else {
			return false, false, err
		}
	}
}

// DetachClaim removes host's claim, but only for the owner that holds it:
// a mismatched account/app is quietly ignored (removed=false, nil error)
// rather than erroring, the same neutrality AttachClaim's ErrHostUnavailable
// observes — a caller must not learn who the real owner is by probing
// detach. An already-absent claim is likewise quiet: detach is idempotent.
func DetachClaim(ctx context.Context, s release.Store, host, account, app string) (bool, error) {
	cur, err := GetClaim(ctx, s, host)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if cur.Account != account || cur.App != app {
		return false, nil
	}
	if err := s.Delete(ctx, ClaimKey(host)); err != nil {
		return false, err
	}
	return true, nil
}

// ListClaims returns every valid claim in the bucket. An unparseable or
// newer-schema object is logged and skipped — one bad claim must never take
// the whole listing down.
func ListClaims(ctx context.Context, s release.Store) ([]Claim, error) {
	keys, err := s.List(ctx, ClaimsPrefix)
	if err != nil {
		return nil, fmt.Errorf("domains: list claims: %w", err)
	}
	var claims []Claim
	for _, key := range keys {
		if c, ok, _ := readClaim(ctx, s, key); ok {
			claims = append(claims, c)
		}
	}
	return claims, nil
}

// readClaim reads and decodes one claim object. Every refusal is a skip and
// never an error to the caller: one unparseable or too-new object under the
// prefix must not take down the whole fold.
//
// The two failure kinds are told apart, and the distinction is load-bearing
// for ClaimCache. A DECODE refusal (unparseable, or a schema this binary
// does not understand) is deterministic — the same bytes will refuse the
// same way next pass — so it is safe to remember. A READ failure is a
// network blip and is not: remembering it would hide a perfectly good claim
// until something unrelated moved its bucket stamp, which for a claim that
// nobody edits is indistinguishable from forever. So a read failure reports
// firm=false and the cache declines to keep it.
//
// Shared with ClaimCache so the two folds cannot drift into different ideas
// of what counts as a claim — which would show up as a hostname that appears
// on a cached read and vanishes on an uncached one.
func readClaim(ctx context.Context, s release.Store, key string) (c Claim, ok, firm bool) {
	raw, _, err := s.Get(ctx, key)
	if err != nil {
		log.Printf("domains: claim %s: %v", key, err)
		return Claim{}, false, false
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		log.Printf("domains: claim %s: unparseable: %v", key, err)
		return Claim{}, false, true
	}
	if c.Schema > 1 {
		log.Printf("domains: claim %s: schema %d is newer than this binary understands, skipping", key, c.Schema)
		return Claim{}, false, true
	}
	return c, true, true
}

// hostLabelRe mirrors provision.labelRe (which itself mirrors
// domains.accountNameRe — see that var's comment) — pinned HERE rather than
// imported from internal/provision, because internal/provision/reconcile.go
// already imports internal/domains for account/route materialization;
// importing provision.ValidHostShape back would be a cycle. Same DNS label
// rule: lowercase a-z, 0-9, hyphen, no leading/trailing hyphen, 1-63 chars.
var hostLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// validHostShape is provision.ValidHostShape's check, duplicated for the
// import-cycle reason hostLabelRe explains: every label of host must match
// hostLabelRe, and the whole host must fit in the DNS 253-character ceiling.
func validHostShape(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabelRe.MatchString(label) {
			return false
		}
	}
	return true
}

// NormalizeAliasHost lowercases raw, strips one trailing dot, and validates
// the result: validHostShape (the same label rules a route host is held to)
// AND at least one interior dot — a bare label like "localhost" is never a
// public hostname, however it parses.
func NormalizeAliasHost(raw string) (string, bool) {
	h := strings.ToLower(raw)
	h = strings.TrimSuffix(h, ".")
	if !validHostShape(h) || !strings.Contains(h, ".") {
		return "", false
	}
	return h, true
}

// HostDenied reports whether host equals any entry in deny, or is a
// subdomain of one (ends in "."+entry). Empty entries are skipped, so a
// deny list padded with "" (e.g. from a blank config line) can never match
// every host.
func HostDenied(host string, deny []string) bool {
	for _, entry := range deny {
		if entry == "" {
			continue
		}
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return true
		}
	}
	return false
}

// ErrCatchallNeedsWildcard is returned by SetClaimCapabilities for a
// catchall request without wildcard: a catch-all nobody can serve TLS for
// is a config error, not a state — refused at the write path, never stored.
var ErrCatchallNeedsWildcard = errors.New("catchall requires wildcard (no cert could serve the catch-all)")

// SetClaimCapabilities is the ONLY writer of a claim's Wildcard/Catchall
// fields. AttachClaim's converge deliberately repoints Route and nothing
// else — it can preserve these fields but never set them (#151's ruling) —
// so capability changes go through this CAS read-modify-write, which
// preserves every other field. Owner-gated: a caller who does not hold the
// claim gets the same neutral ErrHostUnavailable the attach door uses, and
// a missing claim answers identically (no existence oracle).
func SetClaimCapabilities(ctx context.Context, s release.Store, host, account, app string, wildcard, catchall bool) (changed bool, err error) {
	if catchall && !wildcard {
		return false, ErrCatchallNeedsWildcard
	}
	for attempt := 0; ; attempt++ {
		cur, etag, err := getClaimETag(ctx, s, host)
		if errors.Is(err, os.ErrNotExist) {
			return false, ErrHostUnavailable
		} else if err != nil {
			return false, err
		}
		if cur.Account != account || cur.App != app {
			return false, ErrHostUnavailable
		}
		if cur.Wildcard == wildcard && cur.Catchall == catchall {
			return false, nil
		}
		next := *cur
		next.Wildcard = wildcard
		next.Catchall = catchall
		body, err := json.Marshal(next)
		if err != nil {
			return false, err
		}
		if _, err := s.Put(ctx, ClaimKey(host), body, etag); err == nil {
			return true, nil
		} else if errors.Is(err, release.ErrCASConflict) && attempt < 3 {
			continue
		} else {
			return false, err
		}
	}
}

// MaxPathsPerClaim bounds a claim's prefix map. Unlike maxWildcardDomains
// this defends no external budget — there is no ACME equivalent for a path
// row — it bounds the claim object's size and the per-box fold that reads it
// every fast-converge tick. At roughly 40 bytes an entry this is a ~400KB
// object refolded every couple of seconds, which is comfortable; sharding a
// host's map across objects is deliberately not built until a real host
// approaches this number.
const MaxPathsPerClaim = 10000

// ErrTooManyPaths is returned by SetClaimPaths for a map above
// MaxPathsPerClaim. Refused whole: a silently truncated map would route a
// subset of accounts and look successful.
var ErrTooManyPaths = errors.New("too many path prefixes")

// ErrBadPathPrefix is returned by SetClaimPaths for a key that is not a bare
// single path segment.
var ErrBadPathPrefix = errors.New("path prefix must be a single bare segment")

// ErrBadPathTarget is returned by SetClaimPaths for a VALUE that is not a
// normalised hostname. A sentinel rather than a bare fmt.Errorf so the API
// door above can answer it as the caller's error (422, naming the entry) —
// without it, the only way to tell a malformed target from a store failure
// would be to match on the message text.
var ErrBadPathTarget = errors.New("path target is not a normalised hostname")

// validPathPrefix reports whether p is a bare first path segment: non-empty,
// no slashes, and nothing that would not survive a URL path intact. The edge
// matches the request's first segment by EQUALITY, so anything that cannot be
// a first segment could never match and must not be stored.
func validPathPrefix(p string) bool {
	if p == "" || len(p) > 255 {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.' || c == '~':
		default:
			return false
		}
	}
	// "." and ".." would be normalised away by any path cleaner between the
	// browser and here, so a row keyed on either is unreachable by
	// construction.
	return p != "." && p != ".."
}

// SetClaimPaths is the ONLY writer of a claim's Paths field, the same
// single-writer discipline SetClaimCapabilities holds over Wildcard/Catchall
// and for the same reason: AttachClaim's converge repoints Route and nothing
// else, so it can preserve this map but must never invent or strip it.
//
// The write is WHOLESALE — paths replaces the stored map rather than merging
// into it. That is the contract the caller's platform relies on: it
// regenerates the map from its own database and publishes the result, so an
// entry it no longer lists must disappear. Merging would make rollback
// impossible to express.
//
// Owner-gated exactly as SetClaimCapabilities is: a caller who does not hold
// the claim gets the neutral ErrHostUnavailable, and a missing claim answers
// identically, so this door is not an existence oracle.
func SetClaimPaths(ctx context.Context, s release.Store, host, account, app string, paths map[string]string) (changed bool, err error) {
	if len(paths) > MaxPathsPerClaim {
		return false, ErrTooManyPaths
	}
	for prefix, target := range paths {
		if !validPathPrefix(prefix) {
			return false, ErrBadPathPrefix
		}
		// The target must be a plausible hostname. Whether it is a route this
		// account owns is decided by the reconcile pass, which — unlike this
		// door — can see the registry.
		if n, ok := NormalizeAliasHost(target); !ok || n != target {
			return false, fmt.Errorf("domains: path prefix %q: target %q: %w", prefix, target, ErrBadPathTarget)
		}
	}
	for attempt := 0; ; attempt++ {
		cur, etag, err := getClaimETag(ctx, s, host)
		if errors.Is(err, os.ErrNotExist) {
			return false, ErrHostUnavailable
		} else if err != nil {
			return false, err
		}
		if cur.Account != account || cur.App != app {
			return false, ErrHostUnavailable
		}
		if samePaths(cur.Paths, paths) {
			return false, nil
		}
		next := *cur
		if len(paths) == 0 {
			next.Paths = nil // omitempty: an empty map and no map are one state
		} else {
			next.Paths = make(map[string]string, len(paths))
			for k, v := range paths {
				next.Paths[k] = v
			}
		}
		body, err := json.Marshal(next)
		if err != nil {
			return false, err
		}
		if _, err := s.Put(ctx, ClaimKey(host), body, etag); err == nil {
			return true, nil
		} else if errors.Is(err, release.ErrCASConflict) && attempt < 3 {
			continue
		} else {
			return false, err
		}
	}
}

// samePaths reports whether two prefix maps are equal, treating nil and empty
// as the same state. Republishing an unchanged map is the COMMON case — the
// caller republishes wholesale as a repair — so this is what keeps a repair
// from costing a bucket write and a fleet-wide edge reload.
func samePaths(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
