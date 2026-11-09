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
// name, asks that zone's own nameservers, and trusts only an authoritative
// reply to the exact question it sent. Config.ResolveFresh is its Resolve.
//
// Why not just skip the box's cache: systemd-resolved is not the only
// cache between us and the customer's zone. The upstream (VPC) resolver
// behind it may hold a "no such name" for the same SOA minimum. Asking the
// zone's own nameservers is the one answer no cache can hold back.
//
// The cached resolver (LookupNS, LookupHost) is still used for the names
// around the answer that we are not waiting on: the zone's NS set, the
// nameservers' own addresses, and a CNAME target outside the zone (in
// practice the deployment's own edge name).
//
// The nameservers are named by tenant DNS, so their addresses are tenant
// input: every one passes publicNameserver before a socket is opened, and
// a private, loopback, link-local or otherwise internal address is never
// dialled.
type FreshResolver struct {
	LookupNS   func(ctx context.Context, name string) ([]*net.NS, error)
	LookupHost func(ctx context.Context, host string) ([]string, error)
	// LookupCNAME is the cached resolver's canonical name, used only to
	// skip a level that is an alias; nil skips that shortcut (verifyZone
	// still refuses a wrong zone).
	LookupCNAME func(ctx context.Context, host string) (string, error)
	// Dial opens the UDP socket to a nameserver that has already passed
	// publicNameserver; nil is a net.Dialer. A seam for tests, which point
	// a public test address at a loopback server.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Timeout bounds one whole Resolve; 0 is 4 s: two silent servers at
	// AttemptTimeout each, then a verified zone's two queries.
	Timeout time.Duration
	// AttemptTimeout bounds one nameserver inside it; 0 is 1 s, so a
	// silent server leaves time for the next.
	AttemptTimeout time.Duration
	// Backoff is how long a name whose lookup FAILED is answered with the
	// failure again without asking anyone; 0 is 30 minutes. A dead or lame
	// nameserver would otherwise cost a full Timeout on every pass.
	Backoff time.Duration
	// Now is the clock seam; nil is time.Now.
	Now func() time.Time

	mu       sync.Mutex
	failedAt map[string]time.Time
}

// errNoAuthority is a fresh lookup that got no usable authoritative answer.
var errNoAuthority = errors.New("fresh dns: no authoritative answer")

const (
	// freshMaxServers bounds the nameserver addresses tried per zone, so a
	// zone of silent servers leaves time for the next zone up.
	freshMaxServers = 2
	// freshMaxZones bounds the parent zones tried, nearest first; the
	// registrable domain tried before them and the name itself tried last
	// are not counted. More than one, because a cached
	// CNAME at a parent level can make its NS set belong to the CNAME
	// target's zone, which then refuses, and a delegated sub-zone's parent
	// only refers down.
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

// Resolve returns host's addresses as its zone's nameservers give them now.
// An authoritative "no such name" is a *net.DNSError with IsNotFound, the
// same shape the cached resolver gives, so callers classify both alike.
func (r *FreshResolver) Resolve(host string) ([]string, error) {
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
		return nil, fmt.Errorf("%w for %s (backing off since %s)", errNoAuthority, name, at.UTC().Format(time.RFC3339))
	}
	r.mu.Unlock()

	timeout := r.Timeout
	if timeout == 0 {
		timeout = 4 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ips, err := r.resolve(ctx, name)

	if err != nil && !isNotFound(err) {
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

func isNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// resolve finds the zone that holds name WITHOUT the cached resolver ever
// hearing about a level that may not exist yet, and asks that zone's
// nameservers until one gives a definitive authoritative answer (the
// addresses, or "no such name"). In order:
//
//  1. the name's registrable domain (example.com for shop.eu.example.com),
//     when it is neither the name nor its immediate parent;
//  2. the zones above name, nearest first, skipping the level step 1
//     tried, and stopping below the top level (a TLD's servers only refer
//     back down);
//  3. the name ITSELF, last, only when nothing above gave a definitive
//     answer.
//
// Why: the cached resolver (systemd-resolved, then the VPC resolver) caches
// a "no such name" for a NAME, whatever type was asked (RFC 2308 section
// 5), for the zone's SOA minimum, and a resolver doing NXDOMAIN cuts (RFC
// 8020) denies every name below it too. A customer attaches a hostname
// before adding its record, so a cached LookupCNAME or LookupNS on the
// name, or on a label between it and the registrable domain that does not
// exist (eu.example.com), would plant exactly that negative entry, and the
// cert issuer reading the same caches would wait it out. The registrable
// domain exists before anyone can attach a name under it, so asking the
// cache for its NS set primes nothing.
//
// The guarantee, precisely: for a name under a registrable domain whose
// servers answer it definitively, no cached query carries the name or any
// label between it and the registrable domain. What can still prime: a
// delegated child zone under the registrable domain (its referral sends the
// walk through the intermediate labels, one of which may not exist),
// parents whose servers do not answer (the walk then reaches the name
// itself), and, in section 4, names past the per-pass budget, which get the
// cached look. The name-itself attempt covers a name that is its own zone
// (an apex, or a delegated sub-zone whose parent only refers down); such a
// name exists before anyone attaches it. freshMaxZones bounds step 2 only:
// steps 1 and 3 each have their own allowance, and step 3 gets its turn
// unless the overall deadline (Timeout) has already expired.
//
// A zone is only used once it is VERIFIED: the server about to be asked
// answers, with authority, an SOA record owned by exactly that name. The
// cached LookupNS cannot be trusted to name the zone on its own, because an
// NS query follows a CNAME and Go drops the owner of the records it returns:
// a cached "shop.example.com CNAME old-provider.net" hands back
// old-provider.net's servers as if they were shop.example.com's. Verifying
// at the server keeps every fresh answer, and the in-zone test on a CNAME
// target, tied to the zone that really holds the name. A level the cached
// resolver already knows to be an alias is skipped without asking anyone,
// since a CNAME cannot sit at a zone apex.
func (r *FreshResolver) resolve(ctx context.Context, name string) ([]string, error) {
	last := fmt.Errorf("%w: no zone found for %s", errNoAuthority, name)
	// try asks one level; stop is true at a definitive answer or once the
	// deadline has passed.
	try := func(zone string, zones *int) (stop bool, ips []string, err error) {
		ips, err = r.tryZone(ctx, name, zone, zones)
		if err == nil || isNotFound(err) {
			return true, ips, err
		}
		if !errors.Is(err, errNotAZone) {
			last = err
		}
		return ctx.Err() != nil, nil, last
	}
	parent := name[strings.Index(name, ".")+1:]
	registrable, err := publicsuffix.EffectiveTLDPlusOne(name)
	if err != nil || registrable == name || registrable == parent {
		registrable = ""
	}
	if registrable != "" {
		if stop, ips, err := try(registrable, new(int)); stop {
			return ips, err
		}
	}
	zones := 0
	for zone := parent; strings.Contains(zone, ".") && zones < freshMaxZones; zone = zone[strings.Index(zone, ".")+1:] {
		if zone == registrable {
			continue
		}
		if stop, ips, err := try(zone, &zones); stop {
			return ips, err
		}
	}
	// Nothing above gave a definitive answer. Now the name itself, with
	// its own allowance outside freshMaxZones.
	_, ips, err := try(name, new(int))
	return ips, err
}

// errNotAZone is a level tryZone skipped without asking anyone: a cached
// alias, or no NS set.
var errNotAZone = errors.New("fresh dns: not a zone")

// tryZone asks zone's nameservers about name and returns the first
// definitive answer (addresses, or an authoritative not-found), else the
// last failure, or errNotAZone for a level that is not a zone. *zones
// counts the levels that had an NS set.
func (r *FreshResolver) tryZone(ctx context.Context, name, zone string, zones *int) ([]string, error) {
	if r.aliased(ctx, zone) {
		return nil, errNotAZone
	}
	nss, err := r.LookupNS(ctx, zone)
	if err != nil || len(nss) == 0 {
		return nil, errNotAZone
	}
	*zones++
	servers := r.nameserverAddrs(ctx, nss)
	if len(servers) == 0 {
		return nil, fmt.Errorf("%w: no public address for any nameserver of %s", errNoAuthority, zone)
	}
	var last error
	for _, s := range servers {
		if last = r.verifyZone(ctx, s, zone); last == nil {
			ips, err := r.ask(ctx, s, name, zone)
			if err == nil || isNotFound(err) {
				return ips, err
			}
			last = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// aliased reports whether the cached resolver says zone is a CNAME to some
// other name. Only a definite answer counts; a failed lookup is not one.
func (r *FreshResolver) aliased(ctx context.Context, zone string) bool {
	if r.LookupCNAME == nil {
		return false
	}
	canon, err := r.LookupCNAME(ctx, zone)
	if err != nil || canon == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSuffix(canon, "."), zone)
}

// nameserverAddrs resolves the NS hosts (in random order) through the
// cached resolver and keeps up to freshMaxServers addresses that pass
// publicNameserver, IPv4 first: a box without a working IPv6 route would
// otherwise spend its attempts on silence.
func (r *FreshResolver) nameserverAddrs(ctx context.Context, nss []*net.NS) []netip.AddrPort {
	var v4, v6 []netip.AddrPort
	for _, i := range rand.Perm(len(nss)) {
		addrs, err := r.LookupHost(ctx, nss[i].Host)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ip, err := netip.ParseAddr(a)
			if err != nil || !publicNameserver(ip) {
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

// exchange sends one non-recursive IN query of type qtype for name to
// server and returns the reply to exactly that question, which must carry
// authority and not be truncated. The RCODE is the caller's to read.
func (r *FreshResolver) exchange(ctx context.Context, server netip.AddrPort, name string, qtype dnsmessage.Type) (*dnsmessage.Message, error) {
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
	if !reply.Authoritative {
		return nil, fmt.Errorf("%w: %s is not authoritative for %s", errNoAuthority, server, name)
	}
	if reply.Truncated {
		return nil, fmt.Errorf("%w: truncated reply from %s", errNoAuthority, server)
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
// verifyZone has shown holds zone, and reads the answer. A CNAME chain in
// the reply is followed; if it ends outside zone with no address in the
// reply, the target goes to the cached LookupHost. A chain that loops, runs
// past freshMaxCNAMEs, or ends inside zone with no address is not an
// answer.
func (r *FreshResolver) ask(ctx context.Context, server netip.AddrPort, name, zone string) ([]string, error) {
	reply, err := r.exchange(ctx, server, name, dnsmessage.TypeA)
	if err != nil {
		return nil, err
	}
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
		return nil, &net.DNSError{Err: "no A record", Name: name, Server: server.String(), IsNotFound: true}
	}
	if target == zone || strings.HasSuffix(target, "."+zone) {
		// In-zone target this server gave no address for: no fallback to
		// a cache that may hold an old one.
		return nil, fmt.Errorf("%w: %s ends at in-zone %s with no address", errNoAuthority, name, target)
	}
	return r.LookupHost(ctx, target)
}
