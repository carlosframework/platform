package edge

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/acme/autocert"
)

// #1441: a hostname in an operator zone whose DNS lives at a provider the
// deployment cannot write (ti.to at DNSimple) gets its pre-issued
// certificate through an _acme-challenge CNAME into the deployment's own
// delegation zone, the scheme delegated wildcards already use.

// cnames is a CNAME table for the challenge lookup seam: a name it lacks
// answers the resolver's not-found error, as a real NXDOMAIN does. A
// relative name answers as if a resolver search domain had a record for it
// (Astra R1): the lookup must always ask absolute names.
func cnames(table map[string]string) cnameLookup {
	return func(_ context.Context, name string) (string, error) {
		bare, absolute := strings.CutSuffix(name, ".")
		if !absolute {
			return name + ".search.example.net.", nil
		}
		if target, ok := table[bare]; ok {
			return target, nil
		}
		return "", &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
}

// wildcardZone answers like a zone holding *.<zone> CNAME <target>: every
// name under the zone that has no explicit record (none here) gets target.
func wildcardZone(zone, target string) cnameLookup {
	return func(_ context.Context, name string) (string, error) {
		if !strings.HasSuffix(name, "."+zone+".") {
			return "", &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		}
		return target, nil
	}
}

func TestPreIssueChallengeName(t *testing.T) {
	const zone = "acme.example.com"
	temporary := func(_ context.Context, name string) (string, error) {
		return "", &net.DNSError{Err: "i/o timeout", Name: name, IsTimeout: true, IsTemporary: true}
	}
	long := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + "." + strings.Repeat("d", 40) + ".ti.example"
	for _, c := range []struct {
		name   string
		host   string
		zone   string
		lookup cnameLookup
		want   string
		errHas string
	}{
		{name: "no CNAME: direct, as before", host: "billing.example.com", zone: zone,
			lookup: cnames(nil), want: "_acme-challenge.billing.example.com"},
		{name: "no CNAME and no zone: direct", host: "billing.example.com",
			lookup: cnames(nil), want: "_acme-challenge.billing.example.com"},
		{name: "the resolver answers the name itself: direct", host: "billing.example.com", zone: zone,
			lookup: cnames(map[string]string{"_acme-challenge.billing.example.com": "_acme-challenge.billing.example.com."}),
			want:   "_acme-challenge.billing.example.com"},
		{name: "CNAME into the delegation zone: delegated", host: "go.ti.example", zone: zone,
			lookup: cnames(map[string]string{"_acme-challenge.go.ti.example": "_acme-challenge.go.ti.example.acme.example.com."}),
			want:   "_acme-challenge.go.ti.example.acme.example.com"},
		{name: "case and trailing dot do not matter", host: "go.ti.example", zone: zone,
			lookup: cnames(map[string]string{"_acme-challenge.go.ti.example": "_ACME-Challenge.Go.Ti.Example.Acme.Example.COM."}),
			want:   "_acme-challenge.go.ti.example.acme.example.com"},
		{name: "CNAME elsewhere: refused, naming the record to create", host: "go.ti.example", zone: zone,
			lookup: cnames(map[string]string{"_acme-challenge.go.ti.example": "_acme-challenge.go.ti.example.other.example.net."}),
			errHas: "_acme-challenge.go.ti.example.acme.example.com"},
		{name: "a zone-level CNAME target is not this name's: refused", host: "go.ti.example", zone: zone,
			lookup: cnames(map[string]string{"_acme-challenge.go.ti.example": "_acme-challenge.ti.example.acme.example.com."}),
			errHas: "_acme-challenge.go.ti.example.acme.example.com"},
		{name: "CNAME with no delegation zone: refused, naming the setting", host: "go.ti.example",
			lookup: cnames(map[string]string{"_acme-challenge.go.ti.example": "_acme-challenge.go.ti.example.acme.example.com."}),
			errHas: "CARLOS_ACME_DELEGATION_ZONE"},
		{name: "a wildcard CNAME in the zone: direct, as before (Fable R1)", host: "new.example.com", zone: zone,
			lookup: wildcardZone("example.com", "lb.elsewhere.net."), want: "_acme-challenge.new.example.com"},
		{name: "a wildcard CNAME and no delegation zone: direct", host: "new.example.com",
			lookup: wildcardZone("example.com", "lb.elsewhere.net."), want: "_acme-challenge.new.example.com"},
		{name: "an explicit foreign CNAME beside a same-target wildcard: direct, as main does (accepted, Astra R2)",
			host: "go.ti.example", zone: zone,
			lookup: func(ctx context.Context, name string) (string, error) {
				if name == "_acme-challenge.go.ti.example." || strings.HasSuffix(name, ".go.ti.example.") {
					return "foreign.example.net.", nil
				}
				return cnames(nil)(ctx, name)
			},
			want: "_acme-challenge.go.ti.example"},
		{name: "a lookup that could not answer: no order this time", host: "go.ti.example", zone: zone,
			lookup: temporary, errHas: "look up"},
		{name: "composed name over 253 bytes: refused", host: long, zone: zone,
			lookup: cnames(map[string]string{"_acme-challenge." + long: "_acme-challenge." + long + "." + zone + "."}),
			errHas: "253"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := preIssueChallenge(context.Background(), c.host, c.zone, c.lookup)
			if c.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), c.errHas) {
					t.Fatalf("preIssueChallenge = %q, %v; want an error naming %q", got, err, c.errHas)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("preIssueChallenge = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

// TestPreIssueE2EDelegated is #1441's scenario end to end: the name's zone is
// one the provider does not hold (its records live elsewhere), the zone's
// owner has CNAMEd _acme-challenge.<name> into the delegation zone, and the CA
// follows that CNAME. The issuer writes the TXT only inside the delegation
// zone, the CA validates it there, and the certificate is published for every
// edge.
func TestPreIssueE2EDelegated(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	const host = "go.ti.example"
	const zone = "acme.example.com"
	delegated := "_acme-challenge." + host + "." + zone
	dns := newLiveDNS("example.com") // holds the delegation zone, not ti.example
	table := map[string]string{"_acme-challenge." + host: delegated + "."}
	ca := newFakeACME(t)
	// The CA resolves the way Let's Encrypt does: through the CNAME.
	ca.dns01TXT = func(name string) []string {
		if target, ok := table[name]; ok {
			return dns.lookup(strings.TrimSuffix(target, "."))
		}
		return dns.lookup(name)
	}

	p, store, _ := testPreIssuer(t, []string{"ti.example"}, staticClaims(proven(host)), nil)
	p.order = dns01OrderFunc(p.cache, ca.directoryURL(), dns, zone, cnames(table))
	p.pass(context.Background())
	ca.checkFaults(t)

	if _, orders := ca.counts(); orders != 1 {
		t.Fatalf("CA saw %d orders, want 1", orders)
	}
	if got := dns.presented; !slices.Equal(got, []string{delegated}) {
		t.Fatalf("challenge published at %v, want only %s", got, delegated)
	}
	if got := dns.cleaned; !slices.Equal(got, []string{delegated}) {
		t.Fatalf("challenge cleanup %v: the TXT must not outlive the order", got)
	}
	body, err := certStoreGet(t, store, certKey(host))
	if err != nil {
		t.Fatalf("control/certs/%s: %v", host, err)
	}
	if cert, err := parseCertEntry(body); err != nil || cert.Leaf.VerifyHostname(host) != nil {
		t.Fatalf("published entry does not cover %s: %v", host, err)
	}
}

// A CNAME that points anywhere but the delegation target never reaches the
// CA: the order is refused before any account, order or TXT, and the name
// backs off like any failed order.
func TestPreIssueForeignCNAMENeverReachesTheCA(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	const host = "go.ti.example"
	// The provider holds a copy of ti.example (#1441's shape), so only the
	// CNAME refusal, not a missing zone, can keep this away from the CA
	// (Astra R2).
	dns := newLiveDNS("example.com", "other.example.net", "ti.example")
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup
	table := map[string]string{"_acme-challenge." + host: "_acme-challenge." + host + ".other.example.net."}

	p, _, _ := testPreIssuer(t, []string{"ti.example"}, staticClaims(proven(host)), nil)
	p.order = dns01OrderFunc(p.cache, ca.directoryURL(), dns, "acme.example.com", cnames(table))
	p.pass(context.Background())

	if accounts, orders := ca.counts(); accounts != 0 || orders != 0 {
		t.Fatalf("CA saw %d accounts, %d orders; want none", accounts, orders)
	}
	if len(dns.presented) != 0 {
		t.Fatalf("challenge published at %v; want nothing written", dns.presented)
	}
	if !p.backingOff(host, p.now()) {
		t.Fatal("a refused name must back off like a failed order")
	}
}

// The zone comes from one reader for both users of it: the wildcard manager
// and the pre-issuer must never disagree about where delegated challenges go.
func TestACMEDelegationZoneFromEnv(t *testing.T) {
	for raw, want := range map[string]string{
		"":                   "",
		" Acme.Example.com ": "acme.example.com",
		"not a zone":         "",
		"acme.example.com":   "acme.example.com",
	} {
		if got := acmeDelegationZone(raw, false); got != want {
			t.Errorf("acmeDelegationZone(%q) = %q, want %q", raw, got, want)
		}
	}
}

// A delegated pre-issue and the delegated wildcard for the same parent answer
// at the same name inside the delegation zone; both must complete (Fable R1
// P3, the delegated twin of TestSameChallengeNameOrdersDoNotCollide).
func TestSameDelegatedChallengeNameOrdersDoNotCollide(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	const parent = "go.ti.example"
	const zone = "acme.example.com"
	delegated := "_acme-challenge." + parent + "." + zone
	table := map[string]string{"_acme-challenge." + parent: delegated + "."}
	dns := &replaceDNS{txt: map[string]string{}, second: make(chan struct{})}
	ca := newFakeACME(t)
	ca.dns01TXT = func(name string) []string {
		if target, ok := table[name]; ok {
			return dns.lookup(strings.TrimSuffix(target, "."))
		}
		return dns.lookup(name)
	}
	cache := autocert.DirCache(t.TempDir())
	w := newWildcardManager(nil, "", func() []string { return nil }, func() []string { return []string{parent} }, zone, cache, dns)
	w.directory = ca.directoryURL()
	w.refresh()
	if got := w.challengeFQDN(parent); got != delegated {
		t.Fatalf("wildcard challenge at %s, want %s", got, delegated)
	}
	apex := dns01OrderFunc(cache, ca.directoryURL(), dns, zone, cnames(table))

	var wg sync.WaitGroup
	var werr, aerr error
	wg.Add(2)
	go func() { defer wg.Done(); werr = w.obtain(context.Background(), parent) }()
	go func() { defer wg.Done(); _, _, aerr = apex(context.Background(), parent) }()
	wg.Wait()
	if werr != nil || aerr != nil {
		t.Fatalf("wildcard: %v; apex: %v — one order overwrote the other's delegated challenge", werr, aerr)
	}
	ca.checkFaults(t)
}
