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
	"time"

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

// armCertIssuance wires cert DISTRIBUTION and the issuance GATE together,
// because they are one decision and not two: a box may only be told "you are
// not the issuer" if some other box's certificates can reach it.
//
// WITH a deployment store: every issuance artifact publishes to
// control/certs/ and the gate applies — one elected issuer mints, every
// other edge serves the published copy.
//
// WITHOUT one there is nothing to publish to and, just as importantly,
// nothing to mirror FROM. The gate is cleared and the box issues for itself
// exactly as it always has. Three real box classes land here, and gating any
// of them would leave it permanently certificate-less — no new orders AND no
// serving out of its own on-disk cache, since autocert consults HostPolicy
// before its cache lookup:
//
//   - fleet boxes (CARLOS_FLEET): the housekeeper never contends there, and
//     the fleet store door's ACL denies control/certs/** by design, so no
//     future mirror can rescue them either;
//   - boxes with neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR;
//   - boxes with a bucket but no CARLOS_RELEASE_PUBKEY, where
//     enableStaticFromEnv leaves staticStore nil.
//
// Clearing the field (rather than only skipping the HostPolicy wrap) is what
// keeps the wildcard manager symmetric too: newWildcardFromEnv reads the
// same gate a few lines later.
func (e *Edge) armCertIssuance(inner autocert.Cache) autocert.Cache {
	if e.staticStore == nil {
		e.issuer = nil
		log.Printf("edge: cert publishing off (no deployment store configured) — this box issues and keeps its own certs, as before")
		return inner
	}
	log.Printf("edge: publishing issued certs to %s* in the deployment bucket", certPrefix)
	return &publishingCache{inner: inner, s: e.staticStore, issuer: e.issuerGate}
}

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
// It does NOT stop renewals, and nothing here should be read as claiming it
// does: autocert's renewal timers (renewal.go's domainRenewal.do) never
// consult HostPolicy. A timer started while this box held the lease keeps
// firing after a stand-down; each firing re-checks the cache first, and only
// orders when the cache has nothing fresh. Two consequences, both landing on
// Task 5: the mirror MUST write fresh certs into this box's LOCAL cache, so
// that cache-first check short-circuits the timer before it orders; and
// until it does, a stood-down box's timer fails HTTP-01 against our own
// gated handler every ~30 minutes, burning the shared account's
// failed-validation budget. (A tls-alpn-01 validation would even succeed —
// the token-cert branch at autocert.go:288 precedes the policy check — and
// then the gated publisher declines to publish the result.)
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
	// nothing scheduled to re-publish it. The write runs on its own budget
	// (publishCtx) instead.
	issuer IssuerGate
}

// certPublishTimeout budgets ONE bucket publish or delete. It exists because
// autocert calls this cache from under its own locks: deleteHTTPToken and
// deleteCertToken call Cache.Delete while HOLDING m.challengeMu for write,
// and both httpToken (the :80 challenge handler) and GetCertificate's
// tls-alpn-01 branch read under that same mutex. An unbudgeted bucket call
// there wedges challenge serving and ALPN handshakes on the issuer for as
// long as the network takes. The Put path is no better off inheriting
// autocert's own 5-10 minute order deadline.
//
// A var, not a const, so tests can shorten it.
var certPublishTimeout = 10 * time.Second

// publishCtx budgets one bucket call, detached from the caller's
// cancellation. WithoutCancel is deliberate: an order that has already been
// abandoned still has to clean up its challenge token, and a cancelled
// context would skip exactly the delete that prevents litter every edge
// would go on to mirror and serve.
func publishCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), certPublishTimeout)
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
	pctx, cancel := publishCtx(ctx)
	defer cancel()
	if err := putCert(pctx, p.s, key, data); err != nil {
		log.Printf("certsync: bucket publish failed for %q: %v — the cert is live on this box; the issuer's next renewal republishes", key, err)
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
	pctx, cancel := publishCtx(ctx)
	defer cancel()
	if derr := p.s.Delete(pctx, certKey(key)); derr != nil {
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
