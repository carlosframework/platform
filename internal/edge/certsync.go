package edge

// Issuer-side certificate publishing (spec:
// docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md, Part 2).
//
// With more than one edge in a deployment, exactly ONE of them talks to the
// CA — the housekeeper (internal/host/housekeeper.go) — and every artifact
// that issuance produces is published to the control bucket under
// control/certs/ so every OTHER edge can serve it. Two halves live here:
//
//   - publishingCache wraps the autocert.Cache the whole issuance path
//     already funnels through (certcache.go's seam, reserved for exactly
//     this). autocert writes its ACME account key, every per-host cert+key
//     PEM, and every HTTP-01 token response through its Cache — cluster
//     support is that interface's documented purpose — and wildcard.go's
//     DNS-01 manager shares the same handle. Wrapping it therefore captures
//     per-host certs, wildcards, tokens and account keys with no autocert
//     fork and no second abstraction.
//
//   - the issuance gate: HostPolicy (per-host HTTP-01) and the wildcard
//     manager's order path (DNS-01) both refuse to START work on a box that
//     is not the housekeeper. Serving is never gated: an edge serves from
//     its local cache and from the mirror of this prefix regardless.
//
// Cert writes never bump control/serial — the serial is the console's
// (writer map, Part 1); the mirror side polls this prefix on its own
// cadence. Renewals run ~30 days before expiry, so a poll cadence measured
// in seconds is never on a deadline.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/release"
)

// certPrefix is where every issuance artifact lands in the control bucket.
// One prefix for the lot, named by the cache key autocert (or wildcard.go)
// chose, so the mirror can rebuild a whole cache from a single list — and so
// the fleet door's ACL has exactly one prefix to keep denying.
const certPrefix = "control/certs/"

// certKey is the bucket key for cache entry name. The cache name goes
// through verbatim: "example.com", "example.com+rsa", "acme_account+key",
// "<token>+http-01", "wildcard-<parent>.pem", "wildcard-account.key".
func certKey(name string) string { return certPrefix + name }

// IssuerGate answers "may this process start certificate issuance, and under
// what authority does that work run?" — the housekeeper's gate
// (internal/host), handed DOWN at edge construction because internal/host
// imports internal/edge and never the reverse. The context is cancelled the
// instant this box stops being the housekeeper, so an order in flight
// unwinds with the authority it started under.
//
// A nil gate means "ungated": `carlos edge` run without the agent, and every
// test, has no election in the process at all, and refusing issuance there
// would leave the box with no certificates rather than with today's
// behaviour.
type IssuerGate func() (context.Context, bool)

// issuerGate is the Edge's read of its gate, with the ungated default
// applied. See the type's doc for why nil means "yes".
func (e *Edge) issuerGate() (context.Context, bool) {
	if e.issuer == nil {
		return context.Background(), true
	}
	return e.issuer()
}

// errNotIssuer is what HostPolicy answers on a box that is not the
// deployment's certificate issuer. Sentinel (errors.Is-able) so the gate is
// distinguishable from "that host isn't mine", which is a different fault
// with a different fix.
var errNotIssuer = errors.New("acme: this box is not the deployment's certificate issuer")

// issuerHostPolicy is the autocert HostPolicy: the registry check this edge
// has always applied (Allowed), plus the issuance gate.
//
// Two autocert call sites reach this, and both are deliberate:
// GetCertificate consults the policy BEFORE its cache lookup
// (autocert.go:292 in x/crypto v0.52.0), and HTTPHandler consults it before
// serving an HTTP-01 token (autocert.go:405). On a non-issuer both therefore
// decline — which is correct only because the mirror layer sits behind them
// and serves both certs and challenges from control/certs/. Nothing here may
// be relaxed into "allow if we have it cached": autocert treats an EXPIRED
// cached cert as a miss and would go straight to an order, so a policy that
// says yes for a cached name is a policy that lets a non-issuer order.
//
// The flag is not a fence. Under a hung lease renewal two boxes can
// transiently both believe they hold — the housekeeper's own stand-down is
// bounded by its 30s poll, and a lost renewal is only noticed on that poll.
// Brief double-issuance against the shared ACME account is inside the
// spec's accepted envelope (one account, one rate-limit bucket, renewals ~30
// days early), so there is deliberately NO fencing token here and no
// readiness predicate on the election: a fence would trade a rare duplicate
// order for a deployment that can stop issuing altogether.
func (e *Edge) issuerHostPolicy() autocert.HostPolicy {
	return func(_ context.Context, host string) error {
		if !e.Allowed(host) {
			return fmt.Errorf("acme: host %q not in registry", host)
		}
		if _, ok := e.issuerGate(); !ok {
			return errNotIssuer
		}
		return nil
	}
}

// publishingCache is the autocert.Cache every issuance artifact goes
// through: the local cache first (durability, and autocert's own read path
// keeps working byte-for-byte), then a best-effort copy into the control
// bucket.
//
// Bucket failures are LOUD and never returned: a returned error aborts an
// issuance that has already succeeded locally, trading a cert this box could
// have served for a bucket blip. The mirror's next poll (and, failing that,
// the next renewal) re-publishes.
type publishingCache struct {
	inner autocert.Cache
	s     release.Store
	// issuer gates the BUCKET half only — the local cache is written
	// unconditionally, because a non-issuer must still be able to serve what
	// it was handed. nil = ungated (see IssuerGate).
	//
	// It is the gate's boolean that is used and not its context: publishing
	// is not an order, and cancelling a publish because the holding ended
	// mid-write would strand a freshly minted cert on one box's disk with
	// nothing scheduled to re-publish it. The caller's context (autocert's,
	// already deadline-bounded) carries the write.
	issuer IssuerGate
}

func (p *publishingCache) Get(ctx context.Context, key string) ([]byte, error) {
	return p.inner.Get(ctx, key)
}

// Put writes locally, then publishes. Local first: if the disk write fails
// there is no cert, and publishing one the box itself cannot serve would be
// a lie in the bucket.
func (p *publishingCache) Put(ctx context.Context, key string, data []byte) error {
	if err := p.inner.Put(ctx, key, data); err != nil {
		return err
	}
	if !p.publishes(key) {
		return nil
	}
	if err := putCert(ctx, p.s, key, data); err != nil {
		log.Printf("certsync: bucket publish failed for %q: %v — the cert is live on this box; the next renewal republishes", key, err)
	}
	return nil
}

// Delete removes both copies. The bucket copy goes even when the local
// delete fails: the entry autocert deletes is a spent HTTP-01 token, and a
// token left in a prefix every edge mirrors is litter every edge would keep
// serving.
//
// It is gated like Put, and that is a deliberate trade: an issuer that
// stands down mid-order leaves its token behind in the bucket, because the
// writer map gives control/certs/** to the housekeeper alone and a box that
// is no longer the housekeeper does not get to delete there. The spec's
// answer to that litter is a TTL stamp swept from the mirror side, not a
// second writer.
func (p *publishingCache) Delete(ctx context.Context, key string) error {
	err := p.inner.Delete(ctx, key)
	if !p.publishes(key) {
		return err
	}
	if derr := p.s.Delete(ctx, certKey(key)); derr != nil {
		log.Printf("certsync: bucket delete failed for %q: %v — a spent challenge token may linger until it is overwritten", key, derr)
	}
	return err
}

// publishes reports whether this box should write key to the bucket: only
// the issuer publishes, and only names that survive the round trip through a
// bucket key do.
func (p *publishingCache) publishes(key string) bool {
	if p.s == nil {
		return false
	}
	if p.issuer != nil {
		if _, ok := p.issuer(); !ok {
			// Not the issuer. Silent, like every other not-held path in this
			// deployment: it is the permanent normal state of N-1 boxes.
			return false
		}
	}
	if !publishableCertName(key) {
		log.Printf("certsync: refusing to publish cache entry %q — the name does not round-trip as a bucket key", key)
		return false
	}
	return true
}

// publishableCertName rejects cache names that would not survive as
// "control/certs/<name>": a "/" would put the entry outside the flat prefix
// the mirror maps back onto cache names, and a traversal segment has no
// business in a key derived from a hostname. Nothing autocert or wildcard.go
// generates fails this (autocert's HTTP-01 key is path.Base + "+http-01",
// and domains are punycode-validated before they reach a cache key); it is
// here so that a future key shape fails visibly rather than scattering
// objects through the control prefix.
func publishableCertName(name string) bool {
	if name == "" || strings.Contains(name, "/") {
		return false
	}
	for _, seg := range []string{"..", "\\"} {
		if strings.Contains(name, seg) {
			return false
		}
	}
	return true
}

// putCert writes key's body regardless of prior state: create-only when
// absent, etag-replace when present, re-reading on a lost race — the
// putReplacing idiom from internal/host's snapshot loop, needed here for the
// same reason (release.Store.Put with an empty ifMatch is create-only, so a
// renewal would otherwise lose to its own previous cert).
//
// Last-writer-wins is the DESIGN here, not a compromise: one gated issuer
// means there is normally no second writer at all, and the transient
// double-holder the housekeeper's poll window allows writes an equally valid
// cert for the same name. Whichever lands last is servable, and the next
// renewal converges the pair.
func putCert(ctx context.Context, s release.Store, name string, body []byte) error {
	key := certKey(name)
	for attempt := 0; attempt < 3; attempt++ {
		_, etag, err := s.Get(ctx, key)
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = ""
		case err != nil:
			return fmt.Errorf("get %s: %w", key, err)
		}
		if _, err := s.Put(ctx, key, body, etag); err == nil {
			return nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return fmt.Errorf("put %s: %w", key, err)
		}
	}
	return fmt.Errorf("%s: lost CAS race three times", key)
}
