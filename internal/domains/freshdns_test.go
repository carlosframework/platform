package domains_test

import (
	"context"
	"errors"
	"fmt"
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
	mu     sync.Mutex
	dialed []string
	cached []string // "NS name" or "HOST name", every cached query in order
}

// note records a cached-resolver query of kind ("NS" or "HOST") for name.
func (w *world) note(kind, name string) {
	w.mu.Lock()
	w.cached = append(w.cached, kind+" "+strings.TrimSuffix(name, "."))
	w.mu.Unlock()
}

// cachedFor counts the cached-resolver queries, of any kind, for name.
func (w *world) cachedFor(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.cached {
		if c[strings.Index(c, " ")+1:] == name {
			n++
		}
	}
	return n
}

// noCachedBelow is the #724 guard: the cache heard nothing about name or
// any label between it and registrable, and no NS query went to anything
// but registrable itself.
func noCachedBelow(t *testing.T, w *world, name, registrable string) {
	t.Helper()
	for l := name; l != registrable && strings.Contains(l, "."); l = l[strings.Index(l, ".")+1:] {
		if n := w.cachedFor(l); n != 0 {
			t.Fatalf("cached resolver asked about %s %d times: %v", l, n, w.cached)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.cached {
		if strings.HasPrefix(c, "NS ") && c != "NS "+registrable {
			t.Fatalf("cached NS query other than for %s: %v", registrable, w.cached)
		}
	}
}

func (w *world) resolver(now *time.Time) *domains.FreshResolver {
	return &domains.FreshResolver{
		LookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
			w.note("NS", name)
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
			w.note("HOST", host)
			if a, ok := w.hosts[strings.TrimSuffix(host, ".")]; ok {
				return a, nil
			}
			return nil, errNotFound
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
	w := oneZone(fa)
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	noCachedBelow(t, w, "shop.example.com", "example.com")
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
	w := oneZone(fa)
	_, err := w.resolver(clock()).Resolve("shop.example.com")
	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Fatalf("Resolve error = %v, want a not-found DNSError", err)
	}
	// #724: the record does not exist yet, and nothing of ours asked the
	// cache about it.
	noCachedBelow(t, w, "shop.example.com", "example.com")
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
	// The registrable domain has no NS set: an error. Only the registrable
	// domain is asked for one; never the TLD, never a label below.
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
	if len(asked) != 1 || asked[0] != "nowhere.org" {
		t.Fatalf("asked for NS sets %v, want only [nowhere.org]", asked)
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

// Astra R2 P2-2: an in-zone CNAME target the verified zone gives no
// address for is refused rather than filled in from a stale cache.
func TestFreshResolverInZoneTestUsesTheVerifiedZone(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(cnameRecord("shop.example.com.", "www.example.com.")))
	w := oneZone(fa)
	w.hosts["www.example.com"] = []string{edgeIP} // stale cache
	if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want an error: the in-zone target has no address", ips)
	}
}

func isNotFoundErr(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// The custom domain is its registrable domain, a zone apex with its own A
// records: the walk starts and ends there.
func TestFreshResolverResolvesAnApex(t *testing.T) {
	fa := startAuthority(t, "example.com", authoritative(aRecord("example.com.", edgeIP)))
	w := oneZone(fa)
	ips, err := w.resolver(clock()).Resolve("example.com")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	noCachedBelow(t, w, "example.com", "example.com")
}

func nxdomainAnswer(_ dnsmessage.Question, r *dnsmessage.Message) bool {
	r.Authoritative = true
	r.RCode = dnsmessage.RCodeNameError
	return true
}

// referral answers every non-SOA query as a parent that delegated child:
// no authority, child's NS record (host ns.<child>) in the authority
// section, and glue for it when glueIP is set.
func referral(child, glueIP string) func(dnsmessage.Question, *dnsmessage.Message) bool {
	return func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authorities = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(child + "."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
			Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns." + child + ".")},
		}}
		if glueIP != "" {
			r.Additionals = []dnsmessage.Resource{aRecord("ns."+child+".", glueIP)}
		}
		return true
	}
}

func TestRegistrableDomain(t *testing.T) {
	for name, want := range map[string]string{
		"example.com":                               "example.com",
		"shop.example.com":                          "example.com",
		"shop.eu.example.com":                       "example.com",
		"shop.co.uk":                                "shop.co.uk",
		"shop.example.co.uk":                        "example.co.uk",
		"shop.api.eu.github.io":                     "github.io", // private PSL rules climbed past
		"shop.api.missing.eu.compute.amazonaws.com": "amazonaws.com",
		"shop.example.foo.ck":                       "example.foo.ck", // ICANN wildcard *.ck
		"shop.example.test":                         "example.test",   // unlisted TLD
		"co.uk":                                     "",
	} {
		got, ok := domains.RegistrableDomain(name)
		if want == "" && ok || want != "" && got != want {
			t.Errorf("RegistrableDomain(%s) = %q, %v; want %q", name, got, ok, want)
		}
	}
}

// #724 / Astra R1 P2-1: a nonexistent intermediate label (eu.example.com)
// is primed just like the name, and RFC 8020 NXDOMAIN cuts deny every
// descendant. The registrable domain answers for the whole path, so the
// cache hears about neither.
func TestFreshResolverNestedNameWithAMissingIntermediate(t *testing.T) {
	cases := map[string]struct {
		answer func(dnsmessage.Question, *dnsmessage.Message) bool
		found  bool
	}{
		"record absent":  {nxdomainAnswer, false},
		"record present": {authoritative(cnameRecord("shop.eu.example.com.", "edge.oncarlos.test.")), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := oneZone(startAuthority(t, "example.com", tc.answer))
			ips, err := w.resolver(clock()).Resolve("shop.eu.example.com")
			if tc.found && (err != nil || len(ips) != 1 || ips[0] != edgeIP) {
				t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
			}
			if !tc.found && !isNotFoundErr(err) {
				t.Fatalf("Resolve error = %v, want the authoritative not-found", err)
			}
			noCachedBelow(t, w, "shop.eu.example.com", "example.com")
		})
	}
}

// Astra R2 P1-2: public-suffix entries outside the ICANN section, and
// wildcard rules, do not prove the label below them exists. The walk
// starts at the ICANN registrable domain, and the absent labels between
// it and the name never reach the cache.
func TestFreshResolverPrivateAndWildcardSuffixes(t *testing.T) {
	for name, reg := range map[string]string{
		"shop.api.eu.github.io":                     "github.io",
		"shop.api.missing.eu.compute.amazonaws.com": "amazonaws.com",
		"shop.example.foo.ck":                       "example.foo.ck",
	} {
		t.Run(name, func(t *testing.T) {
			fa := startAuthority(t, reg, nxdomainAnswer)
			w := &world{
				ns:     map[string][]string{reg: {"ns1." + reg + "."}},
				hosts:  map[string][]string{"ns1." + reg: {"192.0.2.53"}},
				routes: map[string]*fakeAuthority{"192.0.2.53:53": fa},
			}
			if _, err := w.resolver(clock()).Resolve(name); !isNotFoundErr(err) {
				t.Fatalf("Resolve error = %v, want the authoritative not-found", err)
			}
			noCachedBelow(t, w, name, reg)
		})
	}
}

// shop.co.uk is its own registrable domain: it is asked directly, and
// co.uk never is.
func TestFreshResolverNameUnderAnICANNSuffix(t *testing.T) {
	fa := startAuthority(t, "shop.co.uk", authoritative(aRecord("shop.co.uk.", edgeIP)))
	w := &world{
		ns:     map[string][]string{"shop.co.uk": {"ns.provider.net."}},
		hosts:  map[string][]string{"ns.provider.net": {"192.0.2.61"}},
		routes: map[string]*fakeAuthority{"192.0.2.61:53": fa},
	}
	ips, err := w.resolver(clock()).Resolve("shop.co.uk")
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	if w.cachedFor("co.uk") != 0 {
		t.Fatalf("asked the cache about co.uk: %v", w.cached)
	}
}

// eu.example.com is a delegated child zone: example.com refers down, the
// child is verified and answers. Its nameserver comes from glue when it is
// inside the child (the cache would be asked about a label below the
// registrable domain otherwise) and from the cache when it is not.
func TestFreshResolverFollowsAReferralToTheChildZone(t *testing.T) {
	for _, tc := range []struct {
		name, nsHost, glue string
	}{
		{"in-zone nameserver, glue", "ns.eu.example.com", "192.0.2.40"},
		{"out-of-zone nameserver, cache", "ns.provider.net", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := startAuthority(t, "eu.example.com", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
			parent := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
				r.Authorities = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("eu.example.com."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
					Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName(tc.nsHost + ".")},
				}}
				if tc.glue != "" {
					r.Additionals = []dnsmessage.Resource{aRecord(tc.nsHost+".", tc.glue)}
				}
				return true
			})
			w := oneZone(parent)
			w.hosts["ns.provider.net"] = []string{"192.0.2.40"}
			w.routes["192.0.2.40:53"] = child
			ips, err := w.resolver(clock()).Resolve("shop.eu.example.com")
			if err != nil || len(ips) != 1 || ips[0] != edgeIP {
				t.Fatalf("Resolve = %v, %v; want the child zone's answer", ips, err)
			}
			if child.queries.Load() < 2 {
				t.Fatalf("child got %d queries, want its SOA verified and then the A", child.queries.Load())
			}
			noCachedBelow(t, w, "shop.eu.example.com", "example.com")
		})
	}
}

// A referral is only followed DOWN the name's path. Sideways, upward, to
// the same zone (a loop) or below the name: refused, and the server it
// names is never dialled.
func TestFreshResolverRefusesAReferralOffThePath(t *testing.T) {
	for _, child := range []string{"other.example.com", "com", "example.com", "x.shop.example.com", "example.net"} {
		t.Run(child, func(t *testing.T) {
			hostile := startAuthority(t, "", authoritative(aRecord("shop.example.com.", edgeIP)))
			w := oneZone(startAuthority(t, "example.com", referral(child, "192.0.2.66")))
			w.hosts["ns."+child] = []string{"192.0.2.66"}
			w.routes["192.0.2.66:53"] = hostile
			if ips, err := w.resolver(clock()).Resolve("shop.example.com"); err == nil {
				t.Fatalf("Resolve = %v, want a refusal of the referral to %s", ips, child)
			}
			if hostile.queries.Load() != 0 {
				t.Fatalf("followed the referral to %s: dialled %v", child, w.dialed)
			}
		})
	}
	// A child that refers back up to its parent: a loop, refused.
	t.Run("child refers back up", func(t *testing.T) {
		child := startAuthority(t, "eu.example.com", referral("example.com", "192.0.2.53"))
		w := oneZone(startAuthority(t, "example.com", referral("eu.example.com", "192.0.2.40")))
		w.routes["192.0.2.40:53"] = child
		if ips, err := w.resolver(clock()).Resolve("shop.eu.example.com"); err == nil {
			t.Fatalf("Resolve = %v, want the loop refused", ips)
		}
	})
}

// Delegation deeper than freshMaxZones referrals fails closed: the zone
// past the bound is never asked.
// deepName sits four delegations below example.com, past freshMaxZones.
const deepName = "shop.a.b.c.d.example.com"

// deepWorld is the healthy hierarchy example.com -> d -> c -> b ->
// a.b.c.d.example.com, each its own zone, the last serving deepName
// pointing here. The cache also knows the last zone's NS set, as a
// resolver that has followed the delegation would. last is its server.
func deepWorld(t *testing.T) (w *world, last *fakeAuthority) {
	t.Helper()
	zones := []string{"example.com", "d.example.com", "c.d.example.com", "b.c.d.example.com", "a.b.c.d.example.com"}
	w = &world{
		ns: map[string][]string{
			"example.com":         {"ns1.example.com."},
			"a.b.c.d.example.com": {"ns.provider.net."},
		},
		hosts:  map[string][]string{"ns1.example.com": {"192.0.2.10"}, "ns.provider.net": {"192.0.2.14"}},
		routes: map[string]*fakeAuthority{},
	}
	for i, z := range zones {
		addr := fmt.Sprintf("192.0.2.%d", 10+i)
		var fa *fakeAuthority
		if i+1 < len(zones) {
			fa = startAuthority(t, z, referral(zones[i+1], fmt.Sprintf("192.0.2.%d", 11+i)))
		} else {
			fa = startAuthority(t, z, authoritative(aRecord(deepName+".", edgeIP)))
			last = fa
		}
		w.routes[addr+":53"] = fa
	}
	return w, last
}

func TestFreshResolverBoundsTheReferrals(t *testing.T) {
	w, last := deepWorld(t)
	name := deepName
	if ips, err := w.resolver(clock()).Resolve(name); err == nil {
		t.Fatalf("Resolve = %v, want delegation past the bound refused", ips)
	}
	if last.queries.Load() != 0 {
		t.Fatal("asked the zone past the referral bound")
	}
	noCachedBelow(t, w, name, "example.com")
}

// Astra R3 P1 on #724: ResolveUpgrade, for a published name only, asks the
// name's nearest zone, so a delegation deeper than the top-down walk
// follows, which main reached, still resolves.
func TestFreshResolverUpgradeReachesADeepDelegation(t *testing.T) {
	w, last := deepWorld(t)
	ips, err := w.resolver(clock()).ResolveUpgrade(deepName)
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("ResolveUpgrade = %v, %v; want [%s] from the nearest zone", ips, err, edgeIP)
	}
	if last.queries.Load() == 0 {
		t.Fatal("the nearest zone was never asked")
	}
}

// nodata answers every non-SOA query as zone's server does for a name that
// exists with no record of the type asked: authority, no answer, and
// zone's SOA in the authority section.
func nodata(zone string) func(dnsmessage.Question, *dnsmessage.Message) bool {
	return func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative = true
		r.Authorities = []dnsmessage.Resource{soaRecord(zone)}
		return true
	}
}

// byType answers A queries with a and AAAA queries with aaaa.
func byType(a, aaaa func(dnsmessage.Question, *dnsmessage.Message) bool) func(dnsmessage.Question, *dnsmessage.Message) bool {
	return func(q dnsmessage.Question, r *dnsmessage.Message) bool {
		if q.Type == dnsmessage.TypeAAAA {
			return aaaa(q, r)
		}
		return a(q, r)
	}
}

func aaaaRecord(name, ip string) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeAAAA, Class: dnsmessage.ClassINET, TTL: 300},
		Body:   &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr(ip).As16()},
	}
}

// referralShaped is an authoritative reply with no answer and only NS
// records in the authority section: empty, but no proof of NODATA.
func referralShaped(_ dnsmessage.Question, r *dnsmessage.Message) bool {
	r.Authoritative = true
	r.Authorities = []dnsmessage.Resource{{
		Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("example.com."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
		Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns1.example.com.")},
	}}
	return true
}

// Astra R3 P2-2 and item 1 of the last round: an authoritative "exists, no
// address record" (NODATA for A, then for AAAA from the same server, each
// carrying the zone's SOA) is not "no such name": it is errNoData. It does
// not back off, and the cache hears nothing about the name.
func TestFreshResolverTellsNoDataFromNXDOMAIN(t *testing.T) {
	fa := startAuthority(t, "example.com", nodata("example.com"))
	w := oneZone(fa)
	r := w.resolver(clock())
	_, err := r.Resolve("shop.example.com")
	if err == nil || isNotFoundErr(err) || !errors.Is(err, domains.ErrFreshNoData) {
		t.Fatalf("Resolve error = %v, want errNoData", err)
	}
	if got := fa.queries.Load(); got != 3 {
		t.Fatalf("authority got %d queries, want 3: SOA, A, then AAAA from the same server", got)
	}
	noCachedBelow(t, w, "shop.example.com", "example.com")
	sent := fa.queries.Load()
	_, _ = r.Resolve("shop.example.com")
	if fa.queries.Load() == sent {
		t.Fatal("NODATA put the name into the failure backoff")
	}
}

// After a NODATA for A the same server's AAAA records are the answer.
func TestFreshResolverReadsAAAAAfterNoData(t *testing.T) {
	const edge6 = "2001:db8::7"
	fa := startAuthority(t, "example.com", byType(nodata("example.com"), authoritative(aaaaRecord("shop.example.com.", edge6))))
	w := oneZone(fa)
	ips, err := w.resolver(clock()).Resolve("shop.example.com")
	if err != nil || len(ips) != 1 || ips[0] != edge6 {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edge6)
	}
	noCachedBelow(t, w, "shop.example.com", "example.com")
}

// An empty authoritative reply is NODATA only with the verified zone's own
// SOA in its authority section. Without it, for the A or the AAAA
// question, the lookup is a failure: not errNoData, not "no such name",
// and it backs off.
func TestFreshResolverNoDataNeedsTheZonesSOA(t *testing.T) {
	good := nodata("example.com")
	bad := map[string]func(dnsmessage.Question, *dnsmessage.Message) bool{
		"missing SOA":                   authoritative(),
		"wrong-owner SOA":               nodata("example.net"),
		"SOA of a name below the zone":  nodata("shop.example.com"),
		"referral-shaped authoritative": referralShaped,
		"SOA beside an unrelated answer": func(q dnsmessage.Question, r *dnsmessage.Message) bool {
			r.Authoritative = true
			r.Answers = []dnsmessage.Resource{aRecord("other.example.com.", edgeIP)}
			r.Authorities = []dnsmessage.Resource{soaRecord("example.com")}
			return true
		},
	}
	for name, reply := range bad {
		for q, answer := range map[string]func(dnsmessage.Question, *dnsmessage.Message) bool{
			"A":    byType(reply, good),
			"AAAA": byType(good, reply),
		} {
			t.Run(name+" for "+q, func(t *testing.T) {
				fa := startAuthority(t, "example.com", answer)
				w := oneZone(fa)
				r := w.resolver(clock())
				ips, err := r.Resolve("shop.example.com")
				if err == nil || errors.Is(err, domains.ErrFreshNoData) || isNotFoundErr(err) {
					t.Fatalf("Resolve = %v, %v; want a fresh failure", ips, err)
				}
				sent := fa.queries.Load()
				if _, err := r.Resolve("shop.example.com"); !errors.Is(err, domains.ErrFreshBackingOff) || fa.queries.Load() != sent {
					t.Fatalf("second Resolve = %v after %d more queries, want the backoff", err, fa.queries.Load()-sent)
				}
				noCachedBelow(t, w, "shop.example.com", "example.com")
			})
		}
	}
}

// A truncated reply (TC bit) is a failure for that server, whatever it
// carries: the next server's answer is the one used, and alone it is no
// answer.
func TestFreshResolverTruncatedReplyIsNotAnAnswer(t *testing.T) {
	truncated := func(q dnsmessage.Question, r *dnsmessage.Message) bool {
		r.Authoritative, r.Truncated = true, true
		r.Answers = []dnsmessage.Resource{aRecord(q.Name.String(), "198.51.100.9")}
		return true
	}
	t.Run("next server answers", func(t *testing.T) {
		tc := startAuthority(t, "example.com", truncated)
		healthy := startAuthority(t, "example.com", authoritative(aRecord("shop.example.com.", edgeIP)))
		w := &world{
			ns:     map[string][]string{"example.com": {"ns1.example.com."}},
			hosts:  map[string][]string{"ns1.example.com": {"192.0.2.1", "192.0.2.2"}},
			routes: map[string]*fakeAuthority{"192.0.2.1:53": tc, "192.0.2.2:53": healthy},
		}
		ips, err := w.resolver(clock()).Resolve("shop.example.com")
		if err != nil || len(ips) != 1 || ips[0] != edgeIP {
			t.Fatalf("Resolve = %v, %v; want the second server's [%s]", ips, err, edgeIP)
		}
		if tc.queries.Load() < 2 {
			t.Fatal("the truncating server was never asked for the A record")
		}
	})
	t.Run("alone", func(t *testing.T) {
		w := oneZone(startAuthority(t, "example.com", truncated))
		ips, err := w.resolver(clock()).Resolve("shop.example.com")
		if err == nil || isNotFoundErr(err) || errors.Is(err, domains.ErrFreshNoData) {
			t.Fatalf("Resolve = %v, %v; want a fresh failure", ips, err)
		}
	})
}

// A referral whose authority section names two different NS owners is
// refused, even when both lie on the name's path; neither is dialled.
func TestFreshResolverRefusesAReferralNamingTwoZones(t *testing.T) {
	child := startAuthority(t, "", authoritative(aRecord("shop.b.a.example.com.", edgeIP)))
	parent := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
		for _, owner := range []string{"a.example.com.", "b.a.example.com."} {
			r.Authorities = append(r.Authorities, dnsmessage.Resource{
				Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(owner), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
				Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns.provider.net.")},
			})
		}
		return true
	})
	w := oneZone(parent)
	w.hosts["ns.provider.net"] = []string{"192.0.2.40"}
	w.routes["192.0.2.40:53"] = child
	if ips, err := w.resolver(clock()).Resolve("shop.b.a.example.com"); err == nil {
		t.Fatalf("Resolve = %v, want the two-owner referral refused", ips)
	}
	if child.queries.Load() != 0 || w.cachedFor("ns.provider.net") != 0 {
		t.Fatalf("followed a referral naming two zones: dialled %v, cached %v", w.dialed, w.cached)
	}
}

// Fable R3 P2-5: at most freshMaxNSHosts of a zone's nameserver hosts are
// looked up through the cache, however many it lists.
func TestFreshResolverBoundsNameserverHostLookups(t *testing.T) {
	w := &world{ns: map[string][]string{"example.com": {}}, hosts: map[string][]string{}}
	for i := 0; i < 40; i++ {
		w.ns["example.com"] = append(w.ns["example.com"], fmt.Sprintf("ns%d.provider.net.", i))
	}
	for name, resolve := range map[string]func(*domains.FreshResolver) func(string) ([]string, error){
		"new name":       func(r *domains.FreshResolver) func(string) ([]string, error) { return r.Resolve },
		"published name": func(r *domains.FreshResolver) func(string) ([]string, error) { return r.ResolveUpgrade },
	} {
		t.Run(name, func(t *testing.T) {
			w.cached = nil
			if _, err := resolve(w.resolver(clock()))("shop.example.com"); err == nil {
				t.Fatal("Resolve succeeded with no nameserver address")
			}
			hosts := 0
			for _, c := range w.cached {
				if strings.HasPrefix(c, "HOST ") {
					hosts++
				}
			}
			if hosts != domains.FreshMaxNSHosts {
				t.Fatalf("%d cached nameserver-host lookups, want %d: %v", hosts, domains.FreshMaxNSHosts, w.cached)
			}
		})
	}
}

// Fable P2 of the last round: ResolveUpgrade asks the nearest zone FIRST,
// with the whole Timeout. Here the registrable domain's server is silent
// and one attempt at it is all the Timeout there is: asked first, the
// top-down walk would leave the nearest zone no time.
func TestFreshResolverUpgradeAsksTheNearestZoneFirst(t *testing.T) {
	w, last := deepWorld(t)
	silent := startAuthority(t, "example.com", nil)
	w.routes["192.0.2.10:53"] = silent
	r := w.resolver(clock())
	r.Timeout, r.AttemptTimeout = 400*time.Millisecond, 400*time.Millisecond
	ips, err := r.ResolveUpgrade(deepName)
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("ResolveUpgrade = %v, %v; want [%s] from the nearest zone", ips, err, edgeIP)
	}
	if last.queries.Load() == 0 || silent.queries.Load() != 0 {
		t.Fatalf("nearest zone got %d queries and the registrable domain %d; want the nearest zone alone", last.queries.Load(), silent.queries.Load())
	}
}

// The nearest-zone look leaves the registrable domain to the top-down walk
// (asked once, not twice) and never asks about the TLD.
func TestFreshResolverUpgradeNearestZones(t *testing.T) {
	for name, want := range map[string]string{
		// Directly under the registrable domain: only the name itself is
		// tried as a nearest zone, then the walk.
		"shop.example.com": "NS shop.example.com,NS example.com,HOST ns1.example.com",
		// An apex: the walk alone. Not "NS com".
		"example.com": "NS example.com,HOST ns1.example.com",
		// Deeper: parent, name, then the walk.
		"shop.eu.example.com": "NS eu.example.com,NS shop.eu.example.com,NS example.com,HOST ns1.example.com",
	} {
		t.Run(name, func(t *testing.T) {
			w := oneZone(startAuthority(t, "example.com", authoritative(aRecord(name+".", edgeIP))))
			ips, err := w.resolver(clock()).ResolveUpgrade(name)
			if err != nil || len(ips) != 1 || ips[0] != edgeIP {
				t.Fatalf("ResolveUpgrade = %v, %v; want [%s] from the top-down walk", ips, err, edgeIP)
			}
			if got := strings.Join(w.cached, ","); got != want {
				t.Fatalf("cached queries = %s, want %s", got, want)
			}
		})
	}
}

// onPathWorld is example.com served ONLY by eu.example.com, a host on the
// path of shop.eu.example.com, which points here.
func onPathWorld(t *testing.T) *world {
	t.Helper()
	fa := startAuthority(t, "example.com", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
	return &world{
		ns:     map[string][]string{"example.com": {"eu.example.com."}},
		hosts:  map[string][]string{"eu.example.com": {"192.0.2.53"}},
		routes: map[string]*fakeAuthority{"192.0.2.53:53": fa},
	}
}

// Astra P1 of the last round: the on-path nameserver skip is for new names
// only. A published name's look may ask the cache for any nameserver host,
// at the registrable domain and on a referral (glue-less, in the child).
func TestFreshResolverOnPathSkipIsForNewNamesOnly(t *testing.T) {
	t.Run("registrable NS set", func(t *testing.T) {
		w := onPathWorld(t)
		if ips, err := w.resolver(clock()).Resolve("shop.eu.example.com"); err == nil {
			t.Fatalf("Resolve = %v, want no server for a new name", ips)
		}
		noCachedBelow(t, w, "shop.eu.example.com", "example.com")
		ips, err := w.resolver(clock()).ResolveUpgrade("shop.eu.example.com")
		if err != nil || len(ips) != 1 || ips[0] != edgeIP {
			t.Fatalf("ResolveUpgrade = %v, %v; want [%s]", ips, err, edgeIP)
		}
	})
	t.Run("referral without glue", func(t *testing.T) {
		w := oneZone(startAuthority(t, "example.com", referral("b.a.example.com", "")))
		w.hosts["ns.b.a.example.com"] = []string{"192.0.2.40"}
		w.routes["192.0.2.40:53"] = startAuthority(t, "b.a.example.com", authoritative(aRecord("shop.b.a.example.com.", edgeIP)))
		ips, err := w.resolver(clock()).ResolveUpgrade("shop.b.a.example.com")
		if err != nil || len(ips) != 1 || ips[0] != edgeIP {
			t.Fatalf("ResolveUpgrade = %v, %v; want [%s]", ips, err, edgeIP)
		}
	})
}

// The two-strike map never evicts a pending first strike. Full of them, a
// new failure counts as the second strike and is not recorded.
func TestFreshResolverStrikeMapFullOfPendingStrikes(t *testing.T) {
	r := &domains.FreshResolver{}
	if r.Strike("shop.example.com") {
		t.Fatal("first strike reported as the second")
	}
	for i := 0; i < 2*domains.FreshMaxBackoff; i++ {
		r.Strike(fmt.Sprintf("n%d.example.com", i))
	}
	if got := domains.FreshStrikeState(r, "shop.example.com"); got != 1 {
		t.Fatalf("pending strike state = %d after the map overflowed, want 1 (kept)", got)
	}
	if !r.Strike("late.example.com") {
		t.Fatal("a new failure with the map full of pending strikes was held; want it to count as the second strike")
	}
	if got := domains.FreshStrikeState(r, "late.example.com"); got != 0 {
		t.Fatalf("late name recorded (%d) in a full map", got)
	}
	if !r.Strike("shop.example.com") {
		t.Fatal("the pending strike was forgotten: its second failure was held again")
	}
}

// Names that have taken their second strike are the ones that make room.
func TestFreshResolverStrikeMapEvictsTakenStrikesFirst(t *testing.T) {
	r := &domains.FreshResolver{}
	for i := 0; i < domains.FreshMaxBackoff; i++ {
		r.Strike(fmt.Sprintf("n%d.example.com", i))
	}
	for _, done := range []string{"n7.example.com", "n8.example.com"} {
		if !r.Strike(done) {
			t.Fatalf("%s: second strike not reported", done)
		}
	}
	for _, fresh := range []string{"x.example.com", "y.example.com"} {
		if r.Strike(fresh) {
			t.Fatalf("%s: held expected, a taken strike could make room", fresh)
		}
		if got := domains.FreshStrikeState(r, fresh); got != 1 {
			t.Fatalf("%s state = %d, want 1 (pending)", fresh, got)
		}
	}
	for i := 0; i < domains.FreshMaxBackoff; i++ {
		n := fmt.Sprintf("n%d.example.com", i)
		want := 1
		if i == 7 || i == 8 {
			want = 0
		}
		if got := domains.FreshStrikeState(r, n); got != want {
			t.Fatalf("%s state = %d, want %d: only the taken strikes are evicted", n, got, want)
		}
	}
	if !r.Strike("z.example.com") {
		t.Fatal("no taken strike left to evict: the new failure must count as the second strike")
	}
}

// Astra R3 P2-3 / Fable P3-4: a nameserver host that is the name or one of
// its levels below the registrable domain (a stale NS entry) is never
// looked up through the cache, at the registrable domain or on a referral.
// Every cached query is listed.
func TestFreshResolverNeverLooksUpAnOnPathNameserver(t *testing.T) {
	t.Run("registrable NS set", func(t *testing.T) {
		fa := startAuthority(t, "example.com", nxdomainAnswer)
		w := &world{
			ns:     map[string][]string{"example.com": {"ns.provider.net.", "eu.example.com.", "shop.eu.example.com."}},
			hosts:  map[string][]string{"ns.provider.net": {"192.0.2.53"}},
			routes: map[string]*fakeAuthority{"192.0.2.53:53": fa},
		}
		if _, err := w.resolver(clock()).Resolve("shop.eu.example.com"); !isNotFoundErr(err) {
			t.Fatalf("Resolve error = %v, want the authoritative not-found", err)
		}
		if got := strings.Join(w.cached, ","); got != "NS example.com,HOST ns.provider.net" {
			t.Fatalf("cached queries = %s, want only NS example.com and HOST ns.provider.net", got)
		}
	})
	t.Run("referral NS set", func(t *testing.T) {
		child := startAuthority(t, "b.a.example.com", nxdomainAnswer)
		parent := startAuthority(t, "example.com", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
			for _, h := range []string{"a.example.com.", "ns.provider.net."} {
				r.Authorities = append(r.Authorities, dnsmessage.Resource{
					Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("b.a.example.com."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
					Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName(h)},
				})
			}
			return true
		})
		w := oneZone(parent)
		w.hosts["ns.provider.net"] = []string{"192.0.2.40"}
		w.routes["192.0.2.40:53"] = child
		if _, err := w.resolver(clock()).Resolve("shop.b.a.example.com"); !isNotFoundErr(err) {
			t.Fatalf("Resolve error = %v, want the child's not-found", err)
		}
		if got := strings.Join(w.cached, ","); got != "NS example.com,HOST ns1.example.com,HOST ns.provider.net" {
			t.Fatalf("cached queries = %s, want no lookup of a.example.com", got)
		}
	})
}

// Astra R3 P2-4: Timeout bounds the whole lookup, not only each exchange.
func TestFreshResolverTimeoutBoundsTheWholeLookup(t *testing.T) {
	t.Run("below one attempt", func(t *testing.T) {
		w := oneZone(startAuthority(t, "example.com", nil))
		r := w.resolver(clock())
		r.Timeout, r.AttemptTimeout = 150*time.Millisecond, time.Second
		start := time.Now()
		if _, err := r.Resolve("shop.example.com"); err == nil {
			t.Fatal("Resolve against a silent server succeeded")
		}
		if took := time.Since(start); took > 400*time.Millisecond {
			t.Fatalf("Resolve took %s with Timeout 150ms", took)
		}
	})
	t.Run("timely exchanges, too many of them", func(t *testing.T) {
		// Each zone answers in 120 ms, inside AttemptTimeout; four zones
		// need 480 ms, past the 350 ms Timeout.
		name := "shop.b.c.d.example.com"
		zones := []string{"example.com", "d.example.com", "c.d.example.com", "b.c.d.example.com"}
		w := &world{
			ns:     map[string][]string{"example.com": {"ns1.example.com."}},
			hosts:  map[string][]string{"ns1.example.com": {"192.0.2.10"}},
			routes: map[string]*fakeAuthority{},
		}
		for i, z := range zones {
			var answer func(dnsmessage.Question, *dnsmessage.Message) bool
			if i+1 < len(zones) {
				answer = referral(zones[i+1], fmt.Sprintf("192.0.2.%d", 11+i))
			} else {
				answer = authoritative(aRecord(name+".", edgeIP))
			}
			slow := func(q dnsmessage.Question, r *dnsmessage.Message) bool {
				time.Sleep(120 * time.Millisecond)
				return answer(q, r)
			}
			w.routes[fmt.Sprintf("192.0.2.%d:53", 10+i)] = startAuthority(t, z, slow)
		}
		r := w.resolver(clock())
		r.Timeout, r.AttemptTimeout = 350*time.Millisecond, 300*time.Millisecond
		start := time.Now()
		if ips, err := r.Resolve(name); err == nil {
			t.Fatalf("Resolve = %v, want the overall deadline to stop the walk", ips)
		}
		if took := time.Since(start); took > 600*time.Millisecond {
			t.Fatalf("Resolve took %s with Timeout 350ms", took)
		}
	})
	t.Run("during cached discovery", func(t *testing.T) {
		r := &domains.FreshResolver{
			LookupNS: func(ctx context.Context, _ string) ([]*net.NS, error) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(3 * time.Second):
					return []*net.NS{{Host: "ns1.example.com."}}, nil
				}
			},
			LookupHost: func(context.Context, string) ([]string, error) { return nil, errNotFound },
			Timeout:    150 * time.Millisecond,
		}
		start := time.Now()
		if _, err := r.Resolve("shop.example.com"); err == nil {
			t.Fatal("Resolve succeeded")
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("Resolve took %s: the cached discovery ignored the deadline", took)
		}
	})
}

// Astra R2 P2: every zone is verified before it is trusted, the
// registrable domain's and a referred child's alike. A server for another
// zone, or one whose SOA is owned by another name, offers an
// authoritative-looking positive answer; it is reached, and refused.
func TestFreshResolverVerifiesEveryZone(t *testing.T) {
	hostiles := map[string]func(t *testing.T) *fakeAuthority{
		"wrong zone": func(t *testing.T) *fakeAuthority {
			return startAuthority(t, "oldprovider.net", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
		},
		"SOA owner mismatch": func(t *testing.T) *fakeAuthority {
			return startAuthority(t, "", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
				r.Authoritative = true
				if q.Type == dnsmessage.TypeSOA {
					r.Answers = []dnsmessage.Resource{soaRecord("example.net")}
					return true
				}
				r.Answers = []dnsmessage.Resource{aRecord("shop.eu.example.com.", edgeIP)}
				return true
			})
		},
	}
	for kind, mk := range hostiles {
		t.Run(kind+" at the registrable domain", func(t *testing.T) {
			hostile := mk(t)
			w := oneZone(hostile)
			if ips, err := w.resolver(clock()).Resolve("shop.eu.example.com"); err == nil {
				t.Fatalf("Resolve = %v, want the unverified answer refused", ips)
			}
			if hostile.queries.Load() == 0 {
				t.Fatal("the hostile server was never reached")
			}
		})
		t.Run(kind+" at a referred child", func(t *testing.T) {
			hostile := mk(t)
			w := oneZone(startAuthority(t, "example.com", referral("eu.example.com", "192.0.2.40")))
			w.routes["192.0.2.40:53"] = hostile
			if ips, err := w.resolver(clock()).Resolve("shop.eu.example.com"); err == nil {
				t.Fatalf("Resolve = %v, want the unverified answer refused", ips)
			}
			if hostile.queries.Load() == 0 {
				t.Fatal("the hostile server was never reached")
			}
		})
	}
}

// Glue is tenant input like any nameserver address: a non-public one is
// never dialled.
// A nameserver inside the referred child with no glue is not looked up
// through the cache either (Fable R3 P2-3): the cache would be asked about
// a name below the registrable domain.
func TestFreshResolverNeverDialsNonPublicGlue(t *testing.T) {
	for name, glue := range map[string]string{"non-public glue": "10.0.0.5", "no glue": ""} {
		t.Run(name, func(t *testing.T) {
			w := oneZone(startAuthority(t, "example.com", referral("eu.example.com", glue)))
			w.hosts["ns.eu.example.com"] = []string{"192.0.2.40"}
			w.routes["192.0.2.40:53"] = startAuthority(t, "eu.example.com", authoritative(aRecord("shop.eu.example.com.", edgeIP)))
			if _, err := w.resolver(clock()).Resolve("shop.eu.example.com"); err == nil {
				t.Fatal("Resolve succeeded")
			}
			for _, d := range w.dialed {
				if d != "192.0.2.53:53" {
					t.Fatalf("dialled %v", w.dialed)
				}
			}
			if w.cachedFor("ns.eu.example.com") != 0 {
				t.Fatalf("looked up the in-child nameserver through the cache: %v", w.cached)
			}
			noCachedBelow(t, w, "shop.eu.example.com", "example.com")
		})
	}
}

// The registrable domain's servers are silent: the lookup fails inside
// Timeout and nothing below the registrable domain reaches the cache.
func TestFreshResolverSilentRegistrableFailsInsideTimeout(t *testing.T) {
	w := oneZone(startAuthority(t, "example.com", nil))
	w.hosts["ns1.example.com"] = []string{"192.0.2.53", "192.0.2.54"}
	w.routes["192.0.2.54:53"] = w.routes["192.0.2.53:53"]
	r := w.resolver(clock())
	start := time.Now()
	if _, err := r.Resolve("shop.eu.example.com"); err == nil {
		t.Fatal("Resolve against silent servers succeeded")
	}
	if took := time.Since(start); took > r.Timeout+500*time.Millisecond {
		t.Fatalf("Resolve took %s, past Timeout %s", took, r.Timeout)
	}
	noCachedBelow(t, w, "shop.eu.example.com", "example.com")
}

// Forget ends a name's backoff: the next Resolve asks again.
func TestFreshResolverForgetEndsTheBackoff(t *testing.T) {
	fa := startAuthority(t, "example.com", nil)
	r := oneZone(fa).resolver(clock())
	if _, err := r.Resolve("shop.example.com"); err == nil {
		t.Fatal("Resolve against a dead server succeeded")
	}
	sent := fa.queries.Load()
	r.Forget("Shop.Example.com.")
	_, _ = r.Resolve("shop.example.com")
	if fa.queries.Load() == sent {
		t.Fatal("Resolve after Forget did not ask again")
	}
}
