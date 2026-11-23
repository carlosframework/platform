package domains_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/carlosframework/platform/internal/domains"
)

// #1383: a customer moved example.co.uk's DNS hosting. The registry (co.uk)
// delegates to the new host, which serves an edge address; the box's cached
// resolver still names the OLD host for the NS set, and the old host still
// answers, with authority, the address it had. The fresh look takes the
// delegation from the parent zone, so it asks the new host.

const (
	oldHostIP    = "198.51.100.9" // what the old DNS host still answers
	parentAddr   = "192.0.2.1"
	oldHostAddr  = "192.0.2.2"
	newHostAddr  = "192.0.2.3"
	parentNSHost = "nsa.nic.uk"
)

// questions records every non-SOA question a fake parent was asked.
type questions struct {
	mu  sync.Mutex
	got []string // "<name> <type>"
}

func (q *questions) all() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.got...)
}

// delegating answers as a registry's server: every non-SOA query gets a
// referral (no authority) naming child's nameserver nsHost, with glue when
// glueIP is set. The questions are recorded in qs.
func delegating(qs *questions, child, nsHost, glueIP string) func(dnsmessage.Question, *dnsmessage.Message) bool {
	return func(q dnsmessage.Question, r *dnsmessage.Message) bool {
		qs.mu.Lock()
		qs.got = append(qs.got, q.Name.String()+" "+q.Type.String())
		qs.mu.Unlock()
		r.Authorities = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(child + "."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET, TTL: 300},
			Body:   &dnsmessage.NSResource{NS: dnsmessage.MustNewName(nsHost + ".")},
		}}
		if glueIP != "" {
			r.Additionals = []dnsmessage.Resource{aRecord(nsHost+".", glueIP)}
		}
		return true
	}
}

// movedWorld is the incident for name (example.co.uk or a name below it).
// The cache holds example.co.uk's OLD NS set (ns.oldhost.net, whose server
// answers oldHostIP); the new host's server answers edgeIP. parent is what
// the server at parentAddr does, for parentZone, whose NS set the cache
// knows; a nil parent with parentZone "" leaves the suffix with no NS set
// at all.
func movedWorld(t *testing.T, name, parentZone string, parent *fakeAuthority) (w *world, oldHost, newHost *fakeAuthority) {
	t.Helper()
	oldHost = startAuthority(t, "example.co.uk", authoritative(aRecord(name+".", oldHostIP)))
	newHost = startAuthority(t, "example.co.uk", authoritative(aRecord(name+".", edgeIP)))
	w = &world{
		ns: map[string][]string{"example.co.uk": {"ns.oldhost.net."}},
		hosts: map[string][]string{
			parentNSHost:     {parentAddr},
			"ns.oldhost.net": {oldHostAddr},
			"ns.newhost.net": {newHostAddr},
		},
		routes: map[string]*fakeAuthority{oldHostAddr + ":53": oldHost, newHostAddr + ":53": newHost},
	}
	if parentZone != "" {
		w.ns[parentZone] = []string{parentNSHost + "."}
		w.routes[parentAddr+":53"] = parent
	}
	return w, oldHost, newHost
}

func TestFreshResolverTakesTheDelegationFromTheParent(t *testing.T) {
	for _, name := range []string{"example.co.uk", "shop.example.co.uk"} {
		for kind, resolve := range map[string]func(*domains.FreshResolver) func(string) ([]string, error){
			"new":       func(r *domains.FreshResolver) func(string) ([]string, error) { return r.Resolve },
			"published": func(r *domains.FreshResolver) func(string) ([]string, error) { return r.ResolveUpgrade },
		} {
			t.Run(kind+" "+name, func(t *testing.T) {
				qs := &questions{}
				parent := startAuthority(t, "co.uk", delegating(qs, "example.co.uk", "ns.newhost.net", ""))
				w, oldHost, newHost := movedWorld(t, name, "co.uk", parent)
				ips, err := resolve(w.resolver(clock()))(name)
				if err != nil || len(ips) != 1 || ips[0] != edgeIP {
					t.Fatalf("resolve = %v, %v; want [%s] from the host the parent delegates to", ips, err, edgeIP)
				}
				if n := oldHost.queries.Load(); n != 0 {
					t.Fatalf("the old DNS host got %d queries, want none", n)
				}
				if n := newHost.queries.Load(); n != 2 {
					t.Fatalf("the new DNS host got %d queries, want its SOA and the A", n)
				}
				// QNAME minimisation: the registry is asked for the
				// registrable domain's NS set, never for the customer's name.
				if got := strings.Join(qs.all(), ","); got != "example.co.uk. TypeNS" {
					t.Fatalf("parent was asked %s, want only example.co.uk. TypeNS", got)
				}
				want := "NS co.uk,HOST " + parentNSHost + ",HOST ns.newhost.net"
				if kind == "published" && name != "example.co.uk" {
					want = "NS " + name + "," + want // nearest's climb, unchanged
				}
				if got := strings.Join(w.cached, ","); got != want {
					t.Fatalf("cached queries = %s, want %s", got, want)
				}
				if kind == "new" {
					noCachedBelow(t, w, name, "example.co.uk")
				}
			})
		}
	}
}

// The incident through section 4 with production wiring: the new name is
// stamped "pointing" and published, and the cached resolver hears nothing
// about it.
func TestStampHealthMovedDNSHostIsPointing(t *testing.T) {
	for _, name := range []string{"example.co.uk", "shop.example.co.uk"} {
		t.Run(name, func(t *testing.T) {
			parent := startAuthority(t, "co.uk", delegating(&questions{}, "example.co.uk", "ns.newhost.net", ""))
			w, oldHost, _ := movedWorld(t, name, "co.uk", parent)
			asked := map[string]int{}
			cfg, _ := worldCfg(w, name, asked)
			reg := regWithAlias(t, name)
			if err := domains.StampHealth(context.Background(), reg, cfg, nil); err != nil {
				t.Fatal(err)
			}
			if got := aliasStatus(t, reg, name); got != "pointing" {
				t.Fatalf("alias = %q, want pointing", got)
			}
			if asked[name] != 0 {
				t.Fatalf("cached resolver asked about %s %d times", name, asked[name])
			}
			noCachedBelow(t, w, name, "example.co.uk")
			if n := oldHost.queries.Load(); n != 0 {
				t.Fatalf("the old DNS host got %d queries, want none", n)
			}
		})
	}
}

// co.uk is a zone of its own, but a multi-label suffix need not be: with no
// NS set for co.uk the climb goes on to uk, whose servers hold the
// delegation.
func TestFreshResolverParentClimbsToTheTLD(t *testing.T) {
	const name = "shop.example.co.uk"
	qs := &questions{}
	parent := startAuthority(t, "uk", delegating(qs, "example.co.uk", "ns.newhost.net", ""))
	w, oldHost, _ := movedWorld(t, name, "uk", parent)
	ips, err := w.resolver(clock()).Resolve(name)
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	if got := strings.Join(w.cached, ","); got != "NS co.uk,NS uk,HOST "+parentNSHost+",HOST ns.newhost.net" {
		t.Fatalf("cached queries = %s", got)
	}
	if got := strings.Join(qs.all(), ","); got != "example.co.uk. TypeNS" {
		t.Fatalf("parent was asked %s, want only example.co.uk. TypeNS", got)
	}
	if n := oldHost.queries.Load(); n != 0 {
		t.Fatalf("the old DNS host got %d queries, want none", n)
	}
	noCachedBelow(t, w, name, "example.co.uk")
}

// A nameserver inside the registrable domain comes from the parent's glue:
// for a new name the cache is not asked for it.
func TestFreshResolverParentGlue(t *testing.T) {
	const name = "shop.example.co.uk"
	parent := startAuthority(t, "co.uk", delegating(&questions{}, "example.co.uk", "ns1.example.co.uk", newHostAddr))
	w, _, _ := movedWorld(t, name, "co.uk", parent)
	ips, err := w.resolver(clock()).Resolve(name)
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s]", ips, err, edgeIP)
	}
	if got := strings.Join(w.cached, ","); got != "NS co.uk,HOST "+parentNSHost {
		t.Fatalf("cached queries = %s, want only NS co.uk and HOST %s", got, parentNSHost)
	}
}

// No usable delegation from the parent: the lookup falls back to the cached
// NS set and gives the answer it gave before #1383 (here the old host's).
// A server the parent step does not trust is never followed: the host it
// names is not dialled.
func TestFreshResolverParentFallsBackToTheCachedNSSet(t *testing.T) {
	const name = "shop.example.co.uk"
	type parentOf func(t *testing.T) (zone string, fa *fakeAuthority)
	fake := func(zone string, answer func(dnsmessage.Question, *dnsmessage.Message) bool) parentOf {
		return func(t *testing.T) (string, *fakeAuthority) { return "co.uk", startAuthority(t, zone, answer) }
	}
	toNewHost := func(child string) func(dnsmessage.Question, *dnsmessage.Message) bool {
		return delegating(&questions{}, child, "ns.newhost.net", "")
	}
	for label, parent := range map[string]parentOf{
		"no NS set for any level of the suffix": func(*testing.T) (string, *fakeAuthority) { return "", nil },
		"silent parent servers":                 fake("co.uk", nil),
		"parent refuses": fake("", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
			r.RCode = dnsmessage.RCodeRefused
			return true
		}),
		// A server that does not hold the parent zone offers a referral.
		"parent zone not verified": fake("elsewhere.test", toNewHost("example.co.uk")),
		"authoritative no such name": fake("co.uk", func(_ dnsmessage.Question, r *dnsmessage.Message) bool {
			r.Authoritative = true
			r.RCode = dnsmessage.RCodeNameError
			r.Authorities = []dnsmessage.Resource{soaRecord("co.uk")}
			return true
		}),
		"authoritative empty reply": fake("co.uk", nodata("co.uk")),
		"truncated referral": fake("co.uk", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
			r.Truncated = true
			return toNewHost("example.co.uk")(q, r)
		}),
		// Off the path: a sibling, the parent itself, below the registrable
		// domain, another suffix.
		"referral to a sibling":                 fake("co.uk", toNewHost("other.co.uk")),
		"referral to the parent itself":         fake("co.uk", toNewHost("co.uk")),
		"referral below the registrable domain": fake("co.uk", toNewHost("eu.example.co.uk")),
		"referral naming two zones": fake("co.uk", func(q dnsmessage.Question, r *dnsmessage.Message) bool {
			toNewHost("example.co.uk")(q, r)
			first := r.Authorities
			toNewHost("other.co.uk")(q, r)
			r.Authorities = append(first, r.Authorities...)
			return true
		}),
		// A delegation that names no address we may dial.
		"in-zone nameserver without glue": fake("co.uk", delegating(&questions{}, "example.co.uk", "ns1.example.co.uk", "")),
		"non-public glue":                 fake("co.uk", delegating(&questions{}, "example.co.uk", "ns1.example.co.uk", "10.0.0.5")),
	} {
		t.Run(label, func(t *testing.T) {
			zone, fa := parent(t)
			w, _, newHost := movedWorld(t, name, zone, fa)
			r := w.resolver(clock())
			start := time.Now()
			ips, err := r.Resolve(name)
			if err != nil || len(ips) != 1 || ips[0] != oldHostIP {
				t.Fatalf("Resolve = %v, %v; want [%s] from the cached NS set: %v", ips, err, oldHostIP, w.cached)
			}
			if took := time.Since(start); took > r.Timeout {
				t.Fatalf("Resolve took %s, past Timeout %s", took, r.Timeout)
			}
			if n := newHost.queries.Load(); n != 0 {
				t.Fatalf("the host an untrusted parent step named got %d queries", n)
			}
			for _, d := range w.dialed {
				if d != parentAddr+":53" && d != oldHostAddr+":53" {
					t.Fatalf("dialled %v, want only the parent and the cached nameserver", w.dialed)
				}
			}
			if w.cachedFor("example.co.uk") != 1 {
				t.Fatalf("cached queries = %v, want one for the registrable domain's NS set", w.cached)
			}
			noCachedBelow(t, w, name, "example.co.uk")
		})
	}
}

// The parent step has half of the Timeout, so silent parent servers leave
// the fallback its time: here two silent servers at a 300 ms attempt each
// would eat the whole 500 ms.
func TestFreshResolverSilentParentLeavesTheFallbackTime(t *testing.T) {
	const name = "shop.example.co.uk"
	w, _, _ := movedWorld(t, name, "co.uk", startAuthority(t, "co.uk", nil))
	w.hosts[parentNSHost] = []string{parentAddr, "192.0.2.4"}
	w.routes["192.0.2.4:53"] = w.routes[parentAddr+":53"]
	r := w.resolver(clock())
	r.Timeout, r.AttemptTimeout = 500*time.Millisecond, 300*time.Millisecond
	ips, err := r.Resolve(name)
	if err != nil || len(ips) != 1 || ips[0] != oldHostIP {
		t.Fatalf("Resolve = %v, %v; want [%s] from the cached NS set inside the Timeout", ips, err, oldHostIP)
	}
}

// The walk goes on below the registrable domain as before: the host the
// parent names refers to a child zone, which is verified and answers.
func TestFreshResolverParentThenAReferralBelow(t *testing.T) {
	const name = "shop.eu.example.co.uk"
	parent := startAuthority(t, "co.uk", delegating(&questions{}, "example.co.uk", "ns.newhost.net", ""))
	w, oldHost, _ := movedWorld(t, name, "co.uk", parent)
	w.routes[newHostAddr+":53"] = startAuthority(t, "example.co.uk", referral("eu.example.co.uk", "192.0.2.40"))
	w.routes["192.0.2.40:53"] = startAuthority(t, "eu.example.co.uk", authoritative(aRecord(name+".", edgeIP)))
	ips, err := w.resolver(clock()).Resolve(name)
	if err != nil || len(ips) != 1 || ips[0] != edgeIP {
		t.Fatalf("Resolve = %v, %v; want [%s] from the child zone", ips, err, edgeIP)
	}
	if n := oldHost.queries.Load(); n != 0 {
		t.Fatalf("the old DNS host got %d queries, want none", n)
	}
	noCachedBelow(t, w, name, "example.co.uk")
}

// Astra R1 on #1383: the parent answers at once, but the cached address
// lookup of the nameserver it names (out of zone, no glue) stalls. That
// lookup runs inside the parent step's half of the Timeout, so the fallback
// to the cached NS set still has its half and answers.
func TestFreshResolverStalledReferredNameserverLeavesTheFallbackTime(t *testing.T) {
	const name = "shop.example.co.uk"
	parent := startAuthority(t, "co.uk", delegating(&questions{}, "example.co.uk", "ns.newhost.net", ""))
	w, _, _ := movedWorld(t, name, "co.uk", parent)
	r := w.resolver(clock())
	r.Timeout, r.AttemptTimeout = 600*time.Millisecond, 200*time.Millisecond
	cachedHost := r.LookupHost
	r.LookupHost = func(ctx context.Context, host string) ([]string, error) {
		if strings.TrimSuffix(host, ".") == "ns.newhost.net" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return cachedHost(ctx, host)
	}
	ips, err := r.Resolve(name)
	if err != nil || len(ips) != 1 || ips[0] != oldHostIP {
		t.Fatalf("Resolve = %v, %v; want [%s] from the cached NS set inside the Timeout", ips, err, oldHostIP)
	}
	noCachedBelow(t, w, name, "example.co.uk")
}
