package edge

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"testing"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// Key curves for the DNS-01 issuance paths (spec 2026-12-21-pq-cert-keys §1):
// wildcard certificate keys and freshly minted DNS-01 account keys are P-384;
// pre-issued exact-name keys, a stored P-256 account key and autocert's own
// account key all stay P-256.

// ecdsaCurveOf fails the test unless pub is an ECDSA key, and returns its curve.
func ecdsaCurveOf(t *testing.T, what string, pub any) elliptic.Curve {
	t.Helper()
	k, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("%s: public key is %T, want *ecdsa.PublicKey", what, pub)
	}
	return k.Curve
}

func TestDNS01WildcardKeyIsP384(t *testing.T) {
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
	c := w.certFor("x.go.example.com")
	if c == nil || c.Leaf == nil {
		t.Fatal("wildcard not serving after obtain")
	}
	if got := ecdsaCurveOf(t, "wildcard leaf", c.Leaf.PublicKey); got != elliptic.P384() {
		t.Fatalf("wildcard leaf on %s, want P-384", got.Params().Name)
	}
	inter := x509.NewCertPool()
	for _, der := range c.Certificate[1:] {
		ic, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		inter.AddCert(ic)
	}
	if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: "x.go.example.com", Roots: ca.rootPool(), Intermediates: inter}); err != nil {
		t.Fatalf("wildcard chain does not verify against the CA root: %v", err)
	}
}

func TestPreIssueKeyStaysP256(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	dns := newLiveDNS("example.com")
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup
	order := dns01OrderFunc(autocert.DirCache(t.TempDir()), ca.directoryURL(), dns, "", cnames(nil))
	cert, key, err := order(context.Background(), "shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ca.checkFaults(t)
	if got := ecdsaCurveOf(t, "pre-issued leaf", cert.Leaf.PublicKey); got != elliptic.P256() {
		t.Fatalf("pre-issued leaf on %s, want P-256", got.Params().Name)
	}
	if key.Curve != elliptic.P256() {
		t.Fatalf("pre-issued key on %s, want P-256", key.Curve.Params().Name)
	}
}

func TestDNS01AccountKeyFreshIsP384(t *testing.T) {
	cache := autocert.DirCache(t.TempDir())
	k1, err := dns01AccountKey(context.Background(), cache)
	if err != nil {
		t.Fatal(err)
	}
	if k1.Curve != elliptic.P384() {
		t.Fatalf("fresh DNS-01 account key on %s, want P-384", k1.Curve.Params().Name)
	}
	k2, err := dns01AccountKey(context.Background(), cache)
	if err != nil {
		t.Fatal(err)
	}
	if !k1.Equal(k2) {
		t.Fatal("second call minted a new account key instead of loading the stored one")
	}
}

func TestDNS01AccountKeyStoredP256Kept(t *testing.T) {
	e2eQuietLogs(t)
	noTXTWait(t)
	ctx := context.Background()
	cache := autocert.DirCache(t.TempDir())
	stored, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(stored)
	if err != nil {
		t.Fatal(err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := cache.Put(ctx, wildcardAccountKeyName, raw); err != nil {
		t.Fatal(err)
	}

	got, err := dns01AccountKey(ctx, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(stored) {
		t.Fatal("a stored P-256 account key was not the key returned")
	}

	dns := newLiveDNS("example.com")
	ca := newFakeACME(t)
	ca.dns01TXT = dns.lookup
	w := newWildcardManager([]string{"go.example.com"}, "", func() []string { return nil }, nil, "", cache, dns)
	w.directory = ca.directoryURL()
	w.refresh()
	if err := w.obtain(ctx, "go.example.com"); err != nil {
		t.Fatalf("obtain under a stored P-256 account: %v", err)
	}
	ca.checkFaults(t)
	if accounts, _ := ca.counts(); accounts != 1 {
		t.Fatalf("CA saw %d account registrations, want 1", accounts)
	}
	after, err := cache.Get(ctx, wildcardAccountKeyName)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, raw) {
		t.Fatal("the stored account key was rewritten")
	}
}

func TestAutocertAccountKeyStaysP256(t *testing.T) {
	e2eQuietLogs(t)
	const host = "shop.example.com"
	ca := newFakeACME(t)
	cache := autocert.DirCache(t.TempDir())
	mgr := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      cache,
		HostPolicy: autocert.HostWhitelist(host),
		Client:     &acme.Client{DirectoryURL: ca.directoryURL()},
	}
	// HTTPHandler arms autocert's http-01 path; built before any order.
	srv := httptest.NewServer(mgr.HTTPHandler(nil))
	t.Cleanup(srv.Close)
	ca.validateAgainst(srv.URL)

	if _, err := mgr.GetCertificate(modernHello(host)); err != nil {
		t.Fatalf("per-host issuance: %v", err)
	}
	ca.checkFaults(t)

	raw, err := cache.Get(context.Background(), "acme_account+key")
	if err != nil {
		t.Fatalf("autocert account key not cached: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("autocert account key: not PEM")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if key.Curve != elliptic.P256() {
		t.Fatalf("autocert account key on %s, want P-256", key.Curve.Params().Name)
	}
}

func TestDNS01FakeCAAcceptsBothCurves(t *testing.T) {
	for _, tc := range []struct {
		crv   string
		curve elliptic.Curve
	}{{"P-256", elliptic.P256()}, {"P-384", elliptic.P384()}} {
		t.Run(tc.crv, func(t *testing.T) {
			key, err := ecdsa.GenerateKey(tc.curve, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			point, err := key.PublicKey.Bytes() // 0x04 || X || Y, fixed width
			if err != nil {
				t.Fatal(err)
			}
			n := (len(point) - 1) / 2
			raw, err := json.Marshal(map[string]string{
				"crv": tc.crv,
				"kty": "EC",
				"x":   base64.RawURLEncoding.EncodeToString(point[1 : 1+n]),
				"y":   base64.RawURLEncoding.EncodeToString(point[1+n:]),
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := jwkThumbprintFromJSON(raw)
			if err != nil {
				t.Fatalf("fake CA refused a %s JWK: %v", tc.crv, err)
			}
			want, err := acme.JWKThumbprint(&key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("thumbprint %q, want %q", got, want)
			}
		})
	}
}
