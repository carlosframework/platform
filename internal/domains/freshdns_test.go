package domains_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/carlosframework/platform/internal/domains"
)

// fakeAuthority is a nameserver on loopback for zone. It answers SOA
// queries itself, as a real server for zone would: the apex's SOA with
// authority, an authoritative NODATA inside the zone, REFUSED outside it.
// An empty zone hands SOA queries to answer too. answer builds the reply
// to every other query; returning false drops the
// query. A nil answer is a silent server that drops everything.
type fakeAuthority struct {
	addr    string
	queries atomic.Int32
	asked   atomic.Value // last A question name
}

func soaRecord(zone string) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(zone + "."), Type: dnsmessage.TypeSOA, Class: dnsmessage.ClassINET, TTL: 300},
		Body: &dnsmessage.SOAResource{NS: dnsmessage.MustNewName("ns1." + zone + "."), MBox: dnsmessage.MustNewName("hostmaster." + zone + "."),
			Serial: 1, Refresh: 3600, Retry: 600, Expire: 86400, MinTTL: 1800},
	}
}

func startAuthority(t *testing.T, zone string, answer func(q dnsmessage.Question, reply *dnsmessage.Message) bool) *fakeAuthority {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	fa := &fakeAuthority{addr: pc.LocalAddr().String()}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			fa.queries.Add(1)
			if answer == nil {
				continue
			}
			qq := q.Questions[0]
			reply := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true}, Questions: q.Questions}
			if qq.Type == dnsmessage.TypeSOA && zone != "" {
				qn := strings.TrimSuffix(qq.Name.String(), ".")
				switch {
				case qn == zone:
					reply.Authoritative = true
					reply.Answers = []dnsmessage.Resource{soaRecord(zone)}
				case strings.HasSuffix(qn, "."+zone):
					reply.Authoritative = true
					reply.Authorities = []dnsmessage.Resource{soaRecord(zone)}
				default:
					reply.RCode = dnsmessage.RCodeRefused
				}
			} else {
				fa.asked.Store(qq.Name.String())
				if !answer(qq, &reply) {
					continue
				}
			}
			out, err := reply.Pack()
			if err != nil {
				t.Errorf("pack reply: %v", err)
				return
			}
			pc.WriteTo(out, from)
		}
	}()
	return fa
}

func authoritative(rrs ...dnsmessage.Resource) func(dnsmessage.Question, *dnsmessage.Message) bool {
	return func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		r.Answers = rrs
		return true
	}
}

func aRecord(name, ip string) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 300},
		Body:   &dnsmessage.AResource{A: netip.MustParseAddr(ip).As4()},
	}
}

func cnameRecord(name, target string) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeCNAME, Class: dnsmessage.ClassINET, TTL: 300},
		Body:   &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(target)},
	}
}

var errNotFound = &net.DNSError{Err: "no such host", IsNotFound: true}

// world is the cached half and the network a FreshResolver sees: which
// names have NS sets, what the nameserver hosts and other names resolve to,
// and which loopback server each public nameserver address reaches. Every
// address Dial is asked for is recorded.
type world struct {
	ns     map[string][]string       // zone -> NS hosts
	hosts  map[string][]string       // name -> addresses (the cache)
	routes map[string]*fakeAuthority // "ip:53" -> server
	cnames map[string]string         // name -> cached canonical name
	mu     sync.Mutex
	dialed []string
	cached []string // every name the cached resolver was asked about, in order
}

// note records a cached-resolver query for name.
func (w *world) note(name string) {
	w.mu.Lock()
	w.cached = append(w.cached, strings.TrimSuffix(name, "."))
	w.mu.Unlock()
}

// cachedFor counts the cached-resolver queries sent for name.
func (w *world) cachedFor(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.cached {
		if c == name {
			n++
		}
	}
	return n
}

func (w *world) resolver(now *time.Time) *domains.FreshResolver {
	return &domains.FreshResolver{
		LookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
			w.note(name)
			hs, ok := w.ns[name]
			if !ok {
				return nil, errNotFound
			}
			var out []*net.NS
			for _, h := range hs {
				out = append(out, &net.NS{Host: h})
			}
			return out, nil
		},
		LookupHost: func(_ context.Context, host string) ([]string, error) {
			w.note(host)
			if a, ok := w.hosts[strings.TrimSuffix(host, ".")]; ok {
				return a, nil
			}
			return nil, errNotFound
		},
		LookupCNAME: func(_ context.Context, host string) (string, error) {
			w.note(host)
			if c, ok := w.cnames[host]; ok {
				return c, nil
			}
			return "", errNotFound
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			w.mu.Lock()
			w.dialed = append(w.dialed, address)
			w.mu.Unlock()
			fa, ok := w.routes[address]
			if !ok {
				return nil, errors.New("no route to " + address)
			}
			var d net.Dialer
			return d.DialContext(ctx, network, fa.addr)
		},
		Timeout:        2 * time.Second,
		AttemptTimeout: 300 * time.Millisecond,
		Now:            func() time.Time { return *now },
	}
}

// oneZone is example.com served by fa at a public test address.
func oneZone(fa *fakeAuthority) *world {
	return &world{
		ns: map[string][]string{"example.com": {"ns1.example.com."}},
		hosts: map[string][]string{
			"ns1.example.com":    {"192.0.2.53"},
			"edge.oncarlos.test": {edgeIP},
		},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": fa},
	}
}

func clock() *time.Time { t := time.Unix(1000, 0); return &t }

func TestFreshResolverReadsTheAuthoritativeA(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(aRecord("shop.example.com.", edgeIP)))
	ips, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	if got := fa.asked.Load(); got != "shop.example.com." {
		t.Fatalf("authority asked for %v, want shop.example.com.", got)
	}
}

func TestFreshResolverFollowsAnOutOfZoneCNAME(t *testing.T) {
	// The usual custom-domain setup: the customer's zone holds only the
	// CNAME, and the target is ours.
	fa := startAuthority(t, "example.com", authoritative(cnameRecord("shop.example.com.", "edge.oncarlos.test.")))
	ips, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s] via the CNAME target", ips, err, edgeIP)
	}
}

func TestFreshResolverReportsAuthoritativeNXDOMAIN(t *testing.T) {
	fa := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		r.RCode = dnsmessage.RCodeNameError
		return true
	})
	_, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com")
	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Fatalf("Resolve error = %v, want a not-found DNSError", err)
	}
}

func TestFreshResolverIgnoresNonAuthoritativeAnswers(t *testing.T) {
	fa := startAuthority(t, "example.com", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Answers = []dnsmessage.Resource{aRecord(q.Name.String(), edgeIP)}
		return true
	})
	if ips, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want an error for a non-authoritative answer", ips)
	}
}

func TestFreshResolverRejectsAnswersForOtherNames(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(aRecord("other.example.com.", edgeIP)))
	if ips, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want an error: the answer names another host", ips)
	}
}

// Astra R1 P2-5: a reply must answer the exact IN A question sent.
func TestFreshResolverRejectsRepliesToOtherQuestions(t *testing.T) {
	cases := map[string]func(*dnsmessage.Message){
		"question type":  func(r *dnsmessage.Message) { r.Questions[0].Type = dnsmessage.TypeAAAA },
		"question class": func(r *dnsmessage.Message) { r.Questions[0].Class = dnsmessage.ClassCHAOS },
		"answer class": func(r *dnsmessage.Message) {
			r.Answers[0].Header.Class = dnsmessage.ClassCHAOS
		},
	}
	for name, mangle := range cases {
		t.Run(name, func(t *testing.T) {
			fa := startAuthority(t, "example.com", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
				r.Authoritative = true
				r.Answers = []dnsmessage.Resource{aRecord(q.Name.String(), edgeIP)}
				mangle(r)
				return true
			})
			if ips, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com"); err == nil {
				t.Fatalf("Resolve = %v, want an error", ips)
			}
		})
	}
}

// Astra R1 P1: nameserver addresses are tenant input. None outside the
// public unicast space is ever dialled.
func TestFreshResolverNeverDialsANonPublicNameserver(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1", "10.0.0.5", "172.16.3.4", "192.168.1.1", "169.254.169.254",
		"100.100.1.1", "0.0.0.0", "::1", "fd00:ec2::254", "fe80::1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "2002:a00:1::1", "240.0.0.1", "198.18.0.1", "192.0.0.8",
	} {
		t.Run(addr, func(t *testing.T) {
			if domains.PublicNameserver(netip.MustParseAddr(addr)) {
				t.Fatalf("%s passes the destination policy", addr)
			}
			w := &world{
				ns:    map[string][]string{"example.com": {"ns1.example.com."}},
				hosts: map[string][]string{"ns1.example.com": {addr}},
			}
			if _, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
				t.Fatal("Resolve succeeded")
			}
			if len(w.dialed) != 0 {
				t.Fatalf("dialled %v", w.dialed)
			}
		})
	}
	for _, addr := range []string{"192.0.2.53", "8.8.8.8", "2606:4700::6810:84e5"} {
		if !domains.PublicNameserver(netip.MustParseAddr(addr)) {
			t.Errorf("%s refused by the destination policy", addr)
		}
	}
}

// Astra R1 P2-3: a silent server costs one attempt, not the whole lookup.
func TestFreshResolverMovesPastASilentServer(t *testing.T) {
	silent := startAuthority(t, "example.com", nil)
	healthy := startAuthority(t, "example.com", authoritative(aRecord("shop.example.com.", edgeIP)))
	w := &world{
		ns:     map[string][]string{"example.com": {"ns1.example.com."}},
		hosts:  map[string][]string{"ns1.example.com": {"192.0.2.1", "192.0.2.2"}},
		routes: map[string]*fakeAuthority{"192.0.2.1:53": silent, "192.0.2.2:53": healthy},
	}
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the healthy server's answer", ips, err)
	}
}

// Astra R1 P2-2: a cached CNAME at the name makes the nearest NS set the
// CNAME target's zone. Its refusal must pass the question up to the zone
// that really holds the name.
func TestFreshResolverClimbsPastAWrongZone(t *testing.T) {
	wrong := startAuthority(t, "oldprovider.net", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.RCode = dnsmessage.RCodeRefused
		return true
	})
	right := startAuthority(t, "example.com", authoritative(aRecord("shop.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"shop.example.com": {"ns.oldprovider.net."},
			"example.com":      {"ns1.example.com."},
		},
		hosts: map[string][]string{
			"ns.oldprovider.net": {"192.0.2.9"},
			"ns1.example.com":    {"192.0.2.53"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.9:53": wrong, "192.0.2.53:53": right},
	}
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the enclosing zone's answer", ips, err)
	}
}

// Astra R1 P2-6: only a completed chain is an answer.
func TestFreshResolverRefusesBrokenCNAMEChains(t *testing.T) {
	cases := map[string][]dnsmessage.Resource{
		"loop": {
			cnameRecord("shop.example.com.", "a.example.com."),
			cnameRecord("a.example.com.", "shop.example.com."),
		},
		// An in-zone target with no address here: the cache may hold an
		// old one for it, so there is no cached fallback.
		"in-zone NODATA": {cnameRecord("shop.example.com.", "www.example.com.")},
	}
	for name, rrs := range cases {
		t.Run(name, func(t *testing.T) {
			fa := startAuthority(t, "example.com", authoritative(rrs...))
			w := oneZone(fa)
			w.hosts["www.example.com"] = []string{edgeIP} // stale cache
			w.hosts["a.example.com"] = []string{edgeIP}
			if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
				t.Fatalf("Resolve = %v, want an error", ips)
			}
		})
	}
	long := []dnsmessage.Resource{}
	prev := "shop.example.com."
	for i := 0; i < 12; i++ {
		next := "hop" + string(rune('a'+i)) + ".example.com."
		long = append(long, cnameRecord(prev, next))
		prev = next
	}
	long = append(long, aRecord(prev, edgeIP))
	fa := startAuthority(t, "example.com", authoritative(long...))
	if ips, err := oneZone(fa).resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve over a 12-hop chain = %v, want an error", ips)
	}
}

func TestFreshResolverBacksOffAfterAFailure(t *testing.T) {
	fa := startAuthority(t, "example.com", nil)
	now := clock()
	r := oneZone(fa).resolver(now)
	if _, err := r.Resolve("shop.example.com"); err == nil {
		t.Fatal("first Resolve against a dead server succeeded")
	}
	sent := fa.queries.Load()
	if sent == 0 {
		t.Fatal("no query reached the server")
	}
	*now = now.Add(10 * time.Minute)
	if _, err := r.Resolve("shop.example.com"); err == nil {
		t.Fatal("Resolve inside the backoff succeeded")
	}
	if fa.queries.Load() != sent {
		t.Fatalf("Resolve inside the backoff queried again (%d -> %d)", sent, fa.queries.Load())
	}
	*now = now.Add(time.Hour)
	_, _ = r.Resolve("shop.example.com")
	if fa.queries.Load() == sent {
		t.Fatal("Resolve after the backoff did not query again")
	}
}

func TestFreshResolverStopsAtTheTopLevel(t *testing.T) {
	// No zone found below the TLD: an error, and the TLD's own servers are
	// never asked (they would only refer us back down).
	var asked []string
	r := &domains.FreshResolver{
		LookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
			asked = append(asked, name)
			if name == "org" {
				return []*net.NS{{Host: "tld.org."}}, nil
			}
			return nil, errNotFound
		},
		LookupHost: func(context.Context, string) ([]string, error) { return nil, errNotFound },
		Timeout:    500 * time.Millisecond,
	}
	if _, err := r.Resolve("a.b.nowhere.org"); err == nil {
		t.Fatal("Resolve with no zone succeeded")
	}
	for _, n := range asked {
		if n == "org" {
			t.Fatalf("asked the TLD for NS: %v", asked)
		}
	}
}

func TestFreshResolverSkipsSpecialUseNames(t *testing.T) {
	// The box carries sidecar routes under .internal; nobody can hold a
	// public zone there, so they cost no lookup at all.
	r := &domains.FreshResolver{
		LookupNS: func(context.Context, string) ([]*net.NS, error) {
			t.Fatal("LookupNS called for a special-use name")
			return nil, nil
		},
		LookupHost: func(context.Context, string) ([]string, error) { return nil, errNotFound },
	}
	for _, h := range []string{"bot.app.acct.sidecar.internal", "printer.local", "localhost", "x.invalid"} {
		if _, err := r.Resolve(h); err == nil {
			t.Fatalf("Resolve(%s) succeeded", h)
		}
	}
}

// Astra R2 P2-1: a cached CNAME at the name hands LookupNS the target's
// servers. A server that is not the name's authority must never supply the
// answer, even when it marks its reply authoritative.
func TestFreshResolverNeverTrustsAWrongZoneServer(t *testing.T) {
	wrong := startAuthority(t, "oldprovider.net", authoritative(aRecord("shop.example.com.", edgeIP)))
	right := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		r.RCode = dnsmessage.RCodeNameError
		return true
	})
	w := &world{
		ns: map[string][]string{
			"shop.example.com": {"ns.oldprovider.net."},
			"example.com":      {"ns1.example.com."},
		},
		hosts: map[string][]string{
			"ns.oldprovider.net": {"192.0.2.9"},
			"ns1.example.com":    {"192.0.2.53"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.9:53": wrong, "192.0.2.53:53": right},
	}
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if !isNotFoundErr(err) {
		t.Fatalf("Resolve = %v, %v; want the real zone's NXDOMAIN, not the wrong zone's address", ips, err)
	}
}

// A level the cache already knows to be an alias is not a zone: its
// (silent, here) servers are never dialled, so they cannot use up the time.
func TestFreshResolverSkipsAnAliasedLevel(t *testing.T) {
	silent := startAuthority(t, "oldprovider.net", nil)
	right := startAuthority(t, "example.com", authoritative(aRecord("shop.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"shop.example.com": {"ns.oldprovider.net."},
			"example.com":      {"ns1.example.com."},
		},
		hosts: map[string][]string{
			"ns.oldprovider.net": {"192.0.2.9", "192.0.2.10"},
			"ns1.example.com":    {"192.0.2.53"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.9:53": silent, "192.0.2.10:53": silent, "192.0.2.53:53": right},
		cnames: map[string]string{"shop.example.com": "old-provider.net."},
	}
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	for _, d := range w.dialed {
		if d != "192.0.2.53:53" {
			t.Fatalf("dialled %v, want only the real zone's server", w.dialed)
		}
	}
}

// Astra R2 P2-2: with a cached "shop.example.com CNAME example.com",
// LookupNS(shop.example.com) returns example.com's own servers. The zone
// must still come out as example.com, so an in-zone target with no
// address is refused rather than filled in from a stale cache.
func TestFreshResolverInZoneTestUsesTheVerifiedZone(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(cnameRecord("shop.example.com.", "www.example.com.")))
	w := oneZone(fa)
	w.ns["shop.example.com"] = []string{"ns1.example.com."}
	w.hosts["www.example.com"] = []string{edgeIP} // stale cache
	if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want an error: the in-zone target has no address", ips)
	}
}

func isNotFoundErr(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// A sloppy server puts its own apex's SOA in the answer section whatever
// name it is asked about. Only an SOA owned by the asked name verifies a
// zone, or shop.example.com would pass as a zone and www.example.com would
// look out-of-zone, open to the stale cache.
func TestFreshResolverVerifiesTheSOAOwner(t *testing.T) {
	fa := startAuthority(t, "", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		if q.Type == dnsmessage.TypeSOA {
			r.Answers = []dnsmessage.Resource{soaRecord("example.com")}
			return true
		}
		r.Answers = []dnsmessage.Resource{cnameRecord("shop.example.com.", "www.example.com.")}
		return true
	})
	w := oneZone(fa)
	w.ns["shop.example.com"] = []string{"ns1.example.com."}
	w.hosts["www.example.com"] = []string{edgeIP} // stale cache
	if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want an error", ips)
	}
}

// #724 follow-up: the box's own lookups must never plant a "no such name"
// for a hostname that does not exist yet. A cached query for the name
// itself (any type: RFC 2308 caches NXDOMAIN per name) through
// systemd-resolved and the VPC resolver would sit there for the zone's SOA
// minimum, and the cert issuer reads those same caches. So the walk asks
// the parent zones first and the cached resolver hears nothing about the
// name while they answer.
func TestFreshResolverNeverPrimesTheCacheForAMissingName(t *testing.T) {
	fa := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		r.RCode = dnsmessage.RCodeNameError
		return true
	})
	w := oneZone(fa)
	_, err := w.resolver(clock()).Resolve("shop.example.com")
	if !isNotFoundErr(err) {
		t.Fatalf("Resolve error = %v, want the authoritative not-found", err)
	}
	if n := w.cachedFor("shop.example.com"); n != 0 {
		t.Fatalf("cached resolver asked about shop.example.com %d times (%v), want 0", n, w.cached)
	}
}

func TestFreshResolverNeverAsksTheCacheAboutAPresentName(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(cnameRecord("shop.example.com.", "edge.oncarlos.test.")))
	w := oneZone(fa)
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	if n := w.cachedFor("shop.example.com"); n != 0 {
		t.Fatalf("cached resolver asked about shop.example.com %d times (%v), want 0", n, w.cached)
	}
}

// nameAfterParents fails unless every cached query for name came after the
// last cached query for any other level of it: the parent walk is over
// before the name itself is looked at.
func nameAfterParents(t *testing.T, w *world, name string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	firstName, lastParent := -1, -1
	for i, c := range w.cached {
		switch {
		case c == name:
			if firstName < 0 {
				firstName = i
			}
		case strings.HasSuffix(name, "."+c):
			lastParent = i
		}
	}
	if firstName >= 0 && firstName < lastParent {
		t.Fatalf("cached query for %s before the parent walk finished: %v", name, w.cached)
	}
}

// The custom domain is a zone apex with its own A records. No enclosing
// zone below the TLD exists to ask, so the name itself is tried as a zone.
// An apex exists before anyone can attach it, so that query primes nothing.
func TestFreshResolverResolvesAnApex(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(aRecord("example.com.", edgeIP)))
	w := oneZone(fa)
	ips, err := w.resolver(clock()).Resolve("example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
}

// shop.example.co.uk is its own zone. example.co.uk's servers only refer
// down (no authority), so the walk falls through to the name itself, and
// only after every parent level has been tried.
func TestFreshResolverResolvesADelegatedSubZoneApex(t *testing.T) {
	parent := startAuthority(t, "example.co.uk", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		// A referral: no authority, the child's NS in the authority section.
		r.Authorities = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("shop.example.co.uk."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
			Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns.shop.example.co.uk.")},
		}}
		return true
	})
	child := startAuthority(t, "shop.example.co.uk", authoritative(aRecord("shop.example.co.uk.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"example.co.uk":      {"ns.example.co.uk."},
			"shop.example.co.uk": {"ns.shop.example.co.uk."},
		},
		hosts: map[string][]string{
			"ns.example.co.uk":      {"192.0.2.20"},
			"ns.shop.example.co.uk": {"192.0.2.21"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.20:53": parent, "192.0.2.21:53": child},
	}
	ips, err := w.resolver(clock()).Resolve("shop.example.co.uk")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the sub-zone's own answer", ips, err)
	}
	if parent.queries.Load() == 0 {
		t.Fatal("the parent zone was never asked")
	}
	nameAfterParents(t, w, "shop.example.co.uk")
}

// The parent zone's servers are silent: the walk still reaches the name
// itself, after the parents, and the whole lookup stays inside Timeout.
func TestFreshResolverFallsToTheNameWhenParentsAreSilent(t *testing.T) {
	silent := startAuthority(t, "example.com", nil)
	child := startAuthority(t, "shop.example.com", authoritative(aRecord("shop.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"example.com":      {"ns1.example.com."},
			"shop.example.com": {"ns.shop.example.com."},
		},
		hosts: map[string][]string{
			"ns1.example.com":     {"192.0.2.53"},
			"ns.shop.example.com": {"192.0.2.54"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": silent, "192.0.2.54:53": child},
	}
	r := w.resolver(clock())
	start := time.Now()
	ips, err := r.Resolve("shop.example.com")
	if took := time.Since(start); took > r.Timeout+500*time.Millisecond {
		t.Fatalf("Resolve took %s, past Timeout %s", took, r.Timeout)
	}
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the name's own zone's answer", ips, err)
	}
	if silent.queries.Load() == 0 {
		t.Fatal("the parent zone was never asked")
	}
	nameAfterParents(t, w, "shop.example.com")
}

// With every parent level silent and nothing at the name either, the walk
// gives up within Timeout.
func TestFreshResolverSilentEverywhereStaysInsideTimeout(t *testing.T) {
	silent := startAuthority(t, "", nil)
	w := &world{
		ns: map[string][]string{
			"a.b.example.com":   {"ns.a.b.example.com."},
			"b.example.com":     {"ns.b.example.com."},
			"example.com":       {"ns.example.com."},
			"x.a.b.example.com": {"ns.x.example.com."},
		},
		hosts: map[string][]string{
			"ns.a.b.example.com": {"192.0.2.1", "192.0.2.2"},
			"ns.b.example.com":   {"192.0.2.3", "192.0.2.4"},
			"ns.example.com":     {"192.0.2.5", "192.0.2.6"},
			"ns.x.example.com":   {"192.0.2.7"},
		},
		routes: map[string]*fakeAuthority{},
	}
	for _, a := range []string{"192.0.2.1:53", "192.0.2.2:53", "192.0.2.3:53", "192.0.2.4:53", "192.0.2.5:53", "192.0.2.6:53", "192.0.2.7:53"} {
		w.routes[a] = silent
	}
	r := w.resolver(clock())
	start := time.Now()
	if _, err := r.Resolve("x.a.b.example.com"); err == nil {
		t.Fatal("Resolve against silent servers succeeded")
	}
	if took := time.Since(start); took > r.Timeout+500*time.Millisecond {
		t.Fatalf("Resolve took %s, past Timeout %s", took, r.Timeout)
	}
}

// The name-itself attempt has its own allowance: parents that use up
// freshMaxZones (each with an NS set, none holding the name) do not stop
// the walk from trying the name as its own zone.
func TestFreshResolverTriesTheNameAfterTheZoneBudget(t *testing.T) {
	refusing := startAuthority(t, "", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.RCode = dnsmessage.RCodeRefused
		return true
	})
	child := startAuthority(t, "x.a.b.c.example.com", authoritative(aRecord("x.a.b.c.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"a.b.c.example.com":   {"ns.p.example.net."},
			"b.c.example.com":     {"ns.p.example.net."},
			"c.example.com":       {"ns.p.example.net."},
			"example.com":         {"ns.p.example.net."},
			"x.a.b.c.example.com": {"ns.x.example.net."},
		},
		hosts: map[string][]string{
			"ns.p.example.net": {"192.0.2.30"},
			"ns.x.example.net": {"192.0.2.31"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.30:53": refusing, "192.0.2.31:53": child},
	}
	ips, err := w.resolver(clock()).Resolve("x.a.b.c.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the name's own zone's answer", ips, err)
	}
}

// A parent level the cache knows to be an alias is still skipped: its
// (silent) servers are never dialled.
func TestFreshResolverSkipsAnAliasedParent(t *testing.T) {
	silent := startAuthority(t, "oldprovider.net", nil)
	right := startAuthority(t, "example.com", authoritative(aRecord("www.shop.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"shop.example.com": {"ns.oldprovider.net."},
			"example.com":      {"ns1.example.com."},
		},
		hosts: map[string][]string{
			"ns.oldprovider.net": {"192.0.2.9", "192.0.2.10"},
			"ns1.example.com":    {"192.0.2.53"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.9:53": silent, "192.0.2.10:53": silent, "192.0.2.53:53": right},
		cnames: map[string]string{"shop.example.com": "old-provider.net."},
	}
	ips, err := w.resolver(clock()).Resolve("www.shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	for _, d := range w.dialed {
		if d != "192.0.2.53:53" {
			t.Fatalf("dialled %v, want only the real zone's server", w.dialed)
		}
	}
}

// referral answers every non-SOA query like a parent that has delegated the
// name away: no authority, an NS record in the authority section.
func referral(child string) func(dnsmessage.Question, *dnsmessage.Message) bool {
	return func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authorities = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(child + "."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
			Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns." + child + ".")},
		}}
		return true
	}
}

// Astra R1 P2-1 on #724 follow-up: a nonexistent INTERMEDIATE label is
// primed just like the name (RFC 8020 NXDOMAIN cuts deny every descendant).
// The registrable domain is asked first, so neither shop.eu.example.com nor
// eu.example.com reaches the cache when example.com answers.
func TestFreshResolverNestedNameAsksTheRegistrableDomainFirst(t *testing.T) {
	cases := map[string]struct {
		answer func(dnsmessage.Question, *dnsmessage.Message) bool
		found  bool
	}{
		"record absent": {func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
			r.Authoritative = true
			r.RCode = dnsmessage.RCodeNameError
			return true
		}, false},
		"record present": {authoritative(cnameRecord("shop.eu.example.com.", "edge.oncarlos.test.")), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fa := startAuthority(t, "example.com", tc.answer)
			w := oneZone(fa)
			ips, err := w.resolver(clock()).Resolve("shop.eu.example.com")
			if tc.found && (err != nil || len(ips) != 1 || ips[0] != edgeIP) {
				t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
			}
			if !tc.found && !isNotFoundErr(err) {
				t.Fatalf("Resolve error = %v, want the authoritative not-found", err)
			}
			for _, n := range []string{"shop.eu.example.com", "eu.example.com"} {
				if c := w.cachedFor(n); c != 0 {
					t.Fatalf("cached resolver asked about %s %d times (%v), want 0", n, c, w.cached)
				}
			}
		})
	}
}

// eu.example.com is a delegated child zone: the registrable domain only
// refers down, and the walk finds the child.
func TestFreshResolverNestedNameInADelegatedChildZone(t *testing.T) {
	parent := startAuthority(t, "example.com", referral("eu.example.com"))
	child := startAuthority(t, "eu.example.com", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"example.com":    {"ns1.example.com."},
			"eu.example.com": {"ns.eu.example.com."},
		},
		hosts: map[string][]string{
			"ns1.example.com":    {"192.0.2.53"},
			"ns.eu.example.com":  {"192.0.2.40"},
			"edge.oncarlos.test": {edgeIP},
		},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": parent, "192.0.2.40:53": child},
	}
	ips, err := w.resolver(clock()).Resolve("shop.eu.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the child zone's answer", ips, err)
	}
	if w.cachedFor("shop.eu.example.com") != 0 {
		t.Fatalf("cached resolver asked about the name: %v", w.cached)
	}
}

// The registrable domain's servers are silent: the lookup falls through to
// the walk, which does not ask the registrable domain a second time, and
// stays inside Timeout.
func TestFreshResolverSilentRegistrableDomainFallsThrough(t *testing.T) {
	silent := startAuthority(t, "example.com", nil)
	child := startAuthority(t, "eu.example.com", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"example.com":    {"ns1.example.com."},
			"eu.example.com": {"ns.eu.example.com."},
		},
		hosts: map[string][]string{
			"ns1.example.com":   {"192.0.2.53"},
			"ns.eu.example.com": {"192.0.2.40"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": silent, "192.0.2.40:53": child},
	}
	r := w.resolver(clock())
	start := time.Now()
	ips, err := r.Resolve("shop.eu.example.com")
	if took := time.Since(start); took > r.Timeout+500*time.Millisecond {
		t.Fatalf("Resolve took %s, past Timeout %s", took, r.Timeout)
	}
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the child zone's answer", ips, err)
	}
	if n := silent.queries.Load(); n != 1 {
		t.Fatalf("the registrable domain's server got %d queries, want 1 (asked once, not again by the walk)", n)
	}
}

// Where the walk already starts at the registrable domain (the name is an
// apex, a name under a public suffix like co.uk, or a direct child of its
// registrable domain) there is no separate first step: each level is asked
// once, nearest parent first.
func TestFreshResolverRegistrableStepSkippedWhereTheWalkCoversIt(t *testing.T) {
	t.Run("apex", func(t *testing.T) {
		silent := startAuthority(t, "example.com", nil)
		w := oneZone(silent)
		if _, err := w.resolver(clock()).Resolve("example.com"); err == nil {
			t.Fatal("Resolve against a silent apex succeeded")
		}
		if n := silent.queries.Load(); n != 1 {
			t.Fatalf("apex server got %d queries, want 1", n)
		}
	})
	t.Run("under a public suffix", func(t *testing.T) {
		suffix := startAuthority(t, "co.uk", nil)
		apex := startAuthority(t, "shop.co.uk", authoritative(aRecord("shop.co.uk.", edgeIP)))
		w := &world{
			ns: map[string][]string{
				"co.uk":      {"ns.co.uk."},
				"shop.co.uk": {"ns.shop.co.uk."},
			},
			hosts: map[string][]string{
				"ns.co.uk":      {"192.0.2.60"},
				"ns.shop.co.uk": {"192.0.2.61"},
			},
			routes: map[string]*fakeAuthority{"192.0.2.60:53": suffix, "192.0.2.61:53": apex},
		}
		ips, err := w.resolver(clock()).Resolve("shop.co.uk")
		if err != nil || len(ips) != 1 || ips[0] != edgeIP {
			t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
		}
		if len(w.dialed) == 0 || w.dialed[0] != "192.0.2.60:53" {
			t.Fatalf("dialled %v, want co.uk's server first", w.dialed)
		}
		nameAfterParents(t, w, "shop.co.uk")
	})
	t.Run("direct child", func(t *testing.T) {
		silent := startAuthority(t, "example.com", nil)
		w := oneZone(silent)
		if _, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
			t.Fatal("Resolve against a silent zone succeeded")
		}
		if n := silent.queries.Load(); n != 1 {
			t.Fatalf("example.com's server got %d queries, want 1", n)
		}
	})
}

// finalAttemptWorld has example.com only refer down, so shop.example.com is
// decided by the last, name-itself attempt, whose NS set leads to hostile.
func finalAttemptWorld(t *testing.T, hostile *fakeAuthority) *world {
	t.Helper()
	parent := startAuthority(t, "example.com", referral("shop.example.com"))
	return &world{
		ns: map[string][]string{
			"example.com":      {"ns1.example.com."},
			"shop.example.com": {"ns.oldprovider.net."},
		},
		hosts: map[string][]string{
			"ns1.example.com":    {"192.0.2.53"},
			"ns.oldprovider.net": {"192.0.2.9"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": parent, "192.0.2.9:53": hostile},
	}
}

// Astra R1 P2-2 on #724 follow-up: the name-itself attempt is where a
// cached CNAME can hand LookupNS another zone's servers. It must verify the
// zone like every other attempt: an authoritative-looking positive answer
// from a server that does not hold the name is refused.
func TestFreshResolverFinalAttemptNeverTrustsAWrongZoneServer(t *testing.T) {
	wrong := startAuthority(t, "oldprovider.net", authoritative(aRecord("shop.example.com.", edgeIP)))
	w := finalAttemptWorld(t, wrong)
	if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want a refusal of the wrong zone's answer", ips)
	}
	if wrong.queries.Load() == 0 {
		t.Fatal("the final attempt never reached the wrong-zone server")
	}
}

// The same, for a server whose SOA is owned by another name.
func TestFreshResolverFinalAttemptVerifiesTheSOAOwner(t *testing.T) {
	sloppy := startAuthority(t, "", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		if q.Type == dnsmessage.TypeSOA {
			r.Answers = []dnsmessage.Resource{soaRecord("example.com")}
			return true
		}
		r.Answers = []dnsmessage.Resource{aRecord("shop.example.com.", edgeIP)}
		return true
	})
	w := finalAttemptWorld(t, sloppy)
	if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want a refusal: the SOA is not shop.example.com's", ips)
	}
	if sloppy.queries.Load() == 0 {
		t.Fatal("the final attempt never reached the sloppy server")
	}
}

// A name the cache knows to be an alias is not a zone, on the final attempt
// too: its servers are never dialled.
func TestFreshResolverFinalAttemptSkipsAnAliasedName(t *testing.T) {
	hostile := startAuthority(t, "oldprovider.net", authoritative(aRecord("shop.example.com.", edgeIP)))
	w := finalAttemptWorld(t, hostile)
	w.cnames = map[string]string{"shop.example.com": "old-provider.net."}
	if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want an error", ips)
	}
	if hostile.queries.Load() != 0 {
		t.Fatalf("dialled the aliased name's servers: %v", w.dialed)
	}
}

// The registrable domain is silent and the intermediate label is not a
// zone: the walk passes over the registrable domain rather than spend the
// deadline asking it again, and the name's own zone answers.
func TestFreshResolverWalkDoesNotReaskTheRegistrableDomain(t *testing.T) {
	silent := startAuthority(t, "example.com", nil)
	apex := startAuthority(t, "shop.eu.example.com", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
	w := &world{
		ns: map[string][]string{
			"example.com":         {"ns1.example.com."},
			"shop.eu.example.com": {"ns.shop.example.net."},
		},
		hosts: map[string][]string{
			"ns1.example.com":     {"192.0.2.53"},
			"ns.shop.example.net": {"192.0.2.41"},
		},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": silent, "192.0.2.41:53": apex},
	}
	ips, err := w.resolver(clock()).Resolve("shop.eu.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want the name's own zone's answer", ips, err)
	}
	if n := silent.queries.Load(); n != 1 {
		t.Fatalf("the registrable domain's server got %d queries, want 1", n)
	}
}
