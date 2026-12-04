package edge

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// ---- the fake CA's dns-01 mode -----------------------------------------------

// validateDNS01 is the fake CA's dns-01 check (fakeACME.dns01TXT): the TXT
// at _acme-challenge.<identifier> must carry base64url(sha256(keyAuth)), the
// key authorization being token + "." + the ordering account's thumbprint.
// Like the http-01 check it is a proof, not a narration: the value can only
// be right if the account that ordered published it where the CA looks.
func (ca *fakeACME) validateDNS01(w http.ResponseWriter, id string, o *fakeACMEOrder, domain, token, thumb string) {
	sum := sha256.Sum256([]byte(token + "." + thumb))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	name := "_acme-challenge." + strings.TrimPrefix(domain, "*.")
	valid := slices.Contains(ca.dns01TXT(name), want)

	ca.mu.Lock()
	ca.validations = append(ca.validations, fakeACMEValidation{url: "dns:" + name, host: domain, token: token, ok: valid})
	if valid {
		o.authz, o.status = "valid", "ready"
	} else {
		o.authz, o.status = "invalid", "invalid"
		ca.faults = append(ca.faults, fmt.Sprintf("dns-01 for %s: no TXT %q at %s", domain, want, name))
	}
	ca.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]string{
		"type": "dns-01", "url": ca.url("/chal/" + id), "token": token, "status": "valid",
	})
}

// liveDNS is a DNS provider whose records the fake CA can read: present adds
// a TXT, cleanup removes it, and checkZone answers from a fixed zone list.
type liveDNS struct {
	mu        sync.Mutex
	zones     []string
	txt       map[string][]string
	presented []string // fqdn, in order
	cleaned   []string // fqdn, in order
}

func newLiveDNS(zones ...string) *liveDNS {
	return &liveDNS{zones: zones, txt: map[string][]string{}}
}

func (d *liveDNS) holds(fqdn string) bool {
	for _, z := range d.zones {
		if fqdn == z || strings.HasSuffix(fqdn, "."+z) {
			return true
		}
	}
	return false
}

func (d *liveDNS) checkZone(_ context.Context, fqdn string) error {
	if !d.holds(fqdn) {
		return errNoZone
	}
	return nil
}

func (d *liveDNS) present(_ context.Context, fqdn, value string) (func(context.Context) error, error) {
	if !d.holds(fqdn) {
		return nil, errNoZone
	}
	d.mu.Lock()
	d.txt[fqdn] = append(d.txt[fqdn], value)
	d.presented = append(d.presented, fqdn)
	d.mu.Unlock()
	return func(context.Context) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.txt[fqdn] = slices.DeleteFunc(d.txt[fqdn], func(v string) bool { return v == value })
		d.cleaned = append(d.cleaned, fqdn)
		return nil
	}, nil
}

func (d *liveDNS) lookup(name string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.txt[name]...)
}

// noTXTWait skips the real-resolver wait for a test's duration: the records
// live in liveDNS, which no resolver can see.
func noTXTWait(t *testing.T) {
	t.Helper()
	prev := dns01TXTWait
	dns01TXTWait = func(context.Context, string, string, time.Duration) {}
	t.Cleanup(func() { dns01TXTWait = prev })
}

// ---- fixtures ------------------------------------------------------------------

// proven is a served, proven claim: what an attach writes once the hostname
// is verified.
func proven(host string) domains.Claim {
	return domains.Claim{Schema: 1, Host: host, Account: "acct", App: "shop", Route: "shop.acct.apps.example.net"}
}

func staticClaims(cs ...domains.Claim) func(context.Context) ([]domains.Claim, error) {
	return func(context.Context) ([]domains.Claim, error) { return cs, nil }
}

// fakeOrder is an order seam that mints a self-signed leaf for the host (a
// real CA round trip is TestPreIssueE2E's job) and counts what it was asked.
type fakeOrder struct {
	mu    sync.Mutex
	asked []string
	fail  error
	life  time.Duration
}

func (f *fakeOrder) order(t *testing.T) func(context.Context, string) (*tls.Certificate, *ecdsa.PrivateKey, error) {
	return func(_ context.Context, host string) (*tls.Certificate, *ecdsa.PrivateKey, error) {
		f.mu.Lock()
		f.asked = append(f.asked, host)
		fail, life := f.fail, f.life
		f.mu.Unlock()
		if fail != nil {
			return nil, nil, fail
		}
		if life == 0 {
			life = 90 * 24 * time.Hour
		}
		cert, key := selfSignedLeaf(t, host, time.Now().Add(life))
		return cert, key, nil
	}
}

func (f *fakeOrder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

// testPreIssuer is a pre-issuer over a DirStore bucket and a publishing cache
// on a held gate, with the claims and order seams given.
func testPreIssuer(t *testing.T, zones []string, claims func(context.Context) ([]domains.Claim, error), order func(context.Context, string) (*tls.Certificate, *ecdsa.PrivateKey, error)) (*preIssuer, release.Store, autocert.Cache) {
	t.Helper()
	store := release.NewDirStore(t.TempDir())
	local := autocert.DirCache(t.TempDir())
	held := func() (context.Context, bool) { return context.Background(), true }
	cache := &publishingCache{inner: local, s: store, issuer: held}
	published := func(name string) ([]byte, bool) {
		b, err := certStoreGet(t, store, certKey(name))
		return b, err == nil
	}
	p := newPreIssuer(zones, []string{"acct"}, cache, store, held, claims, published, nil, order)
	return p, store, local
}

// ---- the end-to-end proof: certificate before DNS ------------------------------

// TestPreIssueE2E is #1293's scenario. A hostname is attached under a zone
// the deployment's DNS provider writes, and nothing points at the deployment
// yet. The issuer orders over dns-01 through a real ACME exchange (the fake
// CA checks the TXT value against the ordering account), the certificate
// lands in control/certs/<host>, and ANOTHER edge, one that is not the
// issuer, serves it for the hostname straight from its mirror. That last
// step is the one that failed on 11-19.
func TestPreIssueE2E(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	const host = "billing.example.com"
	dns := newLiveDNS("example.com")
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup

	p, store, _ := testPreIssuer(t, []string{"example.com"}, staticClaims(proven(host)), nil)
	p.order = dns01OrderFunc(p.cache, ca.directoryURL(), dns, "", cnames(nil))

	p.pass(context.Background())
	ca.checkFaults(t)

	if _, orders := ca.counts(); orders != 1 {
		t.Fatalf("CA saw %d orders, want 1", orders)
	}
	if got := dns.presented; !slices.Equal(got, []string{"_acme-challenge." + host}) {
		t.Fatalf("challenge published at %v, want only _acme-challenge.%s", got, host)
	}
	if got := dns.cleaned; !slices.Equal(got, []string{"_acme-challenge." + host}) {
		t.Fatalf("challenge cleanup %v: the TXT must not outlive the order", got)
	}
	body, err := certStoreGet(t, store, certKey(host))
	if err != nil {
		t.Fatalf("control/certs/%s: %v — the certificate must be published for every edge", host, err)
	}
	cert, err := parseCertEntry(body)
	if err != nil || cert.Leaf.VerifyHostname(host) != nil {
		t.Fatalf("published entry does not cover %s: %v", host, err)
	}
	if cert.Leaf.Issuer.CommonName != ca.root.Subject.CommonName {
		t.Fatalf("published leaf issued by %q, want the CA's", cert.Leaf.Issuer.CommonName)
	}

	// The home box: a gated mirror on another disk, whose autocert refuses
	// exactly as IE's did on 11-19.
	home := newCertMirror(store, autocert.DirCache(t.TempDir()))
	if err := home.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	refuse := func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, errNotIssuer }
	got, err := home.wrapGetCertificate(refuse)(&tls.ClientHelloInfo{ServerName: host})
	if err != nil || got == nil || got.Leaf.VerifyHostname(host) != nil {
		t.Fatalf("home box handshake for %s: cert %v, err %v — want the pre-issued certificate", host, got != nil, err)
	}

	// A second pass finds the published certificate current and orders
	// nothing.
	p.pass(context.Background())
	if _, orders := ca.counts(); orders != 1 {
		t.Fatalf("second pass ordered again: CA saw %d orders", orders)
	}
}

// The wildcard manager's orders run through the same dns01Order after the
// refactor; this pins that a *.<parent> order still completes and covers.
func TestWildcardObtainOverDNS01(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	dns := newLiveDNS("example.com")
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup
	w := newWildcardManager([]string{"go.example.com"}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), dns)
	w.directory = ca.directoryURL()
	w.refresh()
	if err := w.obtain(context.Background(), "go.example.com"); err != nil {
		t.Fatal(err)
	}
	ca.checkFaults(t)
	if c := w.certFor("x.go.example.com"); c == nil {
		t.Fatal("wildcard not serving after obtain")
	}
	if got := dns.presented; !slices.Equal(got, []string{"_acme-challenge.go.example.com"}) {
		t.Fatalf("challenge published at %v", got)
	}
}

// ---- which names --------------------------------------------------------------

func TestPreIssueCandidates(t *testing.T) {
	pending := proven("pending.example.com")
	pending.Pending, pending.PendingUntil = true, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	// A first static route's claim has no Route (domainattach.go): kept.
	firstRoute := proven("firstroute.example.com")
	firstRoute.Route = ""
	regional := proven("regional.example.com")
	regional.Route = ""
	regional.Schema = 2
	regional.Placements = []domains.Placement{{Region: "ie", Host: "shop-ie.acct.apps.example.net"}}
	catchall := proven("*.example.com")
	stranger := proven("stranger.example.com")
	stranger.Account = "other"

	claims := []domains.Claim{
		proven("Billing.Example.com"), // case folds
		proven("billing.example.com"), // and dedupes
		proven("example.com"),         // the zone apex is inside the zone
		proven("deep.a.b.example.com"),
		proven("badexample.com"), // a suffix, not a subdomain
		proven("shop.other.test"),
		proven("x.covered.example.com"),
		pending,
		firstRoute,
		regional,
		catchall,
		stranger, // an account the operator did not name
	}
	p, _, _ := testPreIssuer(t, []string{"example.com"}, nil, nil)
	p.covered = func(h string) bool { return strings.HasSuffix(h, ".covered.example.com") }
	got := p.candidates(claims)
	want := []string{"billing.example.com", "deep.a.b.example.com", "example.com", "firstroute.example.com", "regional.example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestDNS01AccountsFromEnv(t *testing.T) {
	got := parseDNS01Accounts(" abc ,,not a sqid,abc,xyz", true)
	if want := []string{"abc", "xyz"}; !slices.Equal(got, want) {
		t.Fatalf("parseDNS01Accounts = %v, want %v", got, want)
	}
	if parseDNS01Accounts("", true) != nil {
		t.Fatal("unset must be nil: the feature is off")
	}
}

func TestDNS01ZonesFromEnv(t *testing.T) {
	got := parseDNS01Zones(" Example.com. ,,ti.example ,not a zone, example.com,*.wild.test", true)
	want := []string{"example.com", "ti.example"}
	if !slices.Equal(got, want) {
		t.Fatalf("parseDNS01Zones = %v, want %v", got, want)
	}
	if parseDNS01Zones("", true) != nil {
		t.Fatal("unset must be nil: the feature is off")
	}
}

// ---- when to order --------------------------------------------------------------

func TestPreIssueDue(t *testing.T) {
	now := time.Now()
	leaf := func(life, left time.Duration) *tls.Certificate {
		c, _ := selfSignedLeaf(t, "h.example.com", now.Add(left))
		c.Leaf.NotBefore = now.Add(left - life)
		return c
	}
	day := 24 * time.Hour
	// 90-day: autocert renews at 30 days left; we go a week before that.
	if preIssueDue(leaf(90*day, 38*day).Leaf, now) {
		t.Fatal("90-day cert, 38 days left: not due yet")
	}
	if !preIssueDue(leaf(90*day, 36*day).Leaf, now) {
		t.Fatal("90-day cert, 36 days left: due (ahead of autocert's 30)")
	}
	// 45-day: autocert's threshold is lifetime/3 = 15 days; ours stays ahead.
	if preIssueDue(leaf(45*day, 20*day).Leaf, now) {
		t.Fatal("45-day cert, 20 days left: not due yet")
	}
	if !preIssueDue(leaf(45*day, 17*day).Leaf, now) {
		t.Fatal("45-day cert, 17 days left: due")
	}
}

func TestPreIssueOrdersOnlyWhatLacksACurrentCert(t *testing.T) {
	e2eQuietLogs(t)
	fo := &fakeOrder{}
	p, store, _ := testPreIssuer(t, []string{"example.com"},
		staticClaims(proven("fresh.example.com"), proven("stale.example.com"), proven("none.example.com")), fo.order(t))
	ctx := context.Background()
	day := 24 * time.Hour
	now := time.Now()
	for name, raw := range map[string][]byte{
		// 90-day certificates: 80 days left, and 10 left (inside the window).
		"fresh.example.com": e2eDatedCertPEM(t, "fresh.example.com", now.Add(-10*day), now.Add(80*day)),
		"stale.example.com": e2eDatedCertPEM(t, "stale.example.com", now.Add(-80*day), now.Add(10*day)),
	} {
		if err := putCert(ctx, store, name, raw); err != nil {
			t.Fatal(err)
		}
	}
	p.pass(ctx)
	got := append([]string(nil), fo.asked...)
	slices.Sort(got)
	if want := []string{"none.example.com", "stale.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("ordered %v, want %v", got, want)
	}
	for _, h := range got {
		body, err := certStoreGet(t, store, certKey(h))
		if err != nil {
			t.Fatalf("%s not published: %v", h, err)
		}
		if c, err := parseCertEntry(body); err != nil || preIssueDue(c.Leaf, time.Now()) {
			t.Fatalf("%s: published entry not current (%v)", h, err)
		}
	}
}

// ---- who orders ---------------------------------------------------------------

// A box that is not the issuer reads no claims and orders nothing: the claim
// listing is the issuer's cost alone.
func TestPreIssueNonIssuerDoesNothing(t *testing.T) {
	fo := &fakeOrder{}
	read := 0
	claims := func(context.Context) ([]domains.Claim, error) {
		read++
		return []domains.Claim{proven("billing.example.com")}, nil
	}
	p, _, _ := testPreIssuer(t, []string{"example.com"}, claims, fo.order(t))
	p.issuer = func() (context.Context, bool) { return nil, false }
	p.pass(context.Background())
	if read != 0 || fo.count() != 0 {
		t.Fatalf("non-issuer read claims %d times and ordered %d", read, fo.count())
	}
}

// ---- failure and bounds ---------------------------------------------------------

func TestPreIssueBackoff(t *testing.T) {
	e2eQuietLogs(t)
	fo := &fakeOrder{fail: errors.New("CA said no")}
	p, _, _ := testPreIssuer(t, []string{"example.com"}, staticClaims(proven("a.example.com")), fo.order(t))
	now := time.Now()
	p.now = func() time.Time { return now }
	ctx := context.Background()
	p.pass(ctx)
	p.pass(ctx)
	if fo.count() != 1 {
		t.Fatalf("failed name retried inside its backoff: %d orders", fo.count())
	}
	now = now.Add(preIssueRetry + time.Second)
	p.pass(ctx)
	if fo.count() != 2 {
		t.Fatalf("failed name not retried after the backoff: %d orders", fo.count())
	}

	// A zone the provider does not hold waits the long retry.
	fo.mu.Lock()
	fo.fail = fmt.Errorf("cannot publish the DNS-01 challenge: %w", errNoZone)
	fo.mu.Unlock()
	now = now.Add(preIssueRetry + time.Second)
	p.pass(ctx)
	now = now.Add(preIssueRetry + time.Second)
	p.pass(ctx)
	if fo.count() != 3 {
		t.Fatalf("no-zone name retried after an hour: %d orders", fo.count())
	}
	now = now.Add(noZoneRetry)
	p.pass(ctx)
	if fo.count() != 4 {
		t.Fatalf("no-zone name never retried: %d orders", fo.count())
	}
}

func TestPreIssueCaps(t *testing.T) {
	e2eQuietLogs(t)
	fo := &fakeOrder{}
	var cs []domains.Claim
	for i := range 3 * preIssueOrdersPerHour {
		cs = append(cs, proven(fmt.Sprintf("h%02d.example.com", i)))
	}
	p, _, _ := testPreIssuer(t, []string{"example.com"}, staticClaims(cs...), fo.order(t))
	now := time.Now()
	p.now = func() time.Time { return now }
	ctx := context.Background()
	p.pass(ctx)
	if fo.count() != preIssueOrdersPerPass {
		t.Fatalf("one pass placed %d orders, want the per-pass cap %d", fo.count(), preIssueOrdersPerPass)
	}
	for range 2 * preIssueOrdersPerHour {
		now = now.Add(preIssueInterval)
		p.pass(ctx)
	}
	if fo.count() > preIssueOrdersPerHour+preIssueOrdersPerPass {
		t.Fatalf("%d orders inside about an hour, want at most the hourly cap %d", fo.count(), preIssueOrdersPerHour)
	}
	now = now.Add(2 * time.Hour)
	before := fo.count()
	p.pass(ctx)
	if fo.count() == before {
		t.Fatal("hourly cap never released")
	}
}

// A certificate this box holds locally but the bucket lacks (a publish that
// failed) is republished, not ordered again.
func TestPreIssueRepublishesALocalCert(t *testing.T) {
	e2eQuietLogs(t)
	fo := &fakeOrder{}
	const host = "billing.example.com"
	p, store, local := testPreIssuer(t, []string{"example.com"}, staticClaims(proven(host)), fo.order(t))
	ctx := context.Background()
	c, _ := selfSignedLeaf(t, host, time.Now().Add(80*24*time.Hour))
	raw, err := encodeWildcardPEM(c, c.PrivateKey.(*ecdsa.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Put(ctx, host, raw); err != nil {
		t.Fatal(err)
	}
	p.pass(ctx)
	if fo.count() != 0 {
		t.Fatalf("ordered %d times for a name with a current local cert", fo.count())
	}
	if got, err := certStoreGet(t, store, certKey(host)); err != nil || string(got) != string(raw) {
		t.Fatalf("local cert not republished to the bucket: %v", err)
	}
}

// The claims read failing is logged and the pass ends: nothing is ordered on
// a partial picture.
func TestPreIssueClaimsReadFailure(t *testing.T) {
	e2eQuietLogs(t)
	fo := &fakeOrder{}
	p, _, _ := testPreIssuer(t, []string{"example.com"},
		func(context.Context) ([]domains.Claim, error) { return nil, errors.New("bucket down") }, fo.order(t))
	p.pass(context.Background())
	if fo.count() != 0 {
		t.Fatal("ordered after a failed claims read")
	}
}

// Names that keep failing must not spend the hourly budget ahead of a name
// that was never tried (Astra R1 P2).
func TestPreIssueFailuresDoNotStarveOthers(t *testing.T) {
	e2eQuietLogs(t)
	var cs []domains.Claim
	for i := range preIssueOrdersPerHour + 5 {
		cs = append(cs, proven(fmt.Sprintf("a%02d.example.com", i)))
	}
	cs = append(cs, proven("zz.example.com"))
	var mu sync.Mutex
	var asked []string
	order := func(_ context.Context, host string) (*tls.Certificate, *ecdsa.PrivateKey, error) {
		mu.Lock()
		asked = append(asked, host)
		mu.Unlock()
		if host != "zz.example.com" {
			return nil, nil, errors.New("CA said no")
		}
		cert, key := selfSignedLeaf(t, host, time.Now().Add(90*24*time.Hour))
		return cert, key, nil
	}
	p, _, _ := testPreIssuer(t, []string{"example.com"}, staticClaims(cs...), order)
	now := time.Now()
	p.now = func() time.Time { return now }
	for range 180 {
		p.pass(context.Background())
		now = now.Add(preIssueInterval)
	}
	if !slices.Contains(asked, "zz.example.com") {
		t.Fatalf("zz.example.com never tried in three hours of passes (%d orders, all for failing names)", len(asked))
	}
}

// replaceDNS keeps ONE value per name, as Route 53's UPSERT does, and holds
// the first publication open briefly so that a second order for the same
// name, if nothing serializes them, overwrites it before the CA looks.
type replaceDNS struct {
	mu     sync.Mutex
	txt    map[string]string
	second chan struct{}
	calls  int
}

func (d *replaceDNS) checkZone(context.Context, string) error { return nil }

func (d *replaceDNS) present(_ context.Context, fqdn, value string) (func(context.Context) error, error) {
	d.mu.Lock()
	d.calls++
	n := d.calls
	d.txt[fqdn] = value
	d.mu.Unlock()
	if n == 1 {
		select {
		case <-d.second:
		case <-time.After(300 * time.Millisecond):
		}
	} else {
		close(d.second)
	}
	return func(context.Context) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.txt[fqdn] == value {
			delete(d.txt, fqdn)
		}
		return nil
	}, nil
}

func (d *replaceDNS) lookup(name string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.txt[name]; ok {
		return []string{v}
	}
	return nil
}

// An apex pre-issue and the wildcard for the same parent answer at the same
// challenge name; both must complete (Astra R1 P1).
func TestSameChallengeNameOrdersDoNotCollide(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	dns := &replaceDNS{txt: map[string]string{}, second: make(chan struct{})}
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup
	cache := autocert.DirCache(t.TempDir())
	w := newWildcardManager([]string{"go.example.com"}, "", func() []string { return nil }, nil, "", cache, dns)
	w.directory = ca.directoryURL()
	w.refresh()
	apex := dns01OrderFunc(cache, ca.directoryURL(), dns, "", cnames(nil))

	var wg sync.WaitGroup
	var werr, aerr error
	wg.Add(2)
	go func() { defer wg.Done(); werr = w.obtain(context.Background(), "go.example.com") }()
	go func() { defer wg.Done(); _, _, aerr = apex(context.Background(), "go.example.com") }()
	wg.Wait()
	if werr != nil || aerr != nil {
		t.Fatalf("wildcard: %v; apex: %v — one order overwrote the other's challenge", werr, aerr)
	}
	ca.checkFaults(t)
}

func TestDNS01ScopeAllows(t *testing.T) {
	s := DNS01Scope{Zones: []string{"example.com"}, Accounts: []string{"acct"}}
	for _, c := range []struct {
		host, account string
		want          bool
	}{
		{"example.com", "acct", true},
		{"Billing.Example.com.", "acct", true},
		{"a.b.example.com", "acct", true},
		{"badexample.com", "acct", false},
		{"billing.example.com", "other", false},
		{"billing.example.com", "", false},
		{"billing.example.org", "acct", false},
	} {
		if got := s.Allows(c.host, c.account); got != c.want {
			t.Errorf("Allows(%q, %q) = %v, want %v", c.host, c.account, got, c.want)
		}
	}
	if (DNS01Scope{}).Allows("example.com", "acct") {
		t.Error("the zero scope must allow nothing")
	}
	env := map[string]string{"CARLOS_DNS01_ZONES": "example.com, bad zone", "CARLOS_DNS01_ACCOUNTS": "acct,not a sqid"}
	got := DNS01ScopeFromEnv(func(k string) string { return env[k] })
	if !slices.Equal(got.Zones, []string{"example.com"}) || !slices.Equal(got.Accounts, []string{"acct"}) {
		t.Errorf("DNS01ScopeFromEnv = %+v", got)
	}
}
