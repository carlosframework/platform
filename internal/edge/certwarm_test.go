package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/certwarm"
	"github.com/carlosframework/platform/internal/release"
)

// THE trap this whole file exists to avoid. autocert picks the key type from
// the hello. A hello with no signature schemes, no curves and no cipher
// suites reads as "no ECDSA", so autocert mints an RSA cert under
// "<host>+rsa" while every browser asks for "<host>" — the order spent, the
// name still uncovered, and the first real visitor triggering a second
// issuance.
//
// This pins the warm's hello against the repo's own port of autocert's
// chooser, so the two cannot drift.
func TestWarmHelloAsksForAnECDSACert(t *testing.T) {
	if !helloSupportsECDSA(warmHello("app.example.com")) {
		t.Fatal("the warm's hello reads as RSA-only — autocert would mint <host>+rsa and no browser would ever be served it")
	}
	// The bare hello is the bug, kept here so the test documents WHY the
	// cipher-suite entry above is load-bearing rather than decorative.
	if helloSupportsECDSA(&tls.ClientHelloInfo{ServerName: "app.example.com"}) {
		t.Fatal("an empty hello now reads as ECDSA-capable — warmHello's cipher suite may no longer be needed, re-derive the trap before deleting it")
	}
}

func TestWarmHelloCarriesTheServerName(t *testing.T) {
	if got := warmHello("App.Example.com").ServerName; got != "App.Example.com" {
		t.Fatalf("ServerName = %q", got)
	}
}

// publishedEdge is an edge labelled annie whose home map has read annie's
// own published edges file, with the given hosts object. The warm set is
// read from publication, not from the route table (#724), so this is how a
// test gives the issuer names of its own.
func publishedEdge(t *testing.T, ownHosts string) (*Edge, *homeMap, release.Store) {
	t.Helper()
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":`+ownHosts+`}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	e := &Edge{}
	e.homes.Store(m)
	return e, m, s
}

// The warm set is "exact hosts we serve that are not under the apps domain
// and not wildcard-covered". Each exclusion below is a separate bug if it
// regresses.
func TestWarmSetSelectsCustomDomainsOnly(t *testing.T) {
	e, _, _ := publishedEdge(t, `{
		"www.customer.test":         {"role":"home"},
		"shop.customer.test":        {"role":"home"},
		"app.acct.oncarlos.test":    {"role":"home","platform":true},
		"c1.app.acct.oncarlos.test": {"role":"home"},
		"*.catchall.test":           {"role":"home"},
		"one.go.tito.test":          {"role":"home"},
		"deep.one.go.tito.test":     {"role":"home"}}`)
	// platform host and canary: apps domain. Catch-all: a wildcard covers
	// it. one.go.tito.test: one label under a configured parent.
	// deep.one.go.tito.test: TWO labels under it, NOT covered.
	parents := func() []string { return []string{"go.tito.test"} }

	got := e.warmSet("oncarlos.test", parents)
	want := []string{"deep.one.go.tito.test", "shop.customer.test", "www.customer.test"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("warm set = %v, want %v", got, want)
	}
}

// A parent whose cert has not been obtained yet must STILL exclude its
// children. Testing coverage by asking certFor (which returns nil until the
// wildcard lands) would warm every app of a new account per-host during
// exactly the window before their wildcard arrives — the burst the shape
// test exists to prevent.
func TestWarmSetExcludesChildrenOfAnUnobtainedParent(t *testing.T) {
	e, _, _ := publishedEdge(t, `{"new.acct.test":{"role":"home"}}`)
	// currentParents lists the parent; no cert exists for it anywhere.
	if got := e.warmSet("oncarlos.test", func() []string { return []string{"acct.test"} }); len(got) != 0 {
		t.Fatalf("warm set = %v; a configured parent covers its children whether or not its cert exists yet", got)
	}
}

func TestWarmSetWithNoWildcardManagerCoversNothing(t *testing.T) {
	e, _, _ := publishedEdge(t, `{"www.customer.test":{"role":"home"}}`)
	if got := e.warmSet("oncarlos.test", nil); len(got) != 1 || got[0] != "www.customer.test" {
		t.Fatalf("warm set = %v, want the custom domain", got)
	}
}

// The warm set is this box's published names and every other box's, and
// nothing from the route table: a name this box serves but has not published
// (an alias attached a moment ago, its DNS record not yet made) is not in
// it. An edge with no home map at all, or no box label, has no publication
// to read and warms nothing.
func TestWarmSetReadsPublicationNotTheRouteTable(t *testing.T) {
	e, m, s := publishedEdge(t, `{"published.customer.test":{"role":"home","alias":true,"dns_pointing":true}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"elsewhere.customer.test":{"role":"home","alias":true,"dns_pointing":true}}}`)
	refreshHomeMap(t, m)
	e.upstreams.Store(&map[string]upstream{
		"published.customer.test":  {},
		"fresh.customer.test":      {alias: true}, // attached, not yet published
		"firstroute.customer.test": {},            // a custom route, likewise
	})
	got := e.warmSet("oncarlos.test", nil)
	if want := "elsewhere.customer.test,published.customer.test"; strings.Join(got, ",") != want {
		t.Fatalf("warm set = %v, want %s: only published names", got, want)
	}

	bare := &Edge{}
	bare.upstreams.Store(&map[string]upstream{"www.customer.test": {}})
	if got := bare.warmSet("oncarlos.test", nil); len(got) != 0 {
		t.Fatalf("an edge with no home map warmed %v from its route table", got)
	}
	unlabelled := &Edge{}
	unlabelled.upstreams.Store(&map[string]upstream{"www.customer.test": {}})
	um := newHomeMap(s, "")
	refreshHomeMap(t, um)
	unlabelled.homes.Store(um)
	if got := unlabelled.warmSet("oncarlos.test", nil); len(got) != 0 {
		t.Fatalf("an unlabelled edge warmed %v", got)
	}
}

// issuerWarmFixture is an issuer edge (annie) built through newIssuerWarm,
// the production wiring: the real warmSet, the real dnsGate over a counting
// fake resolver and a fixed edge set, and the real wakes. publish rewrites
// annie's own edges file and has the home map read it.
type issuerWarmFixture struct {
	e       *Edge
	m       *homeMap
	s       release.Store
	w       *certWarm
	mu      sync.Mutex
	lookups map[string]int
	orders  map[string]int
	// certs is the fixture's cert cache: the hosts the `cached` seam
	// answers yes for.
	certs map[string]bool
}

func newIssuerWarmFixture(t *testing.T, ownHosts string) *issuerWarmFixture {
	t.Helper()
	f := &issuerWarmFixture{lookups: map[string]int{}, orders: map[string]int{}, certs: map[string]bool{}}
	f.e, f.m, f.s = publishedEdge(t, ownHosts)
	f.w = f.e.newIssuerWarm("oncarlos.test", nil,
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.orders[h.ServerName]++
			return &tls.Certificate{}, nil
		},
		func(host string) ([]string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.lookups[host]++
			return []string{"203.0.113.7"}, nil
		},
		func() []string { return []string{"203.0.113.7"} },
		func(host string) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.certs[host]
		},
		nil,
	)
	return f
}

// restart replaces the warm with a fresh one over the same edge, as an
// issuer restart does: nothing remembered of what was warmed.
func (f *issuerWarmFixture) restart() {
	old := f.w
	f.w = f.e.newIssuerWarm("oncarlos.test", nil, old.getCert, func(host string) ([]string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lookups[host]++
		return []string{"203.0.113.7"}, nil
	}, func() []string { return []string{"203.0.113.7"} }, old.cached, nil)
}

func (f *issuerWarmFixture) publish(t *testing.T, box, hosts string) {
	t.Helper()
	putJSON(t, f.s, "control/edges/"+box+".json", `{"v":1,"box":"`+box+`","eip":"1.1.1.1","hosts":`+hosts+`}`)
	refreshHomeMap(t, f.m)
}

func (f *issuerWarmFixture) counts(host string) (lookups, orders int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookups[host], f.orders[host]
}

func (f *issuerWarmFixture) totalLookups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.lookups {
		n += c
	}
	return n
}

// THE assertion for #724. An alias attached on the issuer's own box is in
// its route table at once, before the customer has made the DNS record. The
// warm must not ask the resolver about it then: the box's resolver caches
// "no such name" for the zone's negative TTL, and the certificate then waits
// that long after the record appears. So until the box's own edges file
// publishes the name as pointing: zero lookups, zero orders, however many
// passes and reload wakes go by. After it does: one lookup, one order.
func TestIssuerWarmDoesNotLookUpAnUnpublishedAlias(t *testing.T) {
	const alias = "shop.example.com"
	f := newIssuerWarmFixture(t, `{"app.acct.oncarlos.test":{"role":"home","platform":true}}`)
	f.e.upstreams.Store(&map[string]upstream{
		"app.acct.oncarlos.test": {},
		alias:                    {alias: true},
	})
	f.w.pass()
	f.e.runReloadHooks() // the reload that brought the alias nudges the warm
	if f.w.hasNewHost() {
		t.Fatal("the warm counts an unpublished alias as a new host: its wake would run a pass that looks the name up")
	}
	f.w.pass()
	if n := f.totalLookups(); n != 0 {
		t.Fatalf("%d resolver lookup(s) before the alias was published (%v): the first one plants the negative cache entry", n, f.lookups)
	}

	f.publish(t, "annie", `{"app.acct.oncarlos.test":{"role":"home","platform":true},"`+alias+`":{"role":"home","alias":true,"dns_pointing":true}}`)
	if !f.w.hasNewHost() {
		t.Fatal("the published alias is not a new host to the warm")
	}
	f.w.pass()
	if lookups, orders := f.counts(alias); lookups != 1 || orders != 1 {
		t.Fatalf("after publication: %d lookup(s), %d order(s), want 1 and 1", lookups, orders)
	}
}

// A first-route claim is a ROUTE with a custom hostname, published at once
// with dns_pointing false. The warm leaves it alone on the same terms, on
// its own box and on another, until the home box flips the mark.
func TestIssuerWarmWaitsForACustomRouteToPoint(t *testing.T) {
	const own, remote = "shop.example.com", "store.example.net"
	f := newIssuerWarmFixture(t, `{"`+own+`":{"role":"home","platform":false,"dns_pointing":false}}`)
	f.e.upstreams.Store(&map[string]upstream{own: {}})
	f.publish(t, "betty", `{"`+remote+`":{"role":"home","platform":false,"dns_pointing":false}}`)
	f.w.pass()
	f.w.pass()
	if n := f.totalLookups(); n != 0 {
		t.Fatalf("%d resolver lookup(s) for routes not yet pointing (%v)", n, f.lookups)
	}

	f.publish(t, "annie", `{"`+own+`":{"role":"home","platform":false,"dns_pointing":true}}`)
	f.w.pass()
	if lookups, orders := f.counts(own); lookups != 1 || orders != 1 {
		t.Fatalf("own route after the flip: %d lookup(s), %d order(s), want 1 and 1", lookups, orders)
	}
	if lookups, _ := f.counts(remote); lookups != 0 {
		t.Fatalf("betty's route was looked up %d time(s) before betty saw it pointing", lookups)
	}
	f.publish(t, "betty", `{"`+remote+`":{"role":"home","platform":false,"dns_pointing":true}}`)
	f.w.pass()
	if lookups, orders := f.counts(remote); lookups != 1 || orders != 1 {
		t.Fatalf("betty's route after the flip: %d lookup(s), %d order(s), want 1 and 1", lookups, orders)
	}
}

// Renewal does not wait on the pointing mark (#724, Astra's P1). A route
// homed on betty still serves, but betty's DNS verdict is wrong (a partial
// edge-set read stamped it "elsewhere"), so it is published dns_pointing
// false. The issuer holds its valid certificate and restarts, which empties
// the warm's memory. The fresh warm must still ask autocert for it, because
// that cache read is what re-arms the renewal timer; and it does so without
// a DNS lookup, as every renewal re-arm does. A second false-marked name
// with NO certificate, in the same set, is the #724 case and stays
// untouched: no lookup, no order.
func TestIssuerWarmReArmsACachedCertItsHomeBoxSaysIsNotPointing(t *testing.T) {
	const held, fresh, ownHeld = "store.example.net", "new.example.net", "shop.example.com"
	f := newIssuerWarmFixture(t, `{"`+ownHeld+`":{"role":"home","platform":false,"dns_pointing":false}}`)
	f.publish(t, "betty", `{
		"`+held+`":{"role":"home","platform":false,"dns_pointing":false},
		"`+fresh+`":{"role":"home","alias":true,"dns_pointing":false}}`)
	f.certs[held], f.certs[ownHeld] = true, true
	f.restart()

	if !f.w.hasNewHost() {
		t.Fatal("a cached certificate waiting for its renewal re-arm does not count as work for a wake")
	}
	f.w.pass()
	for _, h := range []string{held, ownHeld} {
		if lookups, asks := f.counts(h); asks != 1 || lookups != 0 {
			t.Fatalf("%s after the restart: %d getCert call(s), %d lookup(s); want the ungated re-arm, 1 and 0", h, asks, lookups)
		}
	}
	if lookups, asks := f.counts(fresh); lookups != 0 || asks != 0 {
		t.Fatalf("the uncached, not-pointing alias got %d lookup(s) and %d order(s), want none", lookups, asks)
	}
	if n := len(f.w.dnsMisses); n != 0 {
		t.Fatalf("%d name(s) on the DNS-miss schedule, want none: its probes look names up", n)
	}
	if f.w.hasNewHost() {
		t.Fatal("after the re-arm the uncached, not-pointing alias counts as a new host")
	}

	// Every later pass re-arms again, and still asks the resolver nothing.
	f.w.pass()
	if _, asks := f.counts(held); asks != 2 {
		t.Fatalf("second pass: %d getCert call(s) for the held name, want 2", asks)
	}
	if n := f.totalLookups(); n != 0 {
		t.Fatalf("%d resolver lookup(s) over two passes of not-pointing names (%v)", n, f.lookups)
	}

	// Betty's verdict comes right. The name is now an ordinary member of
	// the set, already warmed: a re-arm, not a new gated order.
	f.publish(t, "betty", `{
		"`+held+`":{"role":"home","platform":false,"dns_pointing":true},
		"`+fresh+`":{"role":"home","alias":true,"dns_pointing":false}}`)
	if f.w.hasNewHost() {
		t.Fatal("a held name that flipped to pointing counts as a new host")
	}
	f.w.pass()
	if lookups, asks := f.counts(held); asks != 3 || lookups != 0 {
		t.Fatalf("held name after it flipped to pointing: %d getCert call(s), %d lookup(s); want 3 and 0 (re-armed, not re-ordered)", asks, lookups)
	}
	if n := len(f.w.recentOrders); n != 0 {
		t.Fatalf("%d new order(s) counted against the cap for re-arms", n)
	}
}

// The other half of the same rule. A not-pointing name with no certificate
// is not a new host, so no wake runs a pass for it; once its home box sees
// it pointing, it is. And a not-pointing name whose cached certificate has
// gone (expired, or removed) drops back out rather than being ordered with
// no gate in front of it.
func TestIssuerWarmNewHostFollowsPointingOrACachedCert(t *testing.T) {
	const name = "shop.example.com"
	f := newIssuerWarmFixture(t, `{"`+name+`":{"role":"home","platform":false,"dns_pointing":false}}`)
	if f.w.hasNewHost() {
		t.Fatal("a not-pointing name with no certificate counts as a new host")
	}
	f.certs[name] = true
	if !f.w.hasNewHost() {
		t.Fatal("a not-pointing name with a cached certificate is not picked up")
	}
	f.w.pass()
	delete(f.certs, name)
	f.w.pass()
	if lookups, asks := f.counts(name); asks != 1 || lookups != 0 {
		t.Fatalf("after its cached certificate went: %d getCert call(s), %d lookup(s); want 1 and 0", asks, lookups)
	}

	g := newIssuerWarmFixture(t, `{"`+name+`":{"role":"home","platform":false,"dns_pointing":false}}`)
	if g.w.hasNewHost() {
		t.Fatal("a not-pointing name with no certificate counts as a new host")
	}
	g.publish(t, "annie", `{"`+name+`":{"role":"home","platform":false,"dns_pointing":true}}`)
	if !g.w.hasNewHost() {
		t.Fatal("the name is not a new host once its home box sees it pointing")
	}
}

// certCached is the production seam: yes only for a cache entry autocert
// would serve as it stands. An expired entry, an entry for another name, an
// unreadable one and a missing one all read as not cached, because asking
// autocert for any of them places a new order.
func TestCertCachedOnlyForACertAutocertWouldServe(t *testing.T) {
	now := time.Now()
	cache := autocert.DirCache(t.TempDir())
	// An entry in autocert's shape: the private key, then the chain.
	put := func(key, name string, notAfter time.Time) {
		t.Helper()
		cert, priv := selfSignedLeaf(t, name, notAfter)
		raw, err := encodeWildcardPEM(cert, priv)
		if err != nil {
			t.Fatal(err)
		}
		if err := cache.Put(context.Background(), key, raw); err != nil {
			t.Fatal(err)
		}
	}
	put("valid.example.com", "valid.example.com", now.Add(time.Hour))
	put("expired.example.com", "expired.example.com", now.Add(-time.Minute))
	put("wrong.example.com", "other.example.com", now.Add(time.Hour))
	if err := cache.Put(context.Background(), "junk.example.com", []byte("not a certificate")); err != nil {
		t.Fatal(err)
	}
	cached := certCached(cache, func() time.Time { return now })
	for host, want := range map[string]bool{
		"valid.example.com":   true,
		"expired.example.com": false,
		"wrong.example.com":   false,
		"junk.example.com":    false,
		"absent.example.com":  false,
	} {
		if got := cached(host); got != want {
			t.Errorf("certCached(%s) = %v, want %v", host, got, want)
		}
	}
}

// Publication wakes the warm. newIssuerWarm hands the home map its nudge, so
// the refresh that reads the flipped mark starts a pass by itself, and the
// certificate does not wait for the hourly one.
func TestIssuerWarmIsWokenByItsOwnPublication(t *testing.T) {
	const alias = "shop.example.com"
	f := newIssuerWarmFixture(t, `{}`)
	passes := loopWarm(t, f.w)
	f.publish(t, "annie", `{"`+alias+`":{"role":"home","alias":true,"dns_pointing":true}}`)
	waitCount(t, passes, 2, "passes")
	if lookups, orders := f.counts(alias); lookups != 1 || orders != 1 {
		t.Fatalf("after the wake: %d lookup(s), %d order(s), want 1 and 1", lookups, orders)
	}
}

// ALL answers must be in the edge set. A name mid-migration resolves to the
// old host AND ours; an any-match gate passes it, the order goes out, and
// validation fails from the CA's vantage anyway — burning the shared
// account's failed-validation budget, which is exactly what the gate is for.
func TestDNSGateRequiresEveryAnswerToBeOurs(t *testing.T) {
	edges := func() []string { return []string{"203.0.113.7", "198.51.100.9"} }
	for name, tc := range map[string]struct {
		ips  []string
		err  error
		want bool
	}{
		"all ours":         {ips: []string{"203.0.113.7", "198.51.100.9"}, want: true},
		"one of ours":      {ips: []string{"203.0.113.7"}, want: true},
		"partly elsewhere": {ips: []string{"203.0.113.7", "192.0.2.1"}, want: false},
		"wholly elsewhere": {ips: []string{"192.0.2.1"}, want: false},
		"no answer":        {ips: nil, want: false},
		"resolver failed":  {err: errors.New("SERVFAIL"), want: false},
	} {
		gate := dnsGate(func(string) ([]string, error) { return tc.ips, tc.err }, edges)
		if got := gate("www.customer.test"); got != tc.want {
			t.Errorf("%s: gate = %v, want %v", name, got, tc.want)
		}
	}
}

// An unreadable edge set is not evidence about anybody's DNS. Failing closed
// costs one pass of delay; failing open spends a shared rate limit.
func TestDNSGateFailsClosedOnAnEmptyEdgeSet(t *testing.T) {
	gate := dnsGate(
		func(string) ([]string, error) { return []string{"203.0.113.7"}, nil },
		func() []string { return nil },
	)
	if gate("www.customer.test") {
		t.Fatal("an empty edge set opened the gate")
	}
}

// The heart of the design: a host that already has a cert is asked for AGAIN
// every pass. autocert renews through in-memory timers that die on every
// fleet roll and re-arm only via a GetCertificate that reaches m.cert — so a
// skip-if-fresh check would silently stop renewing every custom domain whose
// visitors never land on the issuer.
func TestWarmReAsksForAlreadyWarmHostsEveryPass(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			mu.Lock()
			defer mu.Unlock()
			calls[h.ServerName]++
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	for i := 0; i < 3; i++ {
		w.pass()
	}
	if calls["www.customer.test"] != 3 {
		t.Fatalf("GetCertificate calls = %d, want one per pass — the renewal re-arm depends on it", calls["www.customer.test"])
	}
}

// A renewal re-arm is NOT gated on DNS. It is a cache read that costs the CA
// nothing, and gating it would strand exactly the domain whose resolver is
// briefly sick — dropping its renewal on the floor for as long as the
// resolver stays unhappy.
func TestWarmRenewalReArmIgnoresTheDNSGate(t *testing.T) {
	calls := 0
	pointing := true
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { calls++; return &tls.Certificate{}, nil },
		func(string) bool { return pointing },
		nil,
		nil,
	)
	w.pass() // first order: gate open, host becomes warmed
	pointing = false
	w.pass() // DNS now fails; the re-arm must still happen
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 — a warmed host's re-arm is not DNS-gated", calls)
	}
}

// A never-warmed host IS DNS-gated: ordering for a half-pointed name spends
// the shared account's failed-validation budget.
func TestWarmDoesNotOrderForAHostThatDoesNotPointHere(t *testing.T) {
	calls := 0
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { calls++; return &tls.Certificate{}, nil },
		func(string) bool { return false },
		nil,
		nil,
	)
	w.pass()
	if calls != 0 {
		t.Fatalf("calls = %d, want 0 — the DNS gate must hold the first order", calls)
	}
}

// A non-issuer does no work at all: unlike the wildcard manager there is no
// cache to load first, because the warm serves nothing.
func TestWarmStandsDownWhenNotTheIssuer(t *testing.T) {
	calls := 0
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { calls++; return &tls.Certificate{}, nil },
		func(string) bool { return true },
		func() (context.Context, bool) { return nil, false },
		nil,
	)
	if d := w.pass(); d != warmInterval {
		t.Fatalf("delay = %s", d)
	}
	if calls != 0 {
		t.Fatalf("a non-issuer placed %d call(s)", calls)
	}
}

// A rate limit must back off much harder than an ordinary failure: hourly
// retries INTO a rate limit are what turn a transient limit into a sustained
// one, and every host shares the one ACME account's budget.
func TestWarmBacksOffHarderOnARateLimit(t *testing.T) {
	rateLimited := &acme.Error{ProblemType: "urn:ietf:params:acme:error:rateLimited"}
	w := newCertWarm(nil, nil, nil, nil, nil)
	w.fail(context.Background(), "a.test", rateLimited, certwarm.Record{})
	w.fail(context.Background(), "b.test", errors.New("connection refused"), certwarm.Record{})
	w.mu.Lock()
	defer w.mu.Unlock()
	limited, ordinary := time.Until(w.nextAttempt["a.test"]), time.Until(w.nextAttempt["b.test"])
	if limited <= ordinary {
		t.Fatalf("rate-limited backoff %s is not harder than the ordinary %s", limited, ordinary)
	}
}

// A failing host is not retried until its backoff expires — and a healthy
// host in the same set is not held up by it.
func TestWarmHonoursPerHostBackoff(t *testing.T) {
	calls := map[string]int{}
	w := newCertWarm(
		func() []string { return []string{"bad.test", "good.test"} },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			calls[h.ServerName]++
			if h.ServerName == "bad.test" {
				return nil, errors.New("order failed")
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.pass()
	w.pass()
	if calls["bad.test"] != 1 {
		t.Errorf("bad.test tried %d times, want 1 — backoff not honoured", calls["bad.test"])
	}
	if calls["good.test"] != 2 {
		t.Errorf("good.test tried %d times, want 2 — a failing sibling must not stall it", calls["good.test"])
	}
}

// New orders are capped per pass, and a capped pass comes back SOON so a
// backlog drains in minutes rather than trickling out over days. Renewal
// re-arms are never capped.
func TestWarmCapsNewOrdersAndReturnsSoon(t *testing.T) {
	var hosts []string
	for i := 0; i < warmOrdersPerPass+5; i++ {
		hosts = append(hosts, string(rune('a'+i))+".customer.test")
	}
	calls := 0
	w := newCertWarm(
		func() []string { return hosts },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { calls++; return &tls.Certificate{}, nil },
		func(string) bool { return true },
		nil,
		nil,
	)
	d := w.pass()
	if calls != warmOrdersPerPass {
		t.Fatalf("placed %d orders, want the cap of %d", calls, warmOrdersPerPass)
	}
	if d != warmCappedDelay {
		t.Fatalf("capped pass returned %s, want the short %s so the backlog drains", d, warmCappedDelay)
	}
}

// ---- the durable outcome records (#299 §3e) ---------------------------------

func warmRecordIn(t *testing.T, s release.Store, host string) (certwarm.Record, bool) {
	t.Helper()
	body, _, err := s.Get(context.Background(), certwarm.Key(host))
	if errors.Is(err, os.ErrNotExist) {
		return certwarm.Record{}, false
	}
	if err != nil {
		t.Fatalf("reading the record for %s: %v", host, err)
	}
	rec, err := certwarm.Parse(body)
	if err != nil {
		t.Fatalf("parsing the record for %s: %v", host, err)
	}
	return rec, true
}

// THE point of §3e. Attempt counts used to live in process memory, so every
// fleet roll and every failover restarted the clock on a domain that had
// been broken for days — and the console could never say more than
// "issuing-cert". The count and the "failing since" stamp must be carried
// forward from the bucket, not from the heap.
func TestWarmCarriesAttemptCountsAcrossAFailover(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	newIssuer := func() *certWarm {
		return newCertWarm(
			func() []string { return []string{"bad.customer.test"} },
			func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, errors.New("order failed") },
			func(string) bool { return true },
			nil,
			s,
		)
	}
	first := newIssuer()
	first.pass()
	rec, ok := warmRecordIn(t, s, "bad.customer.test")
	if !ok || rec.Attempts != 1 {
		t.Fatalf("after one pass: record %+v ok=%v; want attempts 1", rec, ok)
	}
	failingSince := rec.FirstFailedAt

	// A brand-new process, with no memory of the first one: exactly what a
	// roll or a lease handover produces.
	for i := 2; i <= 4; i++ {
		w := newIssuer()
		w.pass()
		rec, ok = warmRecordIn(t, s, "bad.customer.test")
		if !ok || rec.Attempts != i {
			t.Fatalf("failover %d: record %+v ok=%v; want attempts %d — the count reset", i, rec, ok, i)
		}
	}
	if rec.FirstFailedAt != failingSince {
		t.Errorf("first_failed_at moved from %d to %d — \"failing since\" must survive a failover", failingSince, rec.FirstFailedAt)
	}
}

// A rate limit is carried as its own class, and with the twelve-hour retry
// time, because those are the two facts that make it explicable rather than
// just another failure.
func TestWarmRecordsTheRateLimitClassAndItsNextAttempt(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	w := newCertWarm(
		func() []string { return []string{"limited.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return nil, &acme.Error{ProblemType: "urn:ietf:params:acme:error:rateLimited"}
		},
		func(string) bool { return true },
		nil,
		s,
	)
	w.pass()
	rec, ok := warmRecordIn(t, s, "limited.customer.test")
	if !ok {
		t.Fatal("no record written for a rate-limited host")
	}
	if rec.Class != certwarm.ClassRateLimited {
		t.Errorf("class = %q, want %q", rec.Class, certwarm.ClassRateLimited)
	}
	if until := time.Until(time.Unix(rec.NextAttemptAt, 0)); until < warmRateLimitBackoff-time.Minute {
		t.Errorf("next attempt in %s, want about %s", until, warmRateLimitBackoff)
	}
}

// A record exists only while a host is FAILING. Success removes it, which is
// what makes absence the healthy case and keeps the console's fold one
// object per broken host rather than one per domain.
func TestWarmClearsTheRecordOnRecovery(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	broken := true
	w := newCertWarm(
		func() []string { return []string{"flaky.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			if broken {
				return nil, errors.New("order failed")
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		s,
	)
	w.pass()
	if _, ok := warmRecordIn(t, s, "flaky.customer.test"); !ok {
		t.Fatal("no record after the failure")
	}
	broken = false
	// The per-host backoff is in memory, so a fresh issuer is the honest way
	// to reach the next attempt without sleeping an hour.
	recovered := newCertWarm(w.hosts, w.getCert, w.pointsHere, nil, s)
	recovered.pass()
	if rec, ok := warmRecordIn(t, s, "flaky.customer.test"); ok {
		t.Errorf("record %+v survived recovery — absence must be the healthy case", rec)
	}
}

// A detached domain leaves the warm set, and its record goes with it.
// Deleting on an inference is forbidden for CERTIFICATES (§3f) because those
// are the member's property; a record of our own attempts is ours to drop.
func TestWarmPrunesRecordsForHostsThatLeftTheSet(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	hosts := []string{"gone.customer.test", "stays.customer.test"}
	w := newCertWarm(
		func() []string { return hosts },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, errors.New("order failed") },
		func(string) bool { return true },
		nil,
		s,
	)
	w.pass()
	for _, h := range hosts {
		if _, ok := warmRecordIn(t, s, h); !ok {
			t.Fatalf("no record for %s after the failure", h)
		}
	}
	hosts = []string{"stays.customer.test"}
	w.pass()
	if rec, ok := warmRecordIn(t, s, "gone.customer.test"); ok {
		t.Errorf("record %+v for a detached host survived the prune", rec)
	}
	if _, ok := warmRecordIn(t, s, "stays.customer.test"); !ok {
		t.Error("the prune took a record for a host still in the set")
	}
}

// The one prune case that would delete EVERY record is a warm set that
// briefly folds to nothing — an edges-file read that came back empty, say.
// pass() returns before any of this on an empty set, so it can never happen;
// this pins that, because the guard is one `if` away from being refactored out.
func TestWarmPruneNeverRunsOnAnEmptySet(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	hosts := []string{"bad.customer.test"}
	w := newCertWarm(
		func() []string { return hosts },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, errors.New("order failed") },
		func(string) bool { return true },
		nil,
		s,
	)
	w.pass()
	hosts = nil
	w.pass()
	if _, ok := warmRecordIn(t, s, "bad.customer.test"); !ok {
		t.Error("an empty warm set pruned every record — a transient fold to nothing must never delete")
	}
}

// A non-issuer writes nothing at all. Two boxes both recording their own
// view of a host would be exactly the whole-file overwrite §3e's per-host
// CAS exists to avoid, with the added wrinkle that the non-issuer's view is
// not even real — it places no orders.
func TestWarmStandDownWritesNoRecords(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	w := newCertWarm(
		func() []string { return []string{"bad.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, errors.New("order failed") },
		func(string) bool { return true },
		func() (context.Context, bool) { return nil, false },
		s,
	)
	w.pass()
	if _, ok := warmRecordIn(t, s, "bad.customer.test"); ok {
		t.Error("a stood-down box wrote an outcome record")
	}
}

// The records are observability, never a precondition. A bucket that cannot
// be listed or written must not stop the warm from warming: the certificate
// is the job, the record only explains it.
func TestWarmKeepsWarmingWhenTheRecordStoreIsBroken(t *testing.T) {
	s := &failingStore{Store: release.NewDirStore(t.TempDir()), putErr: errors.New("bucket down")}
	calls := 0
	w := newCertWarm(
		func() []string { return []string{"www.customer.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { calls++; return nil, errors.New("order failed") },
		func(string) bool { return true },
		nil,
		s,
	)
	if d := w.pass(); d != warmInterval {
		t.Fatalf("delay = %s, want the ordinary %s", d, warmInterval)
	}
	if calls != 1 {
		t.Fatalf("GetCertificate calls = %d, want 1 — a broken record store stopped the warm", calls)
	}
}
