package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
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

// The warm set is "exact hosts we serve that are not under the apps domain
// and not wildcard-covered". Each exclusion below is a separate bug if it
// regresses.
func TestWarmSetSelectsCustomDomainsOnly(t *testing.T) {
	e := &Edge{}
	e.upstreams.Store(&map[string]upstream{
		"www.customer.test":         {},
		"shop.customer.test":        {},
		"app.acct.oncarlos.test":    {}, // platform host — apps domain
		"c1.app.acct.oncarlos.test": {}, // canary — apps domain, 3 labels
		"*.catchall.test":           {}, // catch-all — wildcard covers it
		"one.go.tito.test":          {}, // one label under a configured parent
		"deep.one.go.tito.test":     {}, // TWO labels under it: NOT covered
	})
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
	e := &Edge{}
	e.upstreams.Store(&map[string]upstream{"new.acct.test": {}})
	// currentParents lists the parent; no cert exists for it anywhere.
	if got := e.warmSet("oncarlos.test", func() []string { return []string{"acct.test"} }); len(got) != 0 {
		t.Fatalf("warm set = %v; a configured parent covers its children whether or not its cert exists yet", got)
	}
}

func TestWarmSetWithNoWildcardManagerCoversNothing(t *testing.T) {
	e := &Edge{}
	e.upstreams.Store(&map[string]upstream{"www.customer.test": {}})
	if got := e.warmSet("oncarlos.test", nil); len(got) != 1 || got[0] != "www.customer.test" {
		t.Fatalf("warm set = %v, want the custom domain", got)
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
	w := newCertWarm(nil, nil, nil, nil)
	w.fail("a.test", rateLimited)
	w.fail("b.test", errors.New("connection refused"))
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
	)
	d := w.pass()
	if calls != warmOrdersPerPass {
		t.Fatalf("placed %d orders, want the cap of %d", calls, warmOrdersPerPass)
	}
	if d != warmCappedDelay {
		t.Fatalf("capped pass returned %s, want the short %s so the backlog drains", d, warmCappedDelay)
	}
}
