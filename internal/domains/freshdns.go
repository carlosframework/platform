package domains

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/publicsuffix"
)

// FreshResolver answers "what does this hostname resolve to right now"
// without any cache in the way (#724). It finds the zone that holds the
// name by asking authoritative servers top-down from the name's registrable
// domain, asks that zone's own nameservers, and trusts only an
// authoritative reply to the exact question it sent. Config.ResolveFresh is
// its Resolve, Config.ResolveUpgrade its ResolveUpgrade, Config.FreshForget
// its Forget, Config.FreshStrike its Strike and Config.FreshRetain its
// Retain.
//
// Why not just skip the box's cache: systemd-resolved is not the only
// cache between us and the customer's zone. The upstream (VPC) resolver
// behind it may hold a "no such name" for the same SOA minimum. Asking the
// zone's own nameservers is the one answer no cache can hold back.
//
// The cached resolver is still used, only for names that exist whatever
// the customer has done yet: the NS set of the registrable domain's parent
// zone (its public suffix or TLD), and of the registrable domain itself
// when the parent gives no delegation (LookupNS), nameserver host
// addresses and a CNAME target outside the zone (in practice the
// deployment's own edge name) (LookupHost). For a new name
// (Resolve) it is never asked about the name or any label between it and
// the registrable domain; see resolve. A published name (ResolveUpgrade)
// exists, so that look may ask it about those too.
//
// The nameservers are named by tenant DNS, so their addresses are tenant
// input: every one passes publicNameserver before a socket is opened, and
// a private, loopback, link-local or otherwise internal address is never
// dialled.
type FreshResolver struct {
	LookupNS   func(ctx context.Context, name string) ([]*net.NS, error)
	LookupHost func(ctx context.Context, host string) ([]string, error)
	// Dial opens the UDP socket to a nameserver that has already passed
	// publicNameserver; nil is a net.Dialer. A seam for tests, which point
	// a public test address at a loopback server.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Timeout bounds one whole Resolve, cached discovery included, and is
	// the deadline every exchange runs under; 0 is 4 s. That is enough for
	// a silent server at AttemptTimeout and a verified answer from the
	// next, or for a few referrals at ordinary latency; a slow, deep
	// delegation runs out of it and fails (closed, into the backoff).
	Timeout time.Duration
	// AttemptTimeout bounds one exchange with one nameserver inside it; 0
	// is 1 s, so a silent server leaves time for the next.
	AttemptTimeout time.Duration
	// Backoff is how long a name whose lookup FAILED is answered with the
	// failure again without asking anyone; 0 is 30 minutes. A dead or lame
	// nameserver would otherwise cost a full Timeout on every pass. Forget
	// ends it early.
	Backoff time.Duration
	// Now is the clock seam; nil is time.Now.
	Now func() time.Time

	mu       sync.Mutex
	failedAt map[string]time.Time
	struck   map[string]int // strikePending or strikeTaken, by name; see Strike
}

// A name's state in the two-strike map: its fresh-first look has failed
// once and the second attempt is still owed (strikePending), or it has
// failed twice in a row and taken the cached look (strikeTaken).
const (
	strikePending = 1
	strikeTaken   = 2
)

// errNoAuthority is a fresh lookup that got no usable authoritative answer.
var errNoAuthority = errors.New("fresh dns: no authoritative answer")

// errBackingOff is a Resolve answered from the failure backoff: nothing was
// sent, so section 4 does not count it against its per-pass budget.
var errBackingOff = errors.New("fresh dns: backing off")

// errNoData is an authoritative "the name exists but has no address
// record": NODATA for A and then for AAAA, each from the verified server
// with the zone's SOA in the authority section (noData). A TXT record at
// the name, a child such as _acme-challenge making it an empty
// non-terminal, or a zone that denies with NODATA instead of "no such name"
// all look like this before the customer adds the record. It is definitive,
// so it never enters the backoff, and section 4 stamps it "" like "no such
// name" without asking the cache: a cached query would plant a per-type
// negative entry for the SOA minimum (RFC 2308), which is #724 again.
var errNoData = errors.New("fresh dns: name exists with no address record")

// definitive reports a fresh result that settles the question: addresses,
// "no such name", or "exists with no address record".
func definitive(err error) bool {
	return err == nil || isNotFound(err) || errors.Is(err, errNoData)
}

const (
	// freshMaxServers bounds the nameserver addresses tried per zone, so a
	// zone of silent servers leaves time for the referral below it.
	freshMaxServers = 2
	// freshMaxZones bounds the referrals (and co-hosted child zones, see
	// zoneHint) followed below the registrable domain: up to four zones in
	// all. Deeper delegation fails the top-down walk. A published name's
	// upgrade look has asked up to freshMaxZones of its nearest zones
	// before that (nearest); a new name falls to the rules in section 4.
	freshMaxZones = 3
	// freshMaxCNAMEs bounds a CNAME chain inside one reply.
	freshMaxCNAMEs = 8
	// freshMaxNSHosts bounds the nameserver hosts looked up through the
	// cache per zone, so a zone listing dozens of hosts cannot spend the
	// Timeout on cached lookups.
	freshMaxNSHosts = 4
	// freshMaxBackoff caps the failure map (past it the oldest go first)
	// and the strike map (see Strike for what goes first there).
	freshMaxBackoff = 4096
)

// freshSkipTLDs are special-use top-level names nobody can hold a public
// zone under (RFC 6761, RFC 8375, RFC 9476 and the ICANN .internal
// reservation). The box carries routes under some of them (sidecar
// hosts are <name>.sidecar.internal); asking about them is pure cost.
var freshSkipTLDs = map[string]bool{
	"internal": true, "local": true, "localhost": true, "invalid": true,
	"onion": true, "arpa": true, "alt": true, "home": true, "lan": true,
}

// freshPublicName reports whether name (lower case, no trailing dot) could
// live in a public zone at all: more than one label, and not under a
// special-use top-level name. Resolve refuses the rest, and dnsVerdicts
// leaves them out before they can take a share of a pass's budget.
func freshPublicName(name string) bool {
	dot := strings.LastIndex(name, ".")
	return dot > 0 && !freshSkipTLDs[name[dot+1:]]
}

// Resolve returns host's addresses as its zone's nameservers give them now,
// found top-down from the registrable domain (resolve). An authoritative
// "no such name" is a *net.DNSError with IsNotFound, the same shape the
// cached resolver gives, so callers classify both alike; a name with no
// address record of either family is errNoData.
func (r *FreshResolver) Resolve(host string) ([]string, error) {
	return r.lookup(host, false)
}

// ResolveUpgrade is the fresh look for a name that is already published,
// so exists. It asks the name's nearest zones FIRST, found by climbing
// from the name through cached NS sets (nearest), and walks top-down from
// the registrable domain only when that gives no definitive answer. Nearest-first because it is the lookup
// main did, so it succeeds wherever main's did, with the whole Timeout to
// do it in: run second, a deep delegation with slow servers left it no time
// and the name backed off for the whole Backoff. Priming is no concern for
// a name that exists, so on this path the cache may also be asked for any
// nameserver host's address (serverAddrs). Section 4 uses it ONLY for names
// whose previous stamp is "pointing"; a new name must never take it, since
// it asks the cache about the name's own levels.
func (r *FreshResolver) ResolveUpgrade(host string) ([]string, error) {
	return r.lookup(host, true)
}

func (r *FreshResolver) lookup(host string, near bool) ([]string, error) {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if !freshPublicName(name) {
		return nil, fmt.Errorf("%w: %s has no public zone", errNoAuthority, name)
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	backoff := r.Backoff
	if backoff == 0 {
		backoff = 30 * time.Minute
	}
	r.mu.Lock()
	t := now()
	for n, at := range r.failedAt {
		if t.Sub(at) >= backoff {
			delete(r.failedAt, n)
		}
	}
	if at, ok := r.failedAt[name]; ok {
		r.mu.Unlock()
		return nil, fmt.Errorf("%w: %w for %s since %s", errNoAuthority, errBackingOff, name, at.UTC().Format(time.RFC3339))
	}
	r.mu.Unlock()

	timeout := r.Timeout
	if timeout == 0 {
		timeout = 4 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var ips []string
	var err error
	if near {
		ips, err = r.nearest(ctx, name)
		if !definitive(err) && ctx.Err() == nil {
			ips, err = r.resolve(ctx, name, true)
		}
	} else {
		ips, err = r.resolve(ctx, name, false)
	}

	if definitive(err) {
		r.mu.Lock()
		delete(r.struck, name)
		r.mu.Unlock()
	} else {
		r.mu.Lock()
		if r.failedAt == nil {
			r.failedAt = map[string]time.Time{}
		}
		for len(r.failedAt) >= freshMaxBackoff {
			oldest, first := "", true
			var oldestAt time.Time
			for n, at := range r.failedAt {
				if first || at.Before(oldestAt) {
					oldest, oldestAt, first = n, at, false
				}
			}
			delete(r.failedAt, oldest)
		}
		r.failedAt[name] = now()
		r.mu.Unlock()
	}
	return ips, err
}

// Forget ends host's failure backoff and its strike, so the next Resolve
// asks again. Section 4 calls it when a name it looked at fresh before
// publication is published by any path: a failure recorded while the name
// was unpublished must never stop the look that keeps it published (Astra
// R2 on #724).
func (r *FreshResolver) Forget(host string) {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	r.mu.Lock()
	delete(r.failedAt, name)
	delete(r.struck, name)
	r.mu.Unlock()
}

// Retain forgets the failure backoff and the strike of every name that is
// not in hosts. Section 4 hands it the deployment's hostnames once per
// pass, so a name that failed once and was then removed gives its place in
// the strike map back; left there, such pending strikes would fill the map
// and send every later failure straight to the cached look (see Strike). A
// name still in hosts keeps both, a pending first strike included.
func (r *FreshResolver) Retain(hosts []string) {
	keep := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		keep[strings.ToLower(strings.TrimSuffix(h, "."))] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for n := range r.failedAt {
		if !keep[n] {
			delete(r.failedAt, n)
		}
	}
	for n := range r.struck {
		if !keep[n] {
			delete(r.struck, n)
		}
	}
}

// Strike is section 4's two-strike rule for a NEW name whose fresh look
// failed (Fable R3 on #724). The first failure in a row is forgiven: its
// backoff is cleared so the next pass asks fresh again, and Strike reports
// false (section 4 then asks nobody else). The second in a row reports true
// and keeps the backoff (section 4 then takes the cached look). A
// definitive fresh answer, or Forget, resets the count.
//
// The map holds at most freshMaxBackoff names. A pending first strike is
// never evicted before its second attempt: forgetting it would hold the
// name a second time and defer its cached look again. When the map is
// full, a name that has already taken its second strike makes room (the
// worst it loses is one held pass after its backoff); when every entry is
// still pending, the new failure is not recorded and counts as the second
// strike, so the name takes the cached look now instead of being held.
// Retain keeps that last case rare: only names the deployment still carries
// hold a place.
func (r *FreshResolver) Strike(host string) (second bool) {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.struck[name] != 0 {
		r.struck[name] = strikeTaken
		return true
	}
	if r.struck == nil {
		r.struck = map[string]int{}
	}
	if len(r.struck) >= freshMaxBackoff {
		taken := ""
		for n, s := range r.struck {
			if s == strikeTaken {
				taken = n
				break
			}
		}
		if taken == "" {
			return true
		}
		delete(r.struck, taken)
	}
	r.struck[name] = strikePending
	delete(r.failedAt, name)
	return false
}

func isNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// registrableDomain is name's ICANN registrable domain: the one label of
// name below its ICANN public suffix (example.com for shop.eu.example.com,
// github.io for shop.api.eu.github.io, shop.co.uk for itself). Private
// public-suffix entries (eu.github.io's own rules) and wildcard rules are
// climbed past until an ICANN entry is found: a private or wildcard
// boundary does not prove the label below it exists, while a customer must
// have registered the ICANN registrable domain for the name to resolve at
// all. With no ICANN entry (an unlisted TLD) it is the last two labels.
// false when name is itself a public suffix.
func registrableDomain(name string) (string, bool) {
	suffix := ""
	for x := name; ; {
		ps, icann := publicsuffix.PublicSuffix(x)
		if icann {
			suffix = ps
			break
		}
		i := strings.Index(ps, ".")
		if i < 0 {
			break
		}
		x = ps[i+1:]
	}
	if suffix == "" {
		labels := strings.Split(name, ".")
		return strings.Join(labels[len(labels)-2:], "."), true
	}
	rest, ok := strings.CutSuffix(name, "."+suffix)
	if !ok {
		return "", false
	}
	return rest[strings.LastIndex(rest, ".")+1:] + "." + suffix, true
}

// resolve finds the zone that holds name and asks it, top-down from the
// registrable domain, without the cached resolver ever hearing about the
// name or any label between it and the registrable domain:
//
//  1. zone = registrableDomain(name). Its servers come from the PARENT
//     zone's delegation, asked for now (delegation): the cached LookupNS
//     finds the parent zone (the public suffix, or the closest name above
//     it with an NS set), one of the parent's servers is verified to hold
//     it and is asked, non-recursively, for the registrable domain's NS
//     set, and its referral names the servers. When the parent gives no
//     usable delegation, the registrable domain's NS set comes from the
//     cached LookupNS instead, as it did before #1383. The suffix, the
//     TLD and a registered domain all exist, so these answers are positive
//     and prime nothing. They are the ONLY cached NS queries on the name's
//     path, and none is for the name or a label below the registrable
//     domain.
//  2. Each of up to freshMaxServers public addresses of the zone's servers
//     is verified to hold zone (verifyZone: an authoritative SOA owned by
//     exactly zone) and then asked for name (ask).
//  3. A definitive answer (addresses, an authoritative not-found, or an
//     authoritative NODATA for A and AAAA carrying zone's SOA) ends the
//     lookup. A REFERRAL (no authority, NS records whose owner is
//     strictly below zone and at or above name) is followed: the owner
//     becomes zone, its servers come from the referral (glue only for
//     nameservers inside the child zone, the cached LookupHost for the
//     rest), and step 2 runs again, verifying the child before trusting
//     it. A HINT (an authoritative empty reply under the SOA of such a
//     child: the server holds the child zone too, see zoneHint) is
//     followed the same way with the servers already in hand, the hinting
//     one first; the cache is asked nothing. At most freshMaxZones
//     referrals and hints together. Anything else from a server (an
//     error, a referral or hint off the path, an unverified zone) moves on
//     to the next server, and when none is left the lookup fails.
//
// Why: the cached resolver (systemd-resolved, then the VPC resolver) caches
// a "no such name" for a NAME, whatever type was asked (RFC 2308 section
// 5), for the zone's SOA minimum, and a resolver doing NXDOMAIN cuts (RFC
// 8020) denies every name below it too. A customer attaches a hostname
// before adding its record, so a cached query for the name, or for a label
// on the way to it that does not exist (eu.example.com), would plant
// exactly that negative entry, and the cert issuer reading the same caches
// would wait it out. Discovering the zone from authoritative servers
// needs no such query. The remaining ways a name gets a cached query are
// outside this function: section 4's cached look after a second fresh
// failure in a row and for names past the per-pass budget.
//
// Why the parent is asked (#1383): a cached NS set outlives a move of the
// domain's DNS hosting. The registry delegates to the new host at once,
// while the box's resolvers go on naming the old host for the old NS set's
// TTL (two days under .uk), and the old host goes on answering, with
// authority, the records it had. Read from the cached NS set, a name that
// points here on the new host is "elsewhere" until that TTL runs out, and
// for a new name that verdict is final. The parent's delegation is the
// authority on where the zone lives, and asking the parent's own servers
// is the one way to read it that no cache can hold back.
//
// upgrade is ResolveUpgrade's walk for a published name: the same walk,
// except that serverAddrs may ask the cache for any nameserver host.
//
// Cost, worst case, all inside Timeout (each exchange also inside
// AttemptTimeout). A zone is asked through up to freshMaxServers servers,
// and a server costs at most three exchanges: SOA, A, and AAAA after a
// NODATA. A zone that hands the walk on does so with its last server's A
// reply, so it costs at most 3 + 2 = 5 (the first server answers NODATA
// and then fails the AAAA exchange, the second refers); the zone the walk
// ends in costs at most 3 + 3 = 6. With 1 + freshMaxZones zones that is
// 3*5 + 6 = 21 authoritative exchanges. A hint costs what a referral does.
// The parent step adds at most 2 for each of freshMaxServers parent
// servers (SOA, then NS), 4, so 25 exchanges. Cached: one LookupNS per
// level of the public suffix (S of them, until one has an NS set; 1 for
// example.com, 1 or 2 for example.co.uk), one more for the registrable
// domain when the parent step falls back, and LookupHost for at most
// freshMaxNSHosts of the parent's nameserver hosts; then LookupHost for at
// most freshMaxNSHosts nameserver hosts per zone (fewer once
// freshMaxServers IPv4 addresses are found; none for a zone reached by a
// hint), and twice that for the registrable domain when the parent's
// delegation names no address we may dial and the cached NS set is used
// after it, 20 in all; and one LookupHost per reply that ends in an
// out-of-zone CNAME target, which a failed lookup repeats on the next
// server: one in each zone that hands on, two in the last, 5 in all.
// 30 + S cached calls. The maxima need different replies from the same
// servers, so no one lookup reaches them all.
//
// Time: the parent step runs inside HALF of what is left of Timeout when
// the walk starts (2 s of the default 4 s for a new name). That is enough
// for one silent parent server at AttemptTimeout and a referral from the
// next, and it leaves the other half to the fallback when both are silent.
// Whatever the parent step does not use goes to the walk.
//
// ResolveUpgrade adds nearest's share before the walk: up to freshMaxZones
// zones at 6 exchanges each, 18, so 43 exchanges; and one LookupNS per
// level of the name below the registrable domain (L of them, the name
// included; only levels WITH an NS set are capped), plus for each of those
// zones 4 nameserver hosts and 2 CNAME targets, 18, so 48 + S + L cached
// calls.
//
// Verification is what makes a referral or an NS set safe to follow: a
// server only answers once it has shown, with authority, an SOA owned by
// exactly the zone it was found for, so a lame or hostile server for some
// other zone cannot supply the answer, and the in-zone test on a CNAME
// target is tied to the zone that really holds the name.
func (r *FreshResolver) resolve(ctx context.Context, name string, upgrade bool) ([]string, error) {
	zone, ok := registrableDomain(name)
	if !ok {
		return nil, fmt.Errorf("%w: %s is a public suffix", errNoAuthority, name)
	}
	registrable := zone
	servers := r.delegation(ctx, name, registrable, upgrade)
	if len(servers) == 0 {
		// No delegation from the parent, or one that names no address we
		// may dial: the cached NS set, as before #1383.
		nss, err := r.LookupNS(ctx, zone)
		if err != nil || len(nss) == 0 {
			return nil, fmt.Errorf("%w: no NS set for %s", errNoAuthority, zone)
		}
		hosts := make([]string, len(nss))
		for i, ns := range nss {
			hosts[i] = ns.Host
		}
		servers = r.serverAddrs(ctx, name, registrable, zone, hosts, nil, upgrade)
	}
	for referrals := 0; ; referrals++ {
		ips, ref, err := r.askZone(ctx, servers, name, zone)
		if ref == nil {
			return ips, err
		}
		if referrals >= freshMaxZones {
			return nil, fmt.Errorf("%w: delegation to %s is more than %d levels below the registrable domain", errNoAuthority, name, freshMaxZones)
		}
		if ref.hint {
			// The same servers, the one that named the child first. No
			// cached query: nothing new was learned about where to ask.
			for i, s := range servers {
				if s == ref.from {
					servers[0], servers[i] = servers[i], servers[0]
				}
			}
		} else {
			servers = r.serverAddrs(ctx, name, registrable, ref.zone, ref.hosts, ref.glue, upgrade)
		}
		zone = ref.zone
	}
}

// delegation is step 1 of resolve: the addresses of the registrable
// domain's servers, from its delegation as its parent zone gives it now
// (#1383). nil is "no usable delegation, or none of its servers has an
// address we may dial", and the caller falls back to the cached NS set.
//
// The parent zone is the closest name above registrable with an NS set in
// the cached LookupNS: its public suffix when that is a zone of its own
// (com; co.uk, which nic.uk serves apart from uk), else the next name up,
// as far as the TLD (a multi-label suffix that is only a name inside its
// TLD's zone has no NS set). Up to freshMaxServers of the parent's servers
// are verified to hold that zone (verifyZone) and asked for registrable's
// NS set. Only a referral for exactly registrable is taken (referralFrom,
// with registrable as both the name and the one owner allowed), with glue
// only for nameservers inside registrable. Everything else is no
// delegation: a server that fails or does not verify, a truncated reply,
// an answer with authority (a "no such name", or a server that holds both
// zones), a referral to anything but registrable.
//
// The question is the registrable domain's NS set, not the name's A record
// (QNAME minimisation, RFC 9156): the registry's servers answer both with
// the same referral, and need not learn the customer's hostname.
//
// The cache hears only about the suffix's levels and the parent's
// nameserver hosts (a.gtld-servers.net, nsa.nic.uk), which exist whatever
// the customer has done. The whole step runs inside half of what is left
// of ctx's deadline, so a silent parent leaves the fallback its time; that
// includes finding the referred servers' addresses (serverAddrs, which may
// ask the cache for an out-of-zone nameserver host), so a stalled lookup
// of one cannot spend the fallback's half either (Astra R1 on #1383).
func (r *FreshResolver) delegation(ctx context.Context, name, registrable string, upgrade bool) []netip.AddrPort {
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	var hosts []string
	parent := registrable
	for len(hosts) == 0 {
		i := strings.Index(parent, ".")
		if i < 0 || ctx.Err() != nil {
			return nil
		}
		parent = parent[i+1:]
		nss, err := r.LookupNS(ctx, parent)
		if err != nil {
			continue
		}
		for _, ns := range nss {
			hosts = append(hosts, ns.Host)
		}
	}
	for _, s := range r.serverAddrs(ctx, name, registrable, parent, hosts, nil, upgrade) {
		if r.verifyZone(ctx, s, parent) == nil {
			reply, err := r.query(ctx, s, registrable, dnsmessage.TypeNS)
			if err == nil && !reply.Truncated && !reply.Authoritative {
				if ref, err := referralFrom(reply, registrable, parent); err == nil && ref.zone == registrable {
					return r.serverAddrs(ctx, name, registrable, registrable, ref.hosts, ref.glue, upgrade)
				}
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil
}

// nearest is ResolveUpgrade's first look for a published name. It climbs
// the name's levels asking the cached LookupNS at each, as main's lookup
// did: the immediate parent, the name itself (a delegated sub-zone, which
// the parent only refers to), then each ancestor above the parent. A level
// with no NS set is no zone: it is skipped and costs nothing more. A level
// with one is verified and asked like any zone, and up to freshMaxZones of
// those are tried, all inside the same Timeout. So a name with labels that
// are not zones between it and its zone (shop.eu.a.b.c.d.example.com
// served by a.b.c.d.example.com) is found however deep that zone is
// delegated, which the top-down walk alone cannot do past freshMaxZones
// referrals.
//
// The climb stops below the registrable domain, which is left to the
// top-down walk that follows and starts there: a name directly under it
// tries only itself here, and an apex nothing at all (its parent would be
// the public suffix, whose servers this climb never asks; the walk's first
// step asks them for the delegation). The climb asks the cache about
// the name's own levels, which is why only a name that already exists ever
// comes here.
func (r *FreshResolver) nearest(ctx context.Context, name string) ([]string, error) {
	registrable, ok := registrableDomain(name)
	var last error = fmt.Errorf("%w: no zone near %s", errNoAuthority, name)
	if !ok || name == registrable {
		return nil, last
	}
	parent := func(n string) string { return n[strings.Index(n, ".")+1:] }
	levels := []string{name}
	if up := parent(name); up != registrable {
		levels = []string{up, name}
		for up = parent(up); up != registrable && strings.Contains(up, "."); up = parent(up) {
			levels = append(levels, up)
		}
	}
	zones := 0
	for _, zone := range levels {
		nss, err := r.LookupNS(ctx, zone)
		if err == nil && len(nss) > 0 {
			hosts := make([]string, len(nss))
			for i, ns := range nss {
				hosts[i] = ns.Host
			}
			ips, ref, err := r.askZone(ctx, r.serverAddrs(ctx, name, registrable, zone, hosts, nil, true), name, zone)
			if ref == nil && definitive(err) {
				return ips, err
			}
			if err != nil {
				last = err
			}
			if zones++; zones >= freshMaxZones {
				break
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// askZone asks servers, which the caller found for zone, about name, one
// at a time: each is verified to hold zone first. It returns the first
// definitive answer, valid referral or valid hint, else the last failure.
func (r *FreshResolver) askZone(ctx context.Context, servers []netip.AddrPort, name, zone string) ([]string, *referral, error) {
	var last error = fmt.Errorf("%w: no public address for any nameserver of %s", errNoAuthority, zone)
	for _, s := range servers {
		if last = r.verifyZone(ctx, s, zone); last == nil {
			ips, ref, err := r.ask(ctx, s, name, zone)
			if ref != nil || definitive(err) {
				return ips, ref, err
			}
			last = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, nil, last
}

// referral is a server's "ask the child zone": the child's apex, its NS
// hosts, and glue addresses for the hosts inside it. A hint is the other
// way a server names a child zone (zoneHint): it has no hosts or glue, only
// the server it came from, which is where the child is looked for first.
type referral struct {
	zone  string
	hosts []string
	glue  map[string][]netip.Addr
	hint  bool
	from  netip.AddrPort
}

// serverAddrs resolves zone's NS hosts (in random order) and keeps up to
// freshMaxServers addresses that pass publicNameserver, IPv4 first: a box
// without a working IPv6 route would otherwise spend its attempts on
// silence. At most freshMaxNSHosts hosts go to the cached LookupHost.
//
// For a NEW name (upgrade false) two kinds of host never reach the cache.
// A host inside a referred zone (glue non-nil) is taken from glue only:
// the cache would be asked about a name below the registrable domain. And
// a host that is name itself or one of its levels below registrable (a
// stale NS entry naming eu.example.com, or the name) is not looked up at
// all, at the registrable domain or on a referral: that label may not
// exist, and the lookup would plant its negative (Astra R3 on #724).
//
// For a published name (upgrade true) neither rule applies: the name
// exists, so there is nothing to prime, and a zone whose only nameserver
// host sits on the name's path (example.com served by eu.example.com, for
// shop.eu.example.com) must still be reachable or the name would be
// unpublished. Glue is used where the referral carries it, the cache for
// every other host.
func (r *FreshResolver) serverAddrs(ctx context.Context, name, registrable, zone string, hosts []string, glue map[string][]netip.Addr, upgrade bool) []netip.AddrPort {
	onPath := func(host string) bool {
		return host == name || (strings.HasSuffix(name, "."+host) && strings.HasSuffix(host, "."+registrable))
	}
	var v4, v6 []netip.AddrPort
	lookups := 0
	for _, i := range rand.Perm(len(hosts)) {
		host := strings.ToLower(strings.TrimSuffix(hosts[i], "."))
		var addrs []netip.Addr
		inChild := glue != nil && (host == zone || strings.HasSuffix(host, "."+zone))
		if inChild && (!upgrade || len(glue[host]) > 0) {
			addrs = glue[host]
		} else if !upgrade && onPath(host) {
			continue
		} else {
			if lookups >= freshMaxNSHosts {
				continue
			}
			lookups++
			found, err := r.LookupHost(ctx, host)
			if err != nil {
				continue
			}
			for _, a := range found {
				if ip, err := netip.ParseAddr(a); err == nil {
					addrs = append(addrs, ip)
				}
			}
		}
		for _, ip := range addrs {
			if !publicNameserver(ip) {
				continue
			}
			ap := netip.AddrPortFrom(ip.Unmap(), 53)
			if ip.Unmap().Is4() {
				v4 = append(v4, ap)
			} else {
				v6 = append(v6, ap)
			}
		}
		if len(v4) >= freshMaxServers {
			break
		}
	}
	out := append(v4, v6...)
	if len(out) > freshMaxServers {
		out = out[:freshMaxServers]
	}
	return out
}

// nonPublic are ranges netip's predicates do not already cover that no
// public nameserver lives in: shared address space (CGNAT, which also holds
// Tailscale addresses), IETF protocol assignments, benchmarking, the
// reserved class E block, and the IPv6 forms that embed an IPv4 address a
// translator could carry into a private network.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// publicNameserver is the destination policy: a fresh lookup only ever
// opens a socket to a globally routable unicast address. Tenant DNS names
// the nameservers, so without it a tenant could point the box's queries at
// its own loopback, the VPC, the metadata service or the tailnet.
func publicNameserver(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// exchange is query for a reply that must carry authority and not be
// truncated. The RCODE is the caller's to read.
func (r *FreshResolver) exchange(ctx context.Context, server netip.AddrPort, name string, qtype dnsmessage.Type) (*dnsmessage.Message, error) {
	reply, err := r.query(ctx, server, name, qtype)
	if err != nil {
		return nil, err
	}
	if !reply.Authoritative {
		return nil, fmt.Errorf("%w: %s is not authoritative for %s", errNoAuthority, server, name)
	}
	if reply.Truncated {
		return nil, fmt.Errorf("%w: truncated reply from %s", errNoAuthority, server)
	}
	return reply, nil
}

// query sends one non-recursive IN query of type qtype for name to server
// and returns the reply to exactly that question, whatever its flags.
func (r *FreshResolver) query(ctx context.Context, server netip.AddrPort, name string, qtype dnsmessage.Type) (*dnsmessage.Message, error) {
	if !publicNameserver(server.Addr()) {
		return nil, fmt.Errorf("%w: refusing non-public nameserver %s", errNoAuthority, server)
	}
	attempt := r.AttemptTimeout
	if attempt == 0 {
		attempt = time.Second
	}
	actx, cancel := context.WithTimeout(ctx, attempt)
	defer cancel()

	fqdn := name + "."
	qname, err := dnsmessage.NewName(fqdn)
	if err != nil {
		return nil, err
	}
	id := uint16(rand.Uint32())
	question := dnsmessage.Question{Name: qname, Type: qtype, Class: dnsmessage.ClassINET}
	query := dnsmessage.Message{Header: dnsmessage.Header{ID: id}, Questions: []dnsmessage.Question{question}}
	packed, err := query.Pack()
	if err != nil {
		return nil, err
	}
	dial := r.Dial
	if dial == nil {
		var d net.Dialer
		dial = d.DialContext
	}
	conn, err := dial(actx, "udp", server.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if deadline, ok := actx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(packed); err != nil {
		return nil, err
	}
	buf := make([]byte, 1500)
	var reply dnsmessage.Message
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		if reply.Unpack(buf[:n]) == nil && reply.Response && reply.ID == id && reply.OpCode == 0 &&
			len(reply.Questions) == 1 && reply.Questions[0].Type == question.Type &&
			reply.Questions[0].Class == question.Class && strings.EqualFold(reply.Questions[0].Name.String(), fqdn) {
			break
		}
		// Not the reply to this question; keep reading until the deadline.
	}
	return &reply, nil
}

// verifyZone checks that server holds zone: an authoritative answer with an
// IN SOA record owned by exactly zone. A server for some other zone (the
// CNAME target's, say) refuses, answers without authority, or puts its own
// apex's SOA in the authority section, and fails this.
func (r *FreshResolver) verifyZone(ctx context.Context, server netip.AddrPort, zone string) error {
	reply, err := r.exchange(ctx, server, zone, dnsmessage.TypeSOA)
	if err != nil {
		return err
	}
	if reply.RCode == dnsmessage.RCodeSuccess {
		for _, rr := range reply.Answers {
			if _, ok := rr.Body.(*dnsmessage.SOAResource); ok && rr.Header.Class == dnsmessage.ClassINET &&
				strings.EqualFold(rr.Header.Name.String(), zone+".") {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: %s does not hold zone %s", errNoAuthority, server, zone)
}

// ask sends one non-recursive IN A query for name to server, which
// verifyZone has shown holds zone, and reads the answer. A truncated reply
// is a failure for this server. A reply without authority is only usable
// as a referral down the name's path (see referralFrom). A CNAME chain in
// an authoritative reply is followed; if it ends outside zone with no
// address in the reply, the target goes to the cached LookupHost. A chain
// that loops, runs past freshMaxCNAMEs, or ends inside zone with no address
// is not an answer. A NODATA for the name itself sends one AAAA query to
// the same server, and an empty reply under a child zone's SOA comes back
// as a hint (see answer).
func (r *FreshResolver) ask(ctx context.Context, server netip.AddrPort, name, zone string) ([]string, *referral, error) {
	reply, err := r.query(ctx, server, name, dnsmessage.TypeA)
	if err != nil {
		return nil, nil, err
	}
	if reply.Truncated {
		return nil, nil, fmt.Errorf("%w: truncated reply from %s", errNoAuthority, server)
	}
	if !reply.Authoritative {
		ref, err := referralFrom(reply, name, zone)
		if err != nil {
			return nil, nil, fmt.Errorf("%w (from %s)", err, server)
		}
		return nil, ref, nil
	}
	return r.answer(ctx, reply, server, name, zone)
}

// referralFrom reads a non-authoritative reply as a delegation. It must
// carry no answer and only NS records, all owned by one child zone that is
// strictly below zone and at or above name: a referral sideways, upward or
// to itself (a loop) is refused. Glue is kept only for NS hosts inside the
// child.
func referralFrom(reply *dnsmessage.Message, name, zone string) (*referral, error) {
	if reply.RCode != dnsmessage.RCodeSuccess || len(reply.Answers) != 0 {
		return nil, fmt.Errorf("%w: no authority for %s", errNoAuthority, name)
	}
	ref := &referral{glue: map[string][]netip.Addr{}}
	for _, rr := range reply.Authorities {
		ns, ok := rr.Body.(*dnsmessage.NSResource)
		if !ok || rr.Header.Class != dnsmessage.ClassINET {
			continue
		}
		owner := strings.ToLower(strings.TrimSuffix(rr.Header.Name.String(), "."))
		if ref.zone == "" {
			ref.zone = owner
		} else if owner != ref.zone {
			return nil, fmt.Errorf("%w: referral for %s names more than one zone", errNoAuthority, name)
		}
		ref.hosts = append(ref.hosts, strings.ToLower(strings.TrimSuffix(ns.NS.String(), ".")))
	}
	if ref.zone == "" {
		return nil, fmt.Errorf("%w: no authority and no referral for %s", errNoAuthority, name)
	}
	if !strings.HasSuffix(ref.zone, "."+zone) || (ref.zone != name && !strings.HasSuffix(name, "."+ref.zone)) {
		return nil, fmt.Errorf("%w: referral to %s is not between %s and %s", errNoAuthority, ref.zone, zone, name)
	}
	for _, rr := range reply.Additionals {
		if rr.Header.Class != dnsmessage.ClassINET {
			continue
		}
		owner := strings.ToLower(strings.TrimSuffix(rr.Header.Name.String(), "."))
		if owner != ref.zone && !strings.HasSuffix(owner, "."+ref.zone) {
			continue
		}
		switch b := rr.Body.(type) {
		case *dnsmessage.AResource:
			ref.glue[owner] = append(ref.glue[owner], netip.AddrFrom4(b.A))
		case *dnsmessage.AAAAResource:
			ref.glue[owner] = append(ref.glue[owner], netip.AddrFrom16(b.AAAA))
		}
	}
	return ref, nil
}

// noData reports whether reply, which the caller has checked carries
// authority, is a NODATA from zone: success, no answer, and an IN SOA owned
// by exactly zone in the authority section (RFC 2308 section 2.2). Without
// that SOA an empty reply proves nothing about the name (a referral-shaped
// reply, or a server answering for some other zone, looks the same), so it
// is a failure, not a verdict.
func noData(reply *dnsmessage.Message, zone string) bool {
	if reply.RCode != dnsmessage.RCodeSuccess || len(reply.Answers) != 0 {
		return false
	}
	for _, rr := range reply.Authorities {
		if _, ok := rr.Body.(*dnsmessage.SOAResource); ok && rr.Header.Class == dnsmessage.ClassINET &&
			strings.EqualFold(rr.Header.Name.String(), zone+".") {
			return true
		}
	}
	return false
}

// zoneHint reads reply, an authoritative reply to name's A query from a
// server verified for zone, as a DISCOVERY HINT: success, no answer, and in
// the authority section one IN SOA whose owner is strictly below zone and
// at or above name. A server that holds both a zone and a child delegated
// from it (example.com and eu.example.com) answers for a name in the child
// from the child, with the child's SOA, and never refers. noData rightly
// refuses that reply as proof of anything: the SOA is not the verified
// zone's. But it names the one place the answer can be, so the caller
// verifies that child like any referred zone (its own SOA, with authority,
// from this server or the zone's others) and asks again under it. The
// reply itself is never trusted: an owner off the name's path is no hint,
// and a child that does not verify is a failure. "" when reply is no hint.
func zoneHint(reply *dnsmessage.Message, name, zone string) string {
	if reply.RCode != dnsmessage.RCodeSuccess || len(reply.Answers) != 0 {
		return ""
	}
	child := ""
	for _, rr := range reply.Authorities {
		if _, ok := rr.Body.(*dnsmessage.SOAResource); !ok || rr.Header.Class != dnsmessage.ClassINET {
			continue
		}
		owner := strings.ToLower(strings.TrimSuffix(rr.Header.Name.String(), "."))
		if child != "" && owner != child {
			return ""
		}
		child = owner
	}
	if !strings.HasSuffix(child, "."+zone) || (child != name && !strings.HasSuffix(name, "."+child)) {
		return ""
	}
	return child
}

// answerAAAA runs after server's NODATA for name's A record: one AAAA
// query to the same verified server. Addresses owned by name are the
// answer (section 4 classifies them with the usual any-edge rule); a
// second NODATA is errNoData; anything else is a failure.
func (r *FreshResolver) answerAAAA(ctx context.Context, server netip.AddrPort, name, zone string) ([]string, error) {
	reply, err := r.exchange(ctx, server, name, dnsmessage.TypeAAAA)
	if err != nil {
		return nil, err
	}
	var ips []string
	if reply.RCode == dnsmessage.RCodeSuccess {
		for _, rr := range reply.Answers {
			if a, ok := rr.Body.(*dnsmessage.AAAAResource); ok && rr.Header.Class == dnsmessage.ClassINET &&
				strings.EqualFold(rr.Header.Name.String(), name+".") {
				ips = append(ips, netip.AddrFrom16(a.AAAA).String())
			}
		}
	}
	if len(ips) > 0 {
		return ips, nil
	}
	if noData(reply, zone) {
		return nil, fmt.Errorf("%w: %s (from %s)", errNoData, name, server)
	}
	return nil, fmt.Errorf("%w: %s gave no usable AAAA answer for %s", errNoAuthority, server, name)
}

// answer reads an authoritative reply to name's A query from server: the
// addresses, a hint to a co-hosted child zone (zoneHint), or an error.
func (r *FreshResolver) answer(ctx context.Context, reply *dnsmessage.Message, server netip.AddrPort, name, zone string) ([]string, *referral, error) {
	fqdn := name + "."
	switch reply.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return nil, nil, &net.DNSError{Err: "no such host", Name: name, Server: server.String(), IsNotFound: true}
	default:
		return nil, nil, fmt.Errorf("%w: %s answered %s for %s", errNoAuthority, server, reply.RCode, name)
	}

	current := fqdn
	seen := map[string]bool{strings.ToLower(current): true}
	for hops := 0; ; hops++ {
		next := ""
		for _, rr := range reply.Answers {
			if c, ok := rr.Body.(*dnsmessage.CNAMEResource); ok && rr.Header.Class == dnsmessage.ClassINET &&
				strings.EqualFold(rr.Header.Name.String(), current) {
				next = strings.ToLower(c.CNAME.String())
				break
			}
		}
		if next == "" {
			break
		}
		if seen[next] || hops >= freshMaxCNAMEs {
			return nil, nil, fmt.Errorf("%w: CNAME chain from %s loops or runs too long", errNoAuthority, name)
		}
		seen[next] = true
		current = next
	}
	var ips []string
	for _, rr := range reply.Answers {
		if a, ok := rr.Body.(*dnsmessage.AResource); ok && rr.Header.Class == dnsmessage.ClassINET &&
			strings.EqualFold(rr.Header.Name.String(), current) {
			ips = append(ips, netip.AddrFrom4(a.A).String())
		}
	}
	if len(ips) > 0 {
		return ips, nil, nil
	}
	target := strings.TrimSuffix(current, ".")
	if target == name {
		// No A record and no CNAME for the name. Only a NODATA carrying the
		// verified zone's SOA says the name exists without one; then the
		// same server is asked for AAAA. Under a child zone's SOA the
		// reply decides nothing, but says where to look.
		if noData(reply, zone) {
			ips, err := r.answerAAAA(ctx, server, name, zone)
			return ips, nil, err
		}
		if child := zoneHint(reply, name, zone); child != "" {
			return nil, &referral{zone: child, hint: true, from: server}, nil
		}
		return nil, nil, fmt.Errorf("%w: %s gave no answer and no SOA of %s for %s", errNoAuthority, server, zone, name)
	}
	if target == zone || strings.HasSuffix(target, "."+zone) {
		// In-zone target this server gave no address for: no fallback to
		// a cache that may hold an old one.
		return nil, nil, fmt.Errorf("%w: %s ends at in-zone %s with no address", errNoAuthority, name, target)
	}
	ips, err := r.LookupHost(ctx, target)
	return ips, nil, err
}
