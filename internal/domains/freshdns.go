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
// its Forget and Config.FreshStrike its Strike.
//
// Why not just skip the box's cache: systemd-resolved is not the only
// cache between us and the customer's zone. The upstream (VPC) resolver
// behind it may hold a "no such name" for the same SOA minimum. Asking the
// zone's own nameservers is the one answer no cache can hold back.
//
// The cached resolver is still used, only for names that exist whatever
// the customer has done yet: the registrable domain's NS set (LookupNS),
// nameserver host addresses and a CNAME target outside the zone (in
// practice the deployment's own edge name) (LookupHost). It is never asked
// about the name or any label between it and the registrable domain; see
// resolve.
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
	struck   map[string]bool // names whose last fresh-first look failed once; see Strike
}

// errNoAuthority is a fresh lookup that got no usable authoritative answer.
var errNoAuthority = errors.New("fresh dns: no authoritative answer")

// errBackingOff is a Resolve answered from the failure backoff: nothing was
// sent, so section 4 does not count it against its per-pass budget.
var errBackingOff = errors.New("fresh dns: backing off")

// errNoData is an authoritative "the name exists but has no A record" (an
// AAAA-only name, say). It is definitive, so it never enters the backoff,
// but it is not "no such name": section 4 then gives the name the cached
// look, which sees every address family and primes nothing for a name that
// exists.
var errNoData = errors.New("fresh dns: name exists with no A record")

// definitive reports a fresh result that settles the question: addresses,
// "no such name", or "exists with no A record".
func definitive(err error) bool {
	return err == nil || isNotFound(err) || errors.Is(err, errNoData)
}

const (
	// freshMaxServers bounds the nameserver addresses tried per zone, so a
	// zone of silent servers leaves time for the referral below it.
	freshMaxServers = 2
	// freshMaxZones bounds the referrals followed below the registrable
	// domain: up to four zones in all. Deeper delegation fails the
	// top-down walk; a published name's upgrade look then falls back to
	// its nearest zone (ResolveUpgrade), a new name to the rules in
	// section 4.
	freshMaxZones = 3
	// freshMaxCNAMEs bounds a CNAME chain inside one reply.
	freshMaxCNAMEs = 8
	// freshMaxBackoff caps the failure map; past it the oldest go first.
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
// cached resolver gives, so callers classify both alike; a name with no A
// record is errNoData.
func (r *FreshResolver) Resolve(host string) ([]string, error) {
	return r.lookup(host, false)
}

// ResolveUpgrade is Resolve for a name that is already published, so
// exists: when the top-down walk gives no definitive answer (a delegation
// deeper than freshMaxZones, say) it falls back to the name's nearest zone
// through the cached NS set (nearest), as #724's first fix did. Section 4
// uses it ONLY for names whose previous stamp is "pointing"; a new name
// must never take it, since it asks the cache about the name's own levels.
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
	ips, err := r.resolve(ctx, name)
	if near && !definitive(err) && ctx.Err() == nil {
		ips, err = r.nearest(ctx, name)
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

// Strike is section 4's two-strike rule for a NEW name whose fresh look
// failed (Fable R3 on #724). The first failure in a row is forgiven: its
// backoff is cleared so the next pass asks fresh again, and Strike reports
// false (section 4 then asks nobody else). The second in a row reports true
// and keeps the backoff (section 4 then takes the cached look). A
// definitive fresh answer, or Forget, resets the count.
func (r *FreshResolver) Strike(host string) (second bool) {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.struck[name] {
		return true
	}
	if r.struck == nil {
		r.struck = map[string]bool{}
	}
	if len(r.struck) >= freshMaxBackoff {
		for n := range r.struck {
			delete(r.struck, n)
			break
		}
	}
	r.struck[name] = true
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
//  1. zone = registrableDomain(name). Its NS set comes from the cached
//     LookupNS: the domain is registered, so the answer is positive and
//     primes nothing. This is the ONLY cached NS (or any) query on the
//     name's path.
//  2. Each of up to freshMaxServers public addresses of the zone's servers
//     is verified to hold zone (verifyZone: an authoritative SOA owned by
//     exactly zone) and then asked for name (ask).
//  3. A definitive answer (addresses, or an authoritative not-found) ends
//     the lookup. A REFERRAL (no authority, NS records whose owner is
//     strictly below zone and at or above name) is followed: the owner
//     becomes zone, its servers come from the referral (glue only for
//     nameservers inside the child zone, the cached LookupHost for the
//     rest), and step 2 runs again, verifying the child before trusting
//     it. At most freshMaxZones referrals. Anything else from a server
//     (an error, a referral off the path, an unverified zone) moves on to
//     the next server, and when none is left the lookup fails.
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
// outside this function: section 4's cached fallback after a fresh failure
// and for names past the per-pass budget.
//
// Cost, worst case: 1 + freshMaxZones zones, each up to freshMaxServers
// servers, each an SOA and an A exchange: 16 authoritative exchanges, all
// inside Timeout (each also inside AttemptTimeout). Cached: one LookupNS,
// LookupHost for nameserver hosts until freshMaxServers IPv4 addresses are
// found per zone, and at most one LookupHost for an out-of-zone CNAME
// target.
//
// Verification is what makes a referral or an NS set safe to follow: a
// server only answers once it has shown, with authority, an SOA owned by
// exactly the zone it was found for, so a lame or hostile server for some
// other zone cannot supply the answer, and the in-zone test on a CNAME
// target is tied to the zone that really holds the name.
func (r *FreshResolver) resolve(ctx context.Context, name string) ([]string, error) {
	zone, ok := registrableDomain(name)
	if !ok {
		return nil, fmt.Errorf("%w: %s is a public suffix", errNoAuthority, name)
	}
	nss, err := r.LookupNS(ctx, zone)
	if err != nil || len(nss) == 0 {
		return nil, fmt.Errorf("%w: no NS set for %s", errNoAuthority, zone)
	}
	hosts := make([]string, len(nss))
	for i, ns := range nss {
		hosts[i] = ns.Host
	}
	registrable := zone
	servers := r.serverAddrs(ctx, name, registrable, zone, hosts, nil)
	for referrals := 0; ; referrals++ {
		ips, ref, err := r.askZone(ctx, servers, name, zone)
		if ref == nil {
			return ips, err
		}
		if referrals >= freshMaxZones {
			return nil, fmt.Errorf("%w: delegation to %s is more than %d levels below the registrable domain", errNoAuthority, name, freshMaxZones)
		}
		servers = r.serverAddrs(ctx, name, registrable, ref.zone, ref.hosts, ref.glue)
		zone = ref.zone
	}
}

// nearest is ResolveUpgrade's fallback for a published name: the cached NS
// set of the name's immediate parent, then of the name itself (an apex or
// a delegated sub-zone, which the parent only refers to), each verified
// and asked like any zone, inside the same Timeout. It may ask the cache
// about the name's own levels, which is why only a name that already
// exists ever comes here.
func (r *FreshResolver) nearest(ctx context.Context, name string) ([]string, error) {
	registrable, _ := registrableDomain(name)
	var last error = fmt.Errorf("%w: no zone near %s", errNoAuthority, name)
	for _, zone := range []string{name[strings.Index(name, ".")+1:], name} {
		nss, err := r.LookupNS(ctx, zone)
		if err == nil && len(nss) > 0 {
			hosts := make([]string, len(nss))
			for i, ns := range nss {
				hosts[i] = ns.Host
			}
			ips, ref, err := r.askZone(ctx, r.serverAddrs(ctx, name, registrable, zone, hosts, nil), name, zone)
			if ref == nil && definitive(err) {
				return ips, err
			}
			if err != nil {
				last = err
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
// definitive answer or valid referral, else the last failure.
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
// hosts, and glue addresses for the hosts inside it.
type referral struct {
	zone  string
	hosts []string
	glue  map[string][]netip.Addr
}

// serverAddrs resolves zone's NS hosts (in random order) and keeps up to
// freshMaxServers addresses that pass publicNameserver, IPv4 first: a box
// without a working IPv6 route would otherwise spend its attempts on
// silence. For a referred zone (glue non-nil) a host inside the zone is
// taken from glue only, never the cache: the cache would be asked about a
// name below the registrable domain. A host that is name itself or one of
// its levels below registrable (a stale NS entry naming eu.example.com, or
// the name) is never looked up through the cache at all, at the
// registrable domain or on a referral: that label may not exist, and the
// lookup would plant its negative (Astra R3 on #724). Other hosts go to the
// cached LookupHost.
func (r *FreshResolver) serverAddrs(ctx context.Context, name, registrable, zone string, hosts []string, glue map[string][]netip.Addr) []netip.AddrPort {
	onPath := func(host string) bool {
		return host == name || (strings.HasSuffix(name, "."+host) && strings.HasSuffix(host, "."+registrable))
	}
	var v4, v6 []netip.AddrPort
	for _, i := range rand.Perm(len(hosts)) {
		host := strings.ToLower(strings.TrimSuffix(hosts[i], "."))
		var addrs []netip.Addr
		if glue != nil && (host == zone || strings.HasSuffix(host, "."+zone)) {
			addrs = glue[host]
		} else if onPath(host) {
			continue
		} else {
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
// verifyZone has shown holds zone, and reads the answer. A reply without
// authority is only usable as a referral down the name's path (see
// referralFrom). A CNAME chain in an authoritative reply is followed; if it
// ends outside zone with no address in the reply, the target goes to the
// cached LookupHost. A chain that loops, runs past freshMaxCNAMEs, or ends
// inside zone with no address is not an answer.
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
	ips, err := r.answer(ctx, reply, server, name, zone)
	return ips, nil, err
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

// answer reads an authoritative reply to name's A query from server.
func (r *FreshResolver) answer(ctx context.Context, reply *dnsmessage.Message, server netip.AddrPort, name, zone string) ([]string, error) {
	fqdn := name + "."
	switch reply.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return nil, &net.DNSError{Err: "no such host", Name: name, Server: server.String(), IsNotFound: true}
	default:
		return nil, fmt.Errorf("%w: %s answered %s for %s", errNoAuthority, server, reply.RCode, name)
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
			return nil, fmt.Errorf("%w: CNAME chain from %s loops or runs too long", errNoAuthority, name)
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
		return ips, nil
	}
	target := strings.TrimSuffix(current, ".")
	if target == name {
		// Authoritative, the name exists, and it has no A record.
		return nil, fmt.Errorf("%w: %s (from %s)", errNoData, name, server)
	}
	if target == zone || strings.HasSuffix(target, "."+zone) {
		// In-zone target this server gave no address for: no fallback to
		// a cache that may hold an old one.
		return nil, fmt.Errorf("%w: %s ends at in-zone %s with no address", errNoAuthority, name, target)
	}
	return r.LookupHost(ctx, target)
}
