package edge

// Pre-issued certificates (#1293): a certificate for an attached hostname
// BEFORE its DNS moves to the deployment, for hostnames in zones the
// operator names and the deployment's own DNS provider writes.
//
// Why the ordinary path cannot do it. A custom domain's certificate is
// ordered over HTTP-01 by the deployment's issuer, and only once the home
// box's DNS check has stamped the name "pointing" and published it in its
// edges file (certwarm.go's set, edgesfile.go's withholding). A name that
// does not point at us yet is not published at all, so the issuer has never
// heard of it; and HTTP-01 could not succeed before the switch anyway,
// because the CA would ask the old servers. So the switch itself opens a gap:
// the next DNS check (five to seven minutes), then the order. On 2026-11-19 a
// production switch spent four minutes of it failing every handshake on the
// home box ("acme: not available here") and was rolled back.
//
// DNS-01 does not care where the name points. When the deployment's DNS
// provider can write the hostname's zone, the issuer can prove control and
// hold a certificate before a single record moves. That is all this file
// adds:
//
//   - The source is the CLAIMS (domains/<host>.json, the deployment-wide
//     record every attach writes), not the edges files: a claim exists from
//     the moment of the attach, whatever DNS says. Read through a ClaimCache,
//     so the steady state is one listing per pass and a body read only for a
//     claim that changed. Pending (unproven, #215) claims and catch-all
//     claims are skipped. A claim with no Route is NOT skipped: a first
//     static route's attach stores exactly that shape (domainattach.go),
//     and inside the operator's accounts and zones a certificate ahead of
//     the route costs nothing (Astra R2).
//   - The scope is named by the operator twice over: CARLOS_DNS01_ZONES (the
//     zones) and CARLOS_DNS01_ACCOUNTS (the account sqids whose claims may
//     use them). Either unset, nothing here runs. Zones, rather than
//     "anything the provider happens to hold", because the provider's
//     account may hold zones members can attach names in. Accounts, because
//     a claim is not proof of control: with domain proof off (the console's
//     default) any member's attach is written proven, and before this file
//     that attach alone could never get a certificate for a name whose DNS
//     points elsewhere. Using the operator's DNS authority on a name is the
//     operator's decision, so it is refused up front for every account the
//     operator did not name (Astra R1, #1293).
//   - Only the issuer orders, under the same election as every other order
//     (certsync.go), and only it reads the claims: a non-issuer's pass ends
//     at the gate and costs nothing.
//   - The result is an ORDINARY per-host entry under the host's own cache
//     name, in autocert's format, written through the publishing cache. So
//     it lands in control/certs/<host>, every edge's mirror serves it, the
//     home box's DNS sweep stamps its expiry, the cert sweep ages it out like
//     any other, and once the name points autocert finds it in its cache and
//     orders nothing. Nothing downstream knows how it was issued.
//   - Renewal: the same pass renews the certificate over DNS-01 a week (or a
//     twelfth of its lifetime, if shorter) before autocert's own HTTP-01
//     renewal would start, so autocert's timer finds a fresh cache and stands
//     aside. If DNS-01 renewal breaks, HTTP-01 is still there behind it.
//   - Bounds: preIssueOrdersPerPass orders per pass, preIssueOrdersPerHour
//     orders an hour across all names (the DNS-01 account is shared with the
//     wildcards, and the CA's rate limits are per account and per registered
//     domain), a one-hour backoff per name after a failure, twelve hours when
//     the provider does not hold the zone.
//
// A name covered by a wildcard this box can serve is left to the wildcard.
//
// A listed zone the provider cannot write (#1441: the zone is hosted
// elsewhere, and the provider holds at most a copy nobody asks) works through
// a challenge delegation instead: the zone's owner CNAMEs
// _acme-challenge.<host> into CARLOS_ACME_DELEGATION_ZONE, the scheme
// delegated wildcards use, and the TXT is written there. preIssueChallenge
// decides which, before every order.

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// preIssueInterval is the pass cadence: the time from an attach to the
	// order, at worst. A pass on a quiet deployment is one bucket listing on
	// the issuer.
	preIssueInterval = time.Minute
	// preIssueOrdersPerPass bounds one pass's ACME work, so a newly listed
	// zone with many attached names drains over several passes rather than
	// in one burst.
	preIssueOrdersPerPass = 5
	// preIssueOrdersPerHour bounds the orders this box places in any hour.
	preIssueOrdersPerHour = 20
	// preIssueRetry is a name's backoff after a failed order: Let's Encrypt
	// allows five failed validations per account, hostname and hour.
	preIssueRetry = time.Hour
	// preIssueOrderTimeout budgets one order, the TXT wait included.
	preIssueOrderTimeout = 10 * time.Minute
)

// preIssueDue reports whether leaf should be replaced now: ahead of the
// moment autocert's own renewal would start (min(lifetime/3, 30 days) before
// expiry, renewal.go's next()), by a week or a twelfth of the lifetime,
// whichever is less. Ahead, so that autocert's timer, once the name points,
// finds a fresh certificate and orders nothing.
func preIssueDue(leaf *x509.Certificate, now time.Time) bool {
	life := leaf.NotAfter.Sub(leaf.NotBefore)
	ahead := min(life/3, 30*24*time.Hour) + min(life/12, 7*24*time.Hour)
	return !now.Before(leaf.NotAfter.Add(-ahead))
}

// parseDNS01Zones reads CARLOS_DNS01_ZONES: comma-separated zone names,
// lowercased, trailing dot dropped, deduplicated. An entry that is not a
// hostname is dropped with a log line. nil when nothing valid is listed,
// which is "off".
func parseDNS01Zones(raw string, warn bool) []string {
	var out []string
	for _, z := range strings.Split(raw, ",") {
		z = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(z)), ".")
		if z == "" {
			continue
		}
		if !provision.ValidHostShape(z) {
			if warn {
				log.Printf("edge: CARLOS_DNS01_ZONES entry %q is not a zone name, ignored", z)
			}
			continue
		}
		if !slices.Contains(out, z) {
			out = append(out, z)
		}
	}
	return out
}

// parseDNS01Accounts reads CARLOS_DNS01_ACCOUNTS: comma-separated account
// sqids, as claims record them. An entry that is not a sqid is dropped with a
// log line. nil when none is valid, which is "off".
func parseDNS01Accounts(raw string, warn bool) []string {
	var out []string
	for _, a := range strings.Split(raw, ",") {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !domains.ValidSqid(a) {
			if warn {
				log.Printf("edge: CARLOS_DNS01_ACCOUNTS entry %q is not an account sqid, ignored", a)
			}
			continue
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// preIssuer is the pass. Every input is a field so the decisions are
// testable without an ACME server; newPreIssuerFromEnv wires the real ones.
type preIssuer struct {
	// scope is the operator's zones and accounts; nothing outside it
	// qualifies.
	scope DNS01Scope
	// cache is the PUBLISHING cache (certsync.go): its Get reads this box's
	// own disk, its Put writes the disk and then the bucket.
	cache autocert.Cache
	// store is the deployment bucket, for republishing a local certificate
	// whose bucket copy is missing.
	store  release.Store
	issuer IssuerGate
	claims func(context.Context) ([]domains.Claim, error)
	// published reads the mirror's copy of control/certs/<name>.
	published func(name string) ([]byte, bool)
	// covered reports whether a wildcard this box can serve covers host. nil
	// = no wildcard manager.
	covered func(host string) bool
	// order runs one DNS-01 order for host (dns01OrderFunc in production).
	order func(ctx context.Context, host string) (*tls.Certificate, *ecdsa.PrivateKey, error)
	now   func() time.Time

	mu          sync.Mutex
	nextAttempt map[string]time.Time
	// tried is when each name's last order started. A pass offers the
	// least recently tried names first, so names that keep failing cannot
	// spend the hourly budget ahead of a name never tried.
	tried map[string]time.Time
	// ordered is when each order of the last hour started, oldest first.
	ordered []time.Time
	// putAt is when this box last wrote each name to the bucket, so a pass
	// that runs before the mirror has seen the write does not write it again.
	putAt        map[string]time.Time
	lastClaimLog time.Time
}

func newPreIssuer(zones, accounts []string, cache autocert.Cache, store release.Store, issuer IssuerGate,
	claims func(context.Context) ([]domains.Claim, error), published func(string) ([]byte, bool),
	covered func(string) bool, order func(context.Context, string) (*tls.Certificate, *ecdsa.PrivateKey, error)) *preIssuer {
	return &preIssuer{
		scope: DNS01Scope{Zones: zones, Accounts: accounts}, cache: cache, store: store, issuer: issuer, claims: claims,
		published: published, covered: covered, order: order, now: time.Now,
		nextAttempt: map[string]time.Time{}, tried: map[string]time.Time{}, putAt: map[string]time.Time{},
	}
}

// dns01OrderFunc is the production order: a DNS-01 order for exactly host,
// under the deployment's DNS-01 account kept in cache, its challenge
// published where preIssueChallenge says: directly at _acme-challenge.<host>,
// or inside the delegation zone when the name's owner has CNAMEd it there
// (#1441). A refusal there costs the CA nothing: no account, no order.
func dns01OrderFunc(cache autocert.Cache, directory string, dns dnsProvider, delegationZone string, lookup cnameLookup) func(context.Context, string) (*tls.Certificate, *ecdsa.PrivateKey, error) {
	return func(ctx context.Context, host string) (*tls.Certificate, *ecdsa.PrivateKey, error) {
		fqdn, err := preIssueChallenge(ctx, host, delegationZone, lookup)
		if err != nil {
			return nil, nil, err
		}
		return dns01Order(ctx, cache, directory, dns, host, fqdn, "pre-issue "+host, preIssueKeyCurve)
	}
}

// cnameLookup answers a name's canonical name, as net.Resolver.LookupCNAME
// does (the production lookup, the same one the console's wildcard attach
// gate uses).
type cnameLookup func(ctx context.Context, name string) (string, error)

// preIssueChallenge is where host's DNS-01 TXT goes (#1441). A zone the
// operator lists in CARLOS_DNS01_ZONES may be delegated to a DNS host the
// deployment cannot write (ti.to at DNSimple): a TXT in the provider's copy
// of that zone lands where the CA never looks. Its owner delegates the
// challenge instead, exactly as a delegated wildcard does:
//
//	_acme-challenge.<host> CNAME _acme-challenge.<host>.<delegation zone>
//
// and the CA follows the CNAME into our own zone. So:
//
//   - no CNAME (not found, or the name answers as itself): direct, at
//     _acme-challenge.<host>, as before #1441;
//   - a CNAME the zone's wildcard synthesizes (*.<zone> CNAME somewhere):
//     direct too, as before #1441, since the TXT written there makes an
//     explicit node the wildcard no longer answers for (Fable R1). Told
//     apart from an explicit CNAME by asking a random sibling name: a
//     wildcard answers it with the same target, an explicit record does not.
//     Accepted limit (Astra R2): an explicit foreign CNAME with a
//     same-target *.<host> beside it reads as a wildcard and goes direct,
//     which is exactly main's behaviour before #1441 (a failed validation an
//     hour, logged, HTTP-01 behind it). Refusing every ambiguous answer
//     instead would refuse wildcard zones that work today;
//   - a CNAME to exactly that delegation target: the TXT goes there;
//   - any other CNAME, or one with no delegation zone set: refused, naming
//     the record to create. The CA would follow it somewhere this box never
//     writes, so an order could only fail validation, and failed validations
//     count against the CA's limits;
//   - a lookup that could not answer (timeout, server failure): refused for
//     now, so the name backs off rather than ordering on a guess.
//
// The lookup only chooses between the two names built here; the TXT is never
// written at a name the DNS answer supplies. Every name asked is absolute (a
// trailing dot), so the resolver's search domains never stand in for a
// missing record (Astra R1).
func preIssueChallenge(ctx context.Context, host, delegationZone string, lookup cnameLookup) (string, error) {
	direct := "_acme-challenge." + host
	got, err := lookup(ctx, direct+".")
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return direct, nil
		}
		return "", fmt.Errorf("could not look up %s for a delegation CNAME: %v", direct, err)
	}
	got = strings.TrimSuffix(got, ".")
	if got == "" || strings.EqualFold(got, direct) {
		return direct, nil
	}
	want := direct + "." + delegationZone
	if delegationZone != "" && strings.EqualFold(got, want) {
		if len(want) > 253 {
			return "", fmt.Errorf("delegated challenge name for %s exceeds 253 bytes", host)
		}
		return want, nil
	}
	if wildcardSynthesized(ctx, host, got, lookup) {
		return direct, nil
	}
	if delegationZone == "" {
		return "", fmt.Errorf("%s is a CNAME to %s, but CARLOS_ACME_DELEGATION_ZONE is unset, so this box cannot write a delegated challenge", direct, got)
	}
	return "", fmt.Errorf("%s is a CNAME to %s, not into the delegation zone; point it at %s", direct, got, want)
}

// wildcardSynthesized reports whether target, the CNAME answered for
// _acme-challenge.<host>, comes from a wildcard rather than an explicit
// record: a random sibling label under host answers the same target only
// when a wildcard made both answers. Any failure answers false, which keeps
// the refusal.
func wildcardSynthesized(ctx context.Context, host, target string, lookup cnameLookup) bool {
	probe := "_acme-challenge-" + strings.ToLower(rand.Text()) + "." + host
	if len(probe) > 253 {
		return false
	}
	got, err := lookup(ctx, probe+".")
	return err == nil && strings.EqualFold(strings.TrimSuffix(got, "."), target)
}

// newPreIssuerFromEnv arms the pre-issuer, or returns nil: CARLOS_DNS01_ZONES
// unset (silent, the default), or set with no account named in
// CARLOS_DNS01_ACCOUNTS or no DNS provider to publish through (logged). Called only on a box with a deployment store, so the mirror and
// the issuer gate exist.
func (e *Edge) newPreIssuerFromEnv(cache autocert.Cache, mirror *certMirror, wm *wildcardManager) *preIssuer {
	zones := parseDNS01Zones(os.Getenv("CARLOS_DNS01_ZONES"), true)
	if len(zones) == 0 || e.staticStore == nil || mirror == nil {
		return nil
	}
	accounts := parseDNS01Accounts(os.Getenv("CARLOS_DNS01_ACCOUNTS"), true)
	if len(accounts) == 0 {
		log.Printf("edge: CARLOS_DNS01_ZONES is set but CARLOS_DNS01_ACCOUNTS names no account — certificates are not issued before DNS moves")
		return nil
	}
	dns, reason := dnsProviderFromEnv()
	if dns == nil {
		log.Printf("edge: CARLOS_DNS01_ZONES is set but there is no DNS provider (%s) — certificates are not issued before DNS moves", reason)
		return nil
	}
	store := e.staticStore
	cc := &domains.ClaimCache{}
	claims := func(ctx context.Context) ([]domains.Claim, error) { return cc.List(ctx, store) }
	var covered func(string) bool
	if wm != nil {
		covered = func(h string) bool { return wm.certFor(h) != nil }
	}
	directory := envOr("CARLOS_ACME_DIRECTORY", letsEncryptDirectory)
	// The wildcard manager logs an invalid value when it parses one; with no
	// manager (no wildcard domains on this box) nothing has, so log here.
	delegation := acmeDelegationZone(os.Getenv("CARLOS_ACME_DELEGATION_ZONE"), wm == nil)
	order := dns01OrderFunc(cache, directory, dns, delegation, net.DefaultResolver.LookupCNAME)
	return newPreIssuer(zones, accounts, cache, store, e.issuerGate, claims, mirror.Cert, covered, order)
}

func (p *preIssuer) run() {
	for {
		p.pass(context.Background())
		time.Sleep(preIssueInterval)
	}
}

// candidates is the sorted set of hostnames the pass looks after.
func (p *preIssuer) candidates(claims []domains.Claim) []string {
	var out []string
	for _, c := range claims {
		host := strings.TrimSuffix(strings.ToLower(c.Host), ".")
		switch {
		case c.Pending, strings.HasPrefix(host, "*."):
			continue
		case !p.scope.Allows(host, c.Account):
			continue
		case p.covered != nil && p.covered(host):
			continue
		}
		if !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	slices.Sort(out)
	return out
}

// current reports whether body is a certificate for host that is not yet due.
func current(body []byte, host string, now time.Time) bool {
	cert, err := parseCertEntry(body)
	return err == nil && cert.Leaf.VerifyHostname(host) == nil && !preIssueDue(cert.Leaf, now)
}

// pass is one sweep: nothing unless this box is the issuer, then every
// candidate without a current published certificate gets one, within the
// bounds.
func (p *preIssuer) pass(ctx context.Context) {
	held, ok := p.issuer()
	if !ok {
		return
	}
	cctx, cancel := context.WithTimeout(held, time.Minute)
	claims, err := p.claims(cctx)
	cancel()
	if err != nil {
		p.logClaimsFailure(err)
		return
	}
	hosts := p.candidates(claims)
	p.forget(hosts)
	p.mu.Lock()
	slices.SortStableFunc(hosts, func(a, b string) int { return p.tried[a].Compare(p.tried[b]) })
	p.mu.Unlock()
	orders := 0
	for _, host := range hosts {
		now := p.now()
		if body, ok := p.published(host); ok && current(body, host, now) {
			continue
		}
		if p.republish(ctx, host, now) {
			continue
		}
		if p.backingOff(host, now) {
			continue
		}
		if orders >= preIssueOrdersPerPass || !p.spend(now) {
			return
		}
		orders++
		p.mu.Lock()
		p.tried[host] = now
		p.mu.Unlock()
		if err := p.issue(held, host); err != nil {
			retry := preIssueRetry
			if errors.Is(err, errNoZone) {
				retry = noZoneRetry
			}
			log.Printf("edge: pre-issue %s: %v — retrying in %s; HTTP-01 still covers it once it points here", host, err, retry)
			p.mu.Lock()
			p.nextAttempt[host] = now.Add(retry)
			p.mu.Unlock()
			continue
		}
		p.mu.Lock()
		delete(p.nextAttempt, host)
		p.mu.Unlock()
	}
}

// issue orders host's certificate and writes it through the publishing
// cache: this box's disk, then control/certs/<host>.
func (p *preIssuer) issue(held context.Context, host string) error {
	ctx, cancel := context.WithTimeout(held, preIssueOrderTimeout)
	defer cancel()
	cert, key, err := p.order(ctx, host)
	if err != nil {
		return err
	}
	// Never store what would not serve: the right name, the matching key.
	if cert.Leaf == nil || cert.Leaf.VerifyHostname(host) != nil {
		return fmt.Errorf("issued certificate does not cover %s", host)
	}
	if !key.PublicKey.Equal(cert.Leaf.PublicKey) {
		return fmt.Errorf("issued certificate's key does not match")
	}
	// autocert's own cache format for an ECDSA entry: the key block, then
	// the chain (encodeWildcardPEM writes exactly that).
	raw, err := encodeWildcardPEM(cert, key)
	if err != nil {
		return fmt.Errorf("encode: %v", err)
	}
	if err := p.cache.Put(ctx, host, raw); err != nil {
		return fmt.Errorf("persist: %v", err)
	}
	p.mu.Lock()
	p.putAt[host] = p.now()
	p.mu.Unlock()
	log.Printf("edge: pre-issue %s: certificate issued over DNS-01 (valid until %s) and published for every edge", host, cert.Leaf.NotAfter.Format(time.RFC3339))
	return nil
}

// republish handles a name whose published copy is missing or due while this
// box's own disk holds a current certificate: a bucket publish that failed
// after an order succeeded (publishingCache logs and swallows those). It
// writes the local copy to the bucket instead of ordering again, and reports
// whether the local copy was current (in which case there is nothing to
// order, whether or not the write landed). A name this box wrote within the
// mirror's reach of now is left alone: the mirror has not caught up yet.
func (p *preIssuer) republish(ctx context.Context, host string, now time.Time) bool {
	gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := p.cache.Get(gctx, host)
	if err != nil || !current(body, host, now) {
		return false
	}
	p.mu.Lock()
	at, recent := p.putAt[host]
	p.mu.Unlock()
	if recent && now.Sub(at) < 5*time.Minute {
		return true
	}
	if err := putCert(gctx, p.store, host, body); err != nil {
		log.Printf("edge: pre-issue %s: republishing this box's certificate failed: %v — retrying next pass", host, err)
		return true
	}
	p.mu.Lock()
	p.putAt[host] = now
	p.mu.Unlock()
	log.Printf("edge: pre-issue %s: republished this box's current certificate to %s", host, certPrefix)
	return true
}

func (p *preIssuer) backingOff(host string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	next, ok := p.nextAttempt[host]
	return ok && now.Before(next)
}

// spend takes one order from the hourly budget, or reports that it is spent.
func (p *preIssuer) spend(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	cut := 0
	for cut < len(p.ordered) && now.Sub(p.ordered[cut]) >= time.Hour {
		cut++
	}
	p.ordered = p.ordered[cut:]
	if len(p.ordered) >= preIssueOrdersPerHour {
		return false
	}
	p.ordered = append(p.ordered, now)
	return true
}

// forget drops bookkeeping for names that are no longer candidates, so the
// maps track the claim set rather than every name ever attached.
func (p *preIssuer) forget(hosts []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for h := range p.nextAttempt {
		if !slices.Contains(hosts, h) {
			delete(p.nextAttempt, h)
		}
	}
	for h := range p.putAt {
		if !slices.Contains(hosts, h) {
			delete(p.putAt, h)
		}
	}
	for h := range p.tried {
		if !slices.Contains(hosts, h) {
			delete(p.tried, h)
		}
	}
}

// logClaimsFailure says a failed claims read at most hourly: it repeats every
// minute for as long as the bucket is unreachable.
func (p *preIssuer) logClaimsFailure(err error) {
	now := p.now()
	p.mu.Lock()
	quiet := now.Sub(p.lastClaimLog) < time.Hour
	if !quiet {
		p.lastClaimLog = now
	}
	p.mu.Unlock()
	if !quiet {
		log.Printf("edge: pre-issue: reading the domain claims failed: %v — no certificates are issued before DNS moves until it reads again", err)
	}
}
