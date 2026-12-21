package edge

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// Task 2 of pq-cert-keys (spec §1): the wildcard layer serves the P-384
// wildcard only to a hello that accepts it, and otherwise an existing exact
// CARLOS certificate the hello does accept. It never orders.

const (
	fitParent = "go.example.com"
	fitHost   = "x.go.example.com"
)

// fitDefaultHello is a current browser: TLS 1.3, P-384 and P-256 ECDSA, RSA
// PSS, and the post-quantum hybrid group first.
func fitDefaultHello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:        host,
		SupportedVersions: []uint16{tls.VersionTLS13},
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP384AndSHA384, tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256},
		SupportedCurves:   []tls.CurveID{tls.X25519MLKEM768, tls.CurveP384, tls.CurveP256},
		CipherSuites:      []uint16{tls.TLS_AES_128_GCM_SHA256},
	}
}

// fitFixture is a P-384 wildcard obtained from the fake CA for fitParent, a
// mirror over a bucket, and a local cert cache that counts its reads.
type fitFixture struct {
	ca     *fakeACME
	w      *wildcardManager
	s      release.Store
	m      *certMirror
	local  *countingCache
	orders int
}

func newFitFixture(t *testing.T) *fitFixture {
	t.Helper()
	e2eQuietLogs(t)
	noTXTWait(t)
	dns := newLiveDNS("example.com")
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup
	w := newWildcardManager([]string{fitParent}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), dns)
	w.directory = ca.directoryURL()
	w.refresh()
	if err := w.obtain(context.Background(), fitParent); err != nil {
		t.Fatal(err)
	}
	ca.checkFaults(t)
	wc := w.certFor(fitHost)
	if wc == nil {
		t.Fatal("wildcard not serving after obtain")
	}
	if k, ok := wc.Leaf.PublicKey.(*ecdsa.PublicKey); !ok || k.Curve != elliptic.P384() {
		t.Fatalf("wildcard key %T, want P-384 (Task 1)", wc.Leaf.PublicKey)
	}
	// The premise of every modernHello case: it cannot take this wildcard.
	if modernHello(fitHost).SupportsCertificate(wc) == nil {
		t.Fatal("modernHello accepts the P-384 wildcard; the fixture proves nothing")
	}
	if err := fitDefaultHello(fitHost).SupportsCertificate(wc); err != nil {
		t.Fatalf("default hello refuses the wildcard: %v", err)
	}
	s := release.NewDirStore(t.TempDir())
	f := &fitFixture{ca: ca, w: w, s: s, m: newCertMirror(s, nil), local: newCountingCache(t)}
	_, f.orders = ca.counts()
	// Nothing below any test may order.
	t.Cleanup(func() {
		if _, orders := ca.counts(); orders != f.orders {
			t.Errorf("CA saw %d orders, want %d: the wildcard layer ordered", orders, f.orders)
		}
	})
	return f
}

func (f *fitFixture) wildcard() *tls.Certificate { return f.w.certFor(fitHost) }

// toSnapshot publishes an entry to the bucket and refreshes the mirror.
func (f *fitFixture) toSnapshot(t *testing.T, name string, body []byte) {
	t.Helper()
	putBucket(t, f.s, name, body)
	refreshMirror(t, f.m)
	if f.m.snapshot().certs[name] == nil {
		t.Fatalf("snapshot has no parsed %s", name)
	}
}

// toDisk writes an entry to the local cache without counting a Get.
func (f *fitFixture) toDisk(t *testing.T, name string, body []byte) {
	t.Helper()
	if err := f.local.Put(context.Background(), name, body); err != nil {
		t.Fatal(err)
	}
}

func (f *fitFixture) gets() int {
	f.local.mu.Lock()
	defer f.local.mu.Unlock()
	n := 0
	for _, c := range f.local.gets {
		n += c
	}
	return n
}

func (f *fitFixture) resetGets() {
	f.local.mu.Lock()
	clear(f.local.gets)
	f.local.mu.Unlock()
}

// chain is the wildcard layer over a counting inner, with exactFor(f.m,
// f.local).
func (f *fitFixture) chain(imports importLookup) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), *innerProbe) {
	p := &innerProbe{}
	return wrapGetCertificateImports(f.w, p.get, imports, exactFor(f.m, f.local)), p
}

type fitKey int

const (
	fitP256 fitKey = iota
	fitRSA
)

// fitLeaf is a genuine fake-CA leaf for dnsName, in autocert's cache layout
// (private key PEM, then the chain), with its parsed leaf.
func fitLeaf(t *testing.T, ca *fakeACME, dnsName string, kind fitKey, notBefore, notAfter time.Time) ([]byte, *x509.Certificate) {
	t.Helper()
	var buf bytes.Buffer
	var pub any
	switch kind {
	case fitP256:
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		_ = pem.Encode(&buf, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
		pub = &key.PublicKey
	case fitRSA:
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		_ = pem.Encode(&buf, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
		pub = &key.PublicKey
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 96))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if kind == fitRSA {
		tmpl.KeyUsage |= x509.KeyUsageKeyEncipherment
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.root, pub, ca.rootKey)
	if err != nil {
		t.Fatal(err)
	}
	_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: ca.root.Raw})
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), leaf
}

func liveLeaf(t *testing.T, ca *fakeACME, dnsName string, kind fitKey) ([]byte, *x509.Certificate) {
	return fitLeaf(t, ca, dnsName, kind, time.Now().Add(-time.Hour), time.Now().Add(60*24*time.Hour))
}

func expiredLeaf(t *testing.T, ca *fakeACME, dnsName string, kind fitKey) ([]byte, *x509.Certificate) {
	return fitLeaf(t, ca, dnsName, kind, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
}

func wantLeaf(t *testing.T, what string, got *tls.Certificate, err error, want *x509.Certificate) {
	t.Helper()
	if err != nil || got == nil || got.Leaf == nil || !got.Leaf.Equal(want) {
		t.Fatalf("%s: got %v (err %v), want leaf serial %v", what, leafSerial(got), err, want.SerialNumber)
	}
}

func wantWildcard(t *testing.T, f *fitFixture, what string, got *tls.Certificate, err error) {
	t.Helper()
	if err != nil || got != f.wildcard() {
		t.Fatalf("%s: got %v (err %v), want the wildcard", what, leafSerial(got), err)
	}
}

func leafSerial(c *tls.Certificate) any {
	if c == nil || c.Leaf == nil {
		return nil
	}
	return c.Leaf.SerialNumber
}

func TestWildcardFitServesWildcardWhenSupported(t *testing.T) {
	f := newFitFixture(t)
	body, _ := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, body)
	f.toDisk(t, fitHost, body)
	get, inner := f.chain(nil)
	c, err := get(fitDefaultHello(fitHost))
	wantWildcard(t, f, "default hello", c, err)
	if inner.count() != 0 {
		t.Fatal("inner reached")
	}
}

func TestWildcardFitPrefersCompatibleExact(t *testing.T) {
	f := newFitFixture(t)
	body, leaf := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, body)
	get, inner := f.chain(nil)
	c, err := get(modernHello(fitHost))
	wantLeaf(t, "modernHello", c, err, leaf)
	if err := modernHello(fitHost).SupportsCertificate(c); err != nil {
		t.Fatalf("served a certificate modernHello refuses: %v", err)
	}
	if inner.count() != 0 {
		t.Fatal("inner reached")
	}
}

func TestWildcardFitFallsBackToWildcard(t *testing.T) {
	f := newFitFixture(t)
	get, inner := f.chain(nil)
	c, err := get(modernHello(fitHost))
	wantWildcard(t, f, "modernHello, no exact entry", c, err)
	if inner.count() != 0 {
		t.Fatalf("inner called %d times, want 0", inner.count())
	}
}

func TestWildcardFitSkipsUnusableExact(t *testing.T) {
	f := newFitFixture(t)
	expired, _ := expiredLeaf(t, f.ca, fitHost, fitP256)
	other, _ := liveLeaf(t, f.ca, "other.go.example.com", fitRSA)
	f.toSnapshot(t, fitHost, expired)
	f.toSnapshot(t, fitHost+"+rsa", other)
	f.toDisk(t, fitHost, expired)
	f.toDisk(t, fitHost+"+rsa", other)
	get, _ := f.chain(nil)
	c, err := get(modernHello(fitHost))
	wantWildcard(t, f, "modernHello, only unusable exact entries", c, err)
	c, err = get(rsaOnlyHello(fitHost))
	wantWildcard(t, f, "rsaOnlyHello, only unusable exact entries", c, err)
}

var errFitSentinel = errors.New("inner sentinel")

// Paul's R3 ruling 1: only a tls-alpn-01 hello reaches inner. A covered
// name with an eligible import is answered here, with the import the lookup
// returned, and the lookup is consulted once per covered hello.
func TestWildcardFitLeavesOnlyALPN(t *testing.T) {
	f := newFitFixture(t)
	body, _ := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, body)
	const importedName = "imp.go.example.com"
	// An RSA leaf for importedName stands in for its eligible import.
	impBody, impLeaf := liveLeaf(t, f.ca, importedName, fitRSA)
	imp, err := parseCertEntry(impBody)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := &tls.Certificate{}
	var mu sync.Mutex
	calls, lookups := 0, 0
	inner := func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return sentinel, errFitSentinel
	}
	imports := func(n string, _ time.Time) *tls.Certificate {
		mu.Lock()
		lookups++
		mu.Unlock()
		if n == importedName {
			return imp
		}
		return nil
	}
	get := wrapGetCertificateImports(f.w, inner, imports, exactFor(f.m, f.local))

	alpn := modernHello(fitHost)
	alpn.SupportedProtos = []string{acme.ALPNProto}
	if c, err := get(alpn); c != sentinel || !errors.Is(err, errFitSentinel) {
		t.Fatalf("tls-alpn-01 hello: got %v, %v; want inner's", c, err)
	}
	c, err := get(rsaOnlyHello(importedName))
	wantLeaf(t, "imported name, rsaOnlyHello", c, err, impLeaf)
	c, err = get(fitDefaultHello(importedName))
	wantWildcard(t, f, "imported name, default hello", c, err)
	c, err = get(modernHello(importedName))
	wantLeaf(t, "imported name, modernHello (refuses the P-384 wildcard)", c, err, impLeaf)
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("inner called %d times, want 1 (the tls-alpn-01 hello)", calls)
	}
	if lookups != 3 {
		t.Fatalf("import looked up %d times, want once per covered hello (3)", lookups)
	}
}

func TestWildcardFitNoStoreReadsLocalCache(t *testing.T) {
	f := newFitFixture(t)
	body, leaf := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toDisk(t, fitHost, body)
	p := &innerProbe{}
	get := wrapGetCertificateImports(f.w, p.get, nil, exactFor(nil, f.local))
	c, err := get(modernHello(fitHost))
	wantLeaf(t, "modernHello, no mirror", c, err, leaf)
	if exactFor(nil, nil) != nil {
		t.Fatal("exactFor(nil, nil) must be nil")
	}
}

// Every hello and every shape of exact entry through one chain, against the
// fake CA that issued the wildcard: no order.
func TestWildcardFitNeverOrders(t *testing.T) {
	f := newFitFixture(t)
	accounts, orders := f.ca.counts()
	// The inner chain is where autocert issuance lives: only the tls-alpn-01
	// hello may reach it. Every other hello below is for a covered name,
	// the imported one included, and must be answered by this layer itself.
	get, inner := f.chain(func(n string, _ time.Time) *tls.Certificate {
		if n == "imp.go.example.com" {
			// Unusable (no leaf), so coveredCert passes over it.
			return &tls.Certificate{}
		}
		return nil
	})
	alpn := modernHello(fitHost)
	alpn.SupportedProtos = []string{acme.ALPNProto}
	run := func() {
		for _, tc := range []struct {
			hello *tls.ClientHelloInfo
			inner bool
		}{
			{fitDefaultHello(fitHost), false},
			{modernHello(fitHost), false},
			{rsaOnlyHello(fitHost), false},
			{alpn, true},
			{modernHello("imp.go.example.com"), false},
			{modernHello("X.Go.Example.com"), false},
			{modernHello("y.go.example.com"), false},
			{rsaOnlyHello("y.go.example.com"), false},
		} {
			before := inner.count()
			c, err := get(tc.hello)
			reached := inner.count() - before
			if tc.inner {
				if reached != 1 || !errors.Is(err, errInnerProbe) {
					t.Fatalf("%q (alpn %v): inner reached %d times (err %v), want once", tc.hello.ServerName, tc.hello.SupportedProtos, reached, err)
				}
				continue
			}
			if reached != 0 {
				t.Fatalf("%q: inner reached %d times, want 0", tc.hello.ServerName, reached)
			}
			if err != nil || c == nil {
				t.Fatalf("%q: got %v, %v; want a certificate from the wildcard layer", tc.hello.ServerName, c, err)
			}
		}
	}
	run()
	expired, _ := expiredLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, expired)
	run()
	live, _ := liveLeaf(t, f.ca, fitHost, fitP256)
	rsaBody, _ := liveLeaf(t, f.ca, fitHost, fitRSA)
	f.toDisk(t, fitHost, live)
	f.toDisk(t, fitHost+"+rsa", rsaBody)
	run()
	if a, o := f.ca.counts(); a != accounts || o != orders {
		t.Fatalf("CA counts went from %d/%d to %d/%d accounts/orders", accounts, orders, a, o)
	}
}

func TestWildcardFitStaleSnapshotLiveDisk(t *testing.T) {
	f := newFitFixture(t)
	stale, staleLeaf := expiredLeaf(t, f.ca, fitHost, fitP256)
	live, liveLeafCert := liveLeaf(t, f.ca, fitHost, fitP256)
	if staleLeaf.SerialNumber.Cmp(liveLeafCert.SerialNumber) == 0 {
		t.Fatal("serials collide")
	}
	f.toSnapshot(t, fitHost, stale)
	f.toDisk(t, fitHost, live)
	get, _ := f.chain(nil)
	c, err := get(modernHello(fitHost))
	wantLeaf(t, "modernHello, stale snapshot", c, err, liveLeafCert)
}

func TestWildcardFitFutureWildcard(t *testing.T) {
	f := newFitFixture(t)
	// A P-384 wildcard from the same CA, not valid for another hour.
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(99),
		Subject:      pkix.Name{CommonName: "*." + fitParent},
		DNSNames:     []string{"*." + fitParent},
		NotBefore:    time.Now().Add(time.Hour),
		NotAfter:     time.Now().Add(90 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca.root, &key.PublicKey, f.ca.rootKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	future := &tls.Certificate{Certificate: [][]byte{der, f.ca.root.Raw}, PrivateKey: key, Leaf: leaf}
	f.w.mu.Lock()
	f.w.certs[fitParent] = future
	f.w.mu.Unlock()
	if f.w.certFor(fitHost) != future {
		t.Fatal("certFor does not return the future wildcard; the test proves nothing")
	}
	body, exact := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, body)
	get, _ := f.chain(nil)
	c, err := get(fitDefaultHello(fitHost))
	wantLeaf(t, "default hello, future wildcard", c, err, exact)
}

func TestWildcardFitReadsLazily(t *testing.T) {
	f := newFitFixture(t)
	get, _ := f.chain(nil)

	// The fast path reads nothing.
	body, snapLeaf := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toDisk(t, fitHost, body)
	if c, err := get(fitDefaultHello(fitHost)); err != nil || c != f.wildcard() {
		t.Fatalf("default hello: %v", err)
	}
	if n := f.gets(); n != 0 {
		t.Fatalf("default hello made %d Gets, want 0", n)
	}

	// No snapshot entry: local <host> fits, one Get.
	c, err := get(modernHello(fitHost))
	wantLeaf(t, "modernHello, local fits", c, err, snapLeaf)
	if n := f.gets(); n != 1 {
		t.Fatalf("modernHello with local <host> fitting made %d Gets, want 1", n)
	}

	// Nothing fits: local <host> and local <host>+rsa, two Gets.
	f.resetGets()
	get2, _ := f.chain(nil)
	expired, _ := expiredLeaf(t, f.ca, fitHost, fitP256)
	f.toDisk(t, fitHost, expired)
	c, err = get2(modernHello(fitHost))
	wantWildcard(t, f, "modernHello, nothing fits", c, err)
	if n := f.gets(); n != 2 {
		t.Fatalf("modernHello with nothing fitting made %d Gets, want 2", n)
	}

	// The snapshot's <host> fits: no Get.
	f.resetGets()
	live, liveL := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, live)
	c, err = get2(modernHello(fitHost))
	wantLeaf(t, "modernHello, snapshot fits", c, err, liveL)
	if n := f.gets(); n != 0 {
		t.Fatalf("modernHello with the snapshot fitting made %d Gets, want 0", n)
	}
}

func TestWildcardFitSeesFreshWrite(t *testing.T) {
	t.Run("absent then written", func(t *testing.T) {
		f := newFitFixture(t)
		get, _ := f.chain(nil)
		c, err := get(modernHello(fitHost))
		wantWildcard(t, f, "before the write", c, err)
		body, leaf := liveLeaf(t, f.ca, fitHost, fitP256)
		f.toDisk(t, fitHost, body)
		c, err = get(modernHello(fitHost))
		wantLeaf(t, "after the write", c, err, leaf)
	})
	t.Run("expired then replaced", func(t *testing.T) {
		f := newFitFixture(t)
		expired, _ := expiredLeaf(t, f.ca, fitHost, fitP256)
		f.toDisk(t, fitHost, expired)
		get, _ := f.chain(nil)
		c, err := get(modernHello(fitHost))
		wantWildcard(t, f, "expired on disk", c, err)
		body, leaf := liveLeaf(t, f.ca, fitHost, fitP256)
		f.toDisk(t, fitHost, body)
		c, err = get(modernHello(fitHost))
		wantLeaf(t, "after the replacement", c, err, leaf)
	})
}

func TestWildcardFitRejectsMalformedName(t *testing.T) {
	f := newFitFixture(t)
	body, _ := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toSnapshot(t, fitHost, body)
	f.toDisk(t, fitHost, body)
	exact := exactFor(f.m, f.local)
	for _, name := range []string{
		"x_y.go.example.com",
		"x..go.example.com",
		"X.GO.EXAMPLE.COM",
		"x.go.example.com.",
		"",
		"localhost",
	} {
		// An entry under the malformed key itself, so that only the name
		// check stands between it and the handshake.
		if name != "" {
			f.toDisk(t, name, body)
		}
		f.resetGets()
		if c := exact(modernHello(name), name, time.Now()); c != nil {
			t.Fatalf("%q: got a certificate, want nil", name)
		}
		if n := f.gets(); n != 0 {
			t.Fatalf("%q: %d Gets, want 0", name, n)
		}
	}
}

// Astra branch R1 P2 #5: reserved cache names (ACME account keys, wildcard
// PEMs) are outside the exact-certificate namespace even where they pass as
// hostnames. exactFor reads neither source for them.
func TestWildcardFitRefusesReservedNames(t *testing.T) {
	f := newFitFixture(t)
	body, _ := liveLeaf(t, f.ca, fitHost, fitP256)
	for _, name := range []string{
		wildcardAccountKeyName,
		autocertAccountKeyName,
		wildcardPEMKey(fitParent),
		wildcardPEMKey("wildcard-x.pem"),
	} {
		if !accountKeyName(name) && !wildcardPEMName(name) {
			t.Fatalf("test bug: %q is not a reserved name", name)
		}
		// An entry under the reserved key itself, so that only the reserved
		// check stands between it and a read.
		f.toDisk(t, name, body)
		f.toDisk(t, name+"+rsa", body)
		f.resetGets()
		if c := exactFor(f.m, f.local)(modernHello(name), name, time.Now()); c != nil {
			t.Fatalf("%q: got a certificate, want nil", name)
		}
		if n := f.gets(); n != 0 {
			t.Fatalf("%q: %d Gets, want 0", name, n)
		}
	}
	// The premise: these pass the hostname check, so only the reserved
	// check keeps them out.
	for _, name := range []string{wildcardAccountKeyName, wildcardPEMKey(fitParent)} {
		if h, ok := domains.NormalizeAliasHost(name); !ok || h != name {
			t.Fatalf("premise: %q does not pass as a hostname (%q, %v)", name, h, ok)
		}
	}
}

func TestWildcardFitMixedCaseSNI(t *testing.T) {
	f := newFitFixture(t)
	body, leaf := liveLeaf(t, f.ca, fitHost, fitP256)
	f.toDisk(t, fitHost, body)
	get, _ := f.chain(nil)
	c, err := get(modernHello("X.Go.Example.COM"))
	wantLeaf(t, "mixed-case SNI", c, err, leaf)
}

func TestWildcardFitRSAFallback(t *testing.T) {
	for _, tc := range []struct {
		name     string
		snapshot bool
		gets     int
	}{
		{"rsa in snapshot", true, 1},
		{"rsa local only", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFitFixture(t)
			p256, _ := liveLeaf(t, f.ca, fitHost, fitP256)
			rsaBody, rsaLeaf := liveLeaf(t, f.ca, fitHost, fitRSA)
			f.toDisk(t, fitHost, p256)
			if tc.snapshot {
				f.toSnapshot(t, fitHost+"+rsa", rsaBody)
			} else {
				f.toDisk(t, fitHost+"+rsa", rsaBody)
			}
			get, inner := f.chain(nil)
			c, err := get(rsaOnlyHello(fitHost))
			wantLeaf(t, "rsaOnlyHello", c, err, rsaLeaf)
			if err := rsaOnlyHello(fitHost).SupportsCertificate(c); err != nil {
				t.Fatalf("served a certificate rsaOnlyHello refuses: %v", err)
			}
			if inner.count() != 0 {
				t.Fatal("inner reached")
			}
			if n := f.gets(); n != tc.gets {
				t.Fatalf("%d Gets, want %d", n, tc.gets)
			}
			if tc.snapshot && f.local.count(fitHost) != 1 {
				t.Fatalf("the one Get was not for local <host>")
			}
		})
	}
}

// Astra branch R2 P1, the one-place ruling: coveredCert is the only
// selection for a covered name. Over every hello and every state of the
// exact entries and the import, the wildcard layer, the import layer and
// the whole chain answer exactly as the ruled order does, the two layers
// agree whenever the import does not decide, and neither reaches inner.
func TestCoveredSelectOneAnswer(t *testing.T) {
	type entry struct {
		key      string
		kind     fitKey
		expired  bool
		snapshot bool // else disk only
	}
	exactStates := []struct {
		name    string
		entries []entry
	}{
		{"none", nil},
		{"snapshot P-256", []entry{{fitHost, fitP256, false, true}}},
		{"disk P-256", []entry{{fitHost, fitP256, false, false}}},
		{"expired snapshot, disk P-256", []entry{{fitHost, fitP256, true, true}, {fitHost, fitP256, false, false}}},
		{"disk expired P-256", []entry{{fitHost, fitP256, true, false}}},
		{"disk RSA", []entry{{fitHost + "+rsa", fitRSA, false, false}}},
		{"snapshot RSA, disk P-256", []entry{{fitHost + "+rsa", fitRSA, false, true}, {fitHost, fitP256, false, false}}},
	}
	importStates := []struct {
		name string
		key  func(t *testing.T) crypto.Signer // nil: no import
	}{
		{"no import", nil},
		{"P-384 import", func(t *testing.T) crypto.Signer {
			k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			return k
		}},
		{"RSA import", func(t *testing.T) crypto.Signer { return testImportRSAKey(t) }},
	}
	hellos := []struct {
		name  string
		hello func(string) *tls.ClientHelloInfo
	}{
		{"default", fitDefaultHello},
		{"modern", modernHello},
		{"rsaOnly", rsaOnlyHello},
	}
	same := func(a, b *tls.Certificate) bool {
		if a == nil || b == nil {
			return a == b
		}
		return bytes.Equal(a.Certificate[0], b.Certificate[0])
	}
	for _, es := range exactStates {
		for _, is := range importStates {
			t.Run(es.name+"/"+is.name, func(t *testing.T) {
				f := newFitFixture(t)
				// The ruled order's candidates, as the oracle sees them:
				// exactFor's order is snapshot <host>, disk <host>,
				// snapshot <host>+rsa, disk <host>+rsa.
				var snapE, diskE [2]*tls.Certificate
				for _, e := range es.entries {
					var body []byte
					if e.expired {
						body, _ = expiredLeaf(t, f.ca, fitHost, e.kind)
					} else {
						body, _ = liveLeaf(t, f.ca, fitHost, e.kind)
					}
					c, err := parseCertEntry(body)
					if err != nil {
						t.Fatal(err)
					}
					i := 0
					if e.kind == fitRSA {
						i = 1
					}
					if e.snapshot {
						f.toSnapshot(t, e.key, body)
						snapE[i] = c
					} else {
						f.toDisk(t, e.key, body)
						diskE[i] = c
					}
				}
				var imp *tls.Certificate
				if is.key != nil {
					ca := &e2eCA{root: f.ca.root, key: f.ca.rootKey, pool: f.ca.rootPool()}
					now := time.Now()
					body := importPEMKey(t, ca, importBinding(fitHost), fitHost, is.key(t), now.Add(-time.Hour), now.Add(60*24*time.Hour))
					putBucket(t, f.s, domains.ImportName(fitHost), body)
					refreshMirror(t, f.m)
					imp = f.m.snapshot().usableImport(fitHost, now)
					if imp == nil {
						t.Fatal("premise: the import is not usable")
					}
				}
				wild := f.wildcard()
				exact := exactFor(f.m, f.local)
				deployed := deployedOnly(fitHost)
				probe := &innerProbe{}
				wildLayer := wrapGetCertificateImports(f.w, probe.get, nil, exact)
				impLayer := f.m.wrapImported(probe.get, deployed, f.w.certFor, exact)
				chain := wrapGetCertificateImports(f.w, impLayer, f.m.importFor(deployed), exact)

				for _, hc := range hellos {
					now := time.Now()
					fits := func(c *tls.Certificate) bool {
						return usableAt(c, fitHost, now) && hc.hello(fitHost).SupportsCertificate(c) == nil
					}
					oracle := func(withImport bool) *tls.Certificate {
						for _, c := range []*tls.Certificate{wild, snapE[0], diskE[0], snapE[1], diskE[1]} {
							if fits(c) {
								return c
							}
						}
						if withImport && fits(imp) {
							return imp
						}
						return wild
					}
					want := oracle(imp != nil)
					if got := coveredCert(hc.hello(fitHost), fitHost, now, wild, exact, imp); !same(got, want) {
						t.Fatalf("%s: coveredCert served %v, the ruled order says %v", hc.name, leafSerial(got), leafSerial(want))
					}
					gotWild, err := wildLayer(hc.hello(fitHost))
					if err != nil || !same(gotWild, oracle(false)) {
						t.Fatalf("%s: wildcard layer served %v (%v), the ruled order says %v", hc.name, leafSerial(gotWild), err, leafSerial(oracle(false)))
					}
					if imp == nil {
						continue
					}
					gotImp, err := impLayer(hc.hello(fitHost))
					if err != nil || !same(gotImp, want) {
						t.Fatalf("%s: import layer served %v (%v), the ruled order says %v", hc.name, leafSerial(gotImp), err, leafSerial(want))
					}
					gotChain, err := chain(hc.hello(fitHost))
					if err != nil || !same(gotChain, want) {
						t.Fatalf("%s: whole chain served %v (%v), the ruled order says %v", hc.name, leafSerial(gotChain), err, leafSerial(want))
					}
					if !same(want, imp) && !same(gotWild, gotImp) {
						t.Fatalf("%s: the layers disagree where the import does not decide: wildcard %v, import %v", hc.name, leafSerial(gotWild), leafSerial(gotImp))
					}
				}
				if n := probe.count(); n != 0 {
					t.Fatalf("inner reached %d times for a covered name, want 0", n)
				}
			})
		}
	}
}
