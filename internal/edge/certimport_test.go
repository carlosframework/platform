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
	"log"
	"math/big"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// Imported certificates (#1429), the edge's half: the mirror, the handshake
// layer, the issuer's HostPolicy and the issuer's reconcile.

const (
	importHost    = "billing.import.test"
	importAccount = "acct"
	importApp     = "app"
	importCreated = "2026-11-25T09:00:00Z"
)

func importBinding(host string) domains.ImportBinding {
	return domains.ImportBinding{Host: host, Account: importAccount, App: importApp, ClaimCreated: importCreated}
}

var (
	importRSAOnce sync.Once
	importRSAKey  *rsa.PrivateKey
)

// testImportRSAKey is one 2048-bit key for every RSA import in the package's
// tests: generating one per test costs more than the test.
func testImportRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	importRSAOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		importRSAKey = k
	})
	return importRSAKey
}

// importPEM is an import entry exactly as the console writes it: binding,
// PKCS#8 key, then the leaf, issued by ca for host and valid in
// [notBefore, notAfter].
func importPEM(t *testing.T, ca *e2eCA, b domains.ImportBinding, host string, rsaKey bool, notBefore, notAfter time.Time) []byte {
	t.Helper()
	var priv crypto.Signer
	if rsaKey {
		priv = testImportRSAKey(t)
	} else {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		priv = k
	}
	return importPEMKey(t, ca, b, host, priv, notBefore, notAfter)
}

// importPEMKey is importPEM with the certificate key given.
func importPEMKey(t *testing.T, ca *e2eCA, b domains.ImportBinding, host string, priv crypto.Signer, notBefore, notAfter time.Time) []byte {
	t.Helper()
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 96))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.root, priv.Public(), ca.key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return domains.EncodeImport(b, pkcs8, [][]byte{der})
}

// goodImport is a current import for host bound to the test claim.
func goodImport(t *testing.T, ca *e2eCA, host string, rsaKey bool) []byte {
	t.Helper()
	return importPEM(t, ca, importBinding(host), host, rsaKey, time.Now().Add(-time.Hour), time.Now().Add(60*24*time.Hour))
}

func leafOfImport(t *testing.T, body []byte) *x509.Certificate {
	t.Helper()
	_, c, err := domains.ParseImport(body)
	if err != nil {
		t.Fatal(err)
	}
	return c.Leaf
}

// modernHello is a TLS 1.3 client that takes ECDSA and RSA (PSS) alike.
func modernHello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:        host,
		SupportedVersions: []uint16{tls.VersionTLS13, tls.VersionTLS12},
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256, tls.PKCS1WithSHA256},
		SupportedCurves:   []tls.CurveID{tls.X25519, tls.CurveP256},
		CipherSuites: []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
	}
}

// rsaOnlyHello is a TLS 1.2 client with RSA cipher suites only: it cannot use
// an ECDSA certificate.
func rsaOnlyHello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:        host,
		SupportedVersions: []uint16{tls.VersionTLS12},
		SignatureSchemes:  []tls.SignatureScheme{tls.PKCS1WithSHA256, tls.PSSWithSHA256},
		SupportedCurves:   []tls.CurveID{tls.CurveP256},
		CipherSuites:      []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
	}
}

var errInnerProbe = errors.New("inner chain")

// innerProbe stands in for the chain below the import layer and counts the
// hellos that reach it.
type innerProbe struct {
	mu    sync.Mutex
	calls int
}

func (p *innerProbe) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return nil, errInnerProbe
}

func (p *innerProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func refreshMirror(t *testing.T, m *certMirror) {
	t.Helper()
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func deployedOnly(hosts ...string) func(string) bool {
	return func(h string) bool {
		for _, x := range hosts {
			if x == h {
				return true
			}
		}
		return false
	}
}

// ---- the mirror -------------------------------------------------------------

// An import is parsed with its binding into its own map, never into certs,
// so no ordinary layer (the mirror's certificate, the local last resort,
// autocert) can serve it.
func TestImportMirrorParsesIntoItsOwnMap(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	body := goodImport(t, ca, importHost, false)
	putBucket(t, s, domains.ImportName(importHost), body)
	local := autocert.DirCache(t.TempDir())
	m := newCertMirror(s, local)
	refreshMirror(t, m)

	snap := m.snapshot()
	ie, ok := snap.imports[domains.ImportName(importHost)]
	if !ok || ie.cert == nil || ie.binding != importBinding(importHost) {
		t.Fatalf("import entry = %+v, %v; want parsed with its binding", ie, ok)
	}
	if ie.etag == "" {
		t.Fatal("the import's ETag must be kept for the reconcile's conditional delete")
	}
	for name := range snap.certs {
		if strings.HasSuffix(name, domains.ImportSuffix) {
			t.Fatalf("certs holds %q; imports must never be in the ordinary map", name)
		}
	}
	if c := m.certificate(importHost, false); c != nil {
		t.Fatal("the mirror's ordinary lookup served an import")
	}
	if c := m.localCertificate(context.Background(), importHost, true); c != nil {
		t.Fatal("the local last resort served an import")
	}
	got, err := os.ReadFile(filepath.Join(string(local), domains.ImportName(importHost)))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("local copy = %v; want the bucket's bytes", err)
	}
	fi, err := os.Stat(filepath.Join(string(local), domains.ImportName(importHost)))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("local copy mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

// The ordinary parse path never reports an import as a broken certificate; a
// broken import is reported once, by name, with no bytes.
func TestImportMirrorParseLogs(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, false))
	broken := hostCertPEM(t, "broken.import.test", time.Now().Add(24*time.Hour)) // no binding block
	putBucket(t, s, domains.ImportName("broken.import.test"), broken)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	out := buf.String()
	if strings.Contains(out, "does not parse as a certificate") {
		t.Fatalf("an import went through the ordinary parse:\n%s", out)
	}
	if !strings.Contains(out, `"broken.import.test+import" does not parse`) {
		t.Fatalf("a broken import must be reported by name:\n%s", out)
	}
	if strings.Contains(out, "BEGIN") {
		t.Fatalf("a log line carries PEM bytes:\n%s", out)
	}
	if ie, ok := m.snapshot().imports[domains.ImportName("broken.import.test")]; !ok || ie.cert != nil {
		t.Fatalf("broken import = %+v, %v; want kept with no certificate, for the reconcile", ie, ok)
	}
}

// The disk copy follows the bucket by identity: a re-import with the same or
// an EARLIER expiry still replaces it.
func TestImportMirrorReplacesTheDiskCopyByIdentity(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	local := autocert.DirCache(t.TempDir())
	m := newCertMirror(s, local)
	name := domains.ImportName(importHost)
	notAfter := time.Now().Add(60 * 24 * time.Hour)
	first := importPEM(t, ca, importBinding(importHost), importHost, false, time.Now().Add(-time.Hour), notAfter)
	putBucket(t, s, name, first)
	refreshMirror(t, m)
	for _, tc := range []struct {
		label    string
		notAfter time.Time
	}{
		{"equal expiry", notAfter},
		{"earlier expiry", notAfter.Add(-20 * 24 * time.Hour)},
	} {
		next := importPEM(t, ca, importBinding(importHost), importHost, false, time.Now().Add(-time.Hour), tc.notAfter)
		putBucket(t, s, name, next)
		refreshMirror(t, m)
		got, err := os.ReadFile(filepath.Join(string(local), name))
		if err != nil || !bytes.Equal(got, next) {
			t.Fatalf("%s: the disk copy was not replaced (%v)", tc.label, err)
		}
	}
}

// failGetStore fails Get for one key: listed, unreadable.
type failGetStore struct {
	release.Store
	key string
}

func (f failGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errors.New("bucket blip")
	}
	return f.Store.Get(ctx, key)
}

// A disk copy whose key the listing no longer returns is deleted, by the full
// rebuild and by the changed-only read; a failed listing and a listed key
// whose Get failed delete nothing.
func TestImportMirrorDeletesUnlistedDiskCopies(t *testing.T) {
	ca := newE2ECA(t)
	name := domains.ImportName(importHost)
	body := goodImport(t, ca, importHost, false)
	setup := func(t *testing.T) (*release.DirStore, autocert.DirCache) {
		s := release.NewDirStore(t.TempDir())
		putBucket(t, s, name, body)
		putBucket(t, s, "keep.import.test", hostCertPEM(t, "keep.import.test", time.Now().Add(80*24*time.Hour)))
		local := autocert.DirCache(t.TempDir())
		// A stray import the bucket never held, and an unrelated local entry.
		if err := local.Put(context.Background(), "stray.import.test+import", body); err != nil {
			t.Fatal(err)
		}
		if err := local.Put(context.Background(), "own.import.test", []byte("ordinary")); err != nil {
			t.Fatal(err)
		}
		return s, local
	}
	exists := func(local autocert.DirCache, n string) bool {
		_, err := os.Lstat(filepath.Join(string(local), n))
		return err == nil
	}

	t.Run("full rebuild", func(t *testing.T) {
		s, local := setup(t)
		m := newCertMirror(s, local)
		refreshMirror(t, m)
		if exists(local, "stray.import.test+import") {
			t.Fatal("an import the listing never returned is still on disk")
		}
		if !exists(local, name) || !exists(local, "own.import.test") {
			t.Fatal("the listed import or an ordinary entry was removed")
		}
		if err := s.Delete(context.Background(), certKey(name)); err != nil {
			t.Fatal(err)
		}
		refreshMirror(t, m)
		if exists(local, name) {
			t.Fatal("a withdrawn import is still on disk after a full rebuild")
		}
	})

	t.Run("changed-only read", func(t *testing.T) {
		s, local := setup(t)
		m := newCertMirror(s, local)
		refreshMirror(t, m)
		if err := s.Delete(context.Background(), certKey(name)); err != nil {
			t.Fatal(err)
		}
		m.refreshMu.Lock()
		err := m.refreshChanged(context.Background(), 1)
		m.refreshMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if exists(local, name) {
			t.Fatal("a withdrawn import is still on disk after a changed-only read")
		}
		if m.holdsUsableImport(importHost, time.Now()) {
			t.Fatal("a withdrawn import is still in the snapshot")
		}
	})

	t.Run("failed listing", func(t *testing.T) {
		s, local := setup(t)
		fs := &listFailingStore{Store: s}
		m := newCertMirror(fs, local)
		refreshMirror(t, m)
		if err := local.Put(context.Background(), "stray.import.test+import", body); err != nil {
			t.Fatal(err)
		}
		fs.setFail(true)
		if err := m.Refresh(context.Background()); err == nil {
			t.Fatal("a failed listing must fail the refresh")
		}
		if !exists(local, "stray.import.test+import") || !exists(local, name) {
			t.Fatal("a failed listing deleted a disk copy")
		}
	})

	t.Run("listed but unreadable", func(t *testing.T) {
		s, local := setup(t)
		if err := local.Put(context.Background(), name, body); err != nil {
			t.Fatal(err)
		}
		// A fresh mirror (a box that just booted): no previous copy to carry.
		m := newCertMirror(failGetStore{Store: s, key: certKey(name)}, local)
		refreshMirror(t, m)
		if !exists(local, name) {
			t.Fatal("a listed import whose Get failed was deleted from disk")
		}
		if exists(local, "stray.import.test+import") {
			t.Fatal("the same pass must still remove an unlisted import")
		}
	})
}

// The backfill never republishes an import, whatever the box's disk holds.
func TestImportNeverBackfilled(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	local := autocert.DirCache(t.TempDir())
	if err := local.Put(context.Background(), domains.ImportName(importHost), goodImport(t, ca, importHost, false)); err != nil {
		t.Fatal(err)
	}
	m := newCertMirror(s, local)
	m.mayBackfill = func() bool { return true }
	m.issuing = func() bool { return true }
	m.allowed = func(string) bool { return true }
	m.backfill(context.Background())
	if _, err := certStoreGet(t, s, certKey(domains.ImportName(importHost))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an import was backfilled into the bucket (%v)", err)
	}
}

// ---- the handshake layer ----------------------------------------------------

func importLayer(t *testing.T, s release.Store, deployed func(string) bool) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), *innerProbe, *certMirror) {
	t.Helper()
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	p := &innerProbe{}
	return m.wrapImported(p.get, deployed, nil, nil), p, m
}

// A usable import is served to a hello no CARLOS certificate suits, for a
// deployment host; a tls-alpn-01 hello always reaches the inner chain.
func TestImportServedAndALPNPassesThrough(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	body := goodImport(t, ca, importHost, false)
	putBucket(t, s, domains.ImportName(importHost), body)
	get, probe, _ := importLayer(t, s, deployedOnly(importHost))

	c, err := get(modernHello(importHost))
	if err != nil || c == nil || !c.Leaf.Equal(leafOfImport(t, body)) {
		t.Fatalf("modern hello: %v, %v; want the import", c != nil, err)
	}
	// Normalized like every other layer.
	if c, err := get(modernHello("BILLING.Import.TEST")); err != nil || c == nil {
		t.Fatalf("an upper-case SNI was not served the import: %v", err)
	}
	if n := probe.count(); n != 0 {
		t.Fatalf("the inner chain was consulted %d time(s)", n)
	}
	alpn := modernHello(importHost)
	alpn.SupportedProtos = []string{"acme-tls/1"}
	if _, err := get(alpn); !errors.Is(err, errInnerProbe) {
		t.Fatalf("an acme-tls/1 hello = %v; want it passed to the inner chain", err)
	}
}

// carlosRSAPEM is a CARLOS +rsa entry for host in autocert's format, issued by ca.
func carlosRSAPEM(t *testing.T, ca *e2eCA, host string) []byte {
	t.Helper()
	key := testImportRSAKey(t)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(80 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.root, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_ = pem.Encode(&buf, &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	return buf.Bytes()
}

// realLayer is the import layer over the real chain below it on a gated
// non-issuer: the mirror over an offline autocert.
func realLayer(t *testing.T, s release.Store) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	t.Helper()
	m := newCertMirror(s, nil)
	inner, _ := gatedChain(t, m, autocert.DirCache(t.TempDir()), importHost)
	refreshMirror(t, m)
	return m.wrapImported(inner, deployedOnly(importHost), nil, nil)
}

func entryLeaf(t *testing.T, body []byte) *x509.Certificate {
	t.Helper()
	c, err := parseCertEntry(body)
	if err != nil {
		t.Fatal(err)
	}
	return c.Leaf
}

// CARLOS's own certificate wins for every hello it suits; an RSA import still
// serves the RSA-only hello an ECDSA CARLOS certificate cannot.
func TestImportCarlosWinsWhenCompatible(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	rsaImport := goodImport(t, ca, importHost, true)
	carlos := hostCertPEM(t, importHost, time.Now().Add(80*24*time.Hour)) // ECDSA
	putBucket(t, s, domains.ImportName(importHost), rsaImport)
	putBucket(t, s, importHost, carlos)
	get := realLayer(t, s)

	if c, err := get(modernHello(importHost)); err != nil || !c.Leaf.Equal(entryLeaf(t, carlos)) {
		t.Fatalf("an ECDSA-capable hello: %v; want the CARLOS certificate", err)
	}
	c, err := get(rsaOnlyHello(importHost))
	if err != nil || c == nil || !c.Leaf.Equal(leafOfImport(t, rsaImport)) {
		t.Fatalf("an RSA-only hello: %v; want the RSA import", err)
	}
}

// A CARLOS +rsa entry the hello supports wins over an RSA import too.
func TestImportCarlosRSAEntryWins(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, true))
	carlosRSA := carlosRSAPEM(t, ca, importHost)
	putBucket(t, s, importHost+"+rsa", carlosRSA)
	get := realLayer(t, s)
	if c, err := get(rsaOnlyHello(importHost)); err != nil || !c.Leaf.Equal(entryLeaf(t, carlosRSA)) {
		t.Fatalf("an RSA-only hello with a CARLOS +rsa entry: %v; want the CARLOS entry", err)
	}
}

// Not served: expired, not yet valid, bound to another host, an ECDSA import
// to an RSA-only hello, or a name that is not a deployment host.
func TestImportNotServedWhenUnusable(t *testing.T) {
	ca := newE2ECA(t)
	now := time.Now()
	for _, tc := range []struct {
		label    string
		body     []byte
		hello    *tls.ClientHelloInfo
		deployed func(string) bool
	}{
		{"expired", importPEM(t, ca, importBinding(importHost), importHost, false, now.Add(-48*time.Hour), now.Add(-time.Hour)), modernHello(importHost), deployedOnly(importHost)},
		{"not yet valid", importPEM(t, ca, importBinding(importHost), importHost, false, now.Add(time.Hour), now.Add(48*time.Hour)), modernHello(importHost), deployedOnly(importHost)},
		{"binding names another host", importPEM(t, ca, importBinding("other.import.test"), importHost, false, now.Add(-time.Hour), now.Add(48*time.Hour)), modernHello(importHost), deployedOnly(importHost)},
		{"hello cannot use it", goodImport(t, ca, importHost, false), rsaOnlyHello(importHost), deployedOnly(importHost)},
		{"not a deployment host", goodImport(t, ca, importHost, false), modernHello(importHost), deployedOnly("elsewhere.test")},
		{"no deployment predicate", goodImport(t, ca, importHost, false), modernHello(importHost), nil},
	} {
		t.Run(tc.label, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			putBucket(t, s, domains.ImportName(importHost), tc.body)
			get, _, _ := importLayer(t, s, tc.deployed)
			if _, err := get(tc.hello); !errors.Is(err, errInnerProbe) {
				t.Fatalf("got %v; want the inner chain", err)
			}
		})
	}
}

// The chain the warm calls (perHostCert: the mirror over autocert, below the
// import layer) never serves an import, cached on disk or mirrored.
func TestImportWarmPathNeverSeesIt(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, false))
	local := autocert.DirCache(t.TempDir())
	m := newCertMirror(s, local)
	perHost, _ := gatedChain(t, m, local, importHost)
	refreshMirror(t, m)
	if c, err := perHost(modernHello(importHost)); err == nil || c != nil {
		t.Fatalf("the per-host chain served %v; it must never see an import", c != nil)
	}
}

// ---- the issuer's HostPolicy ------------------------------------------------

const importPrimary = "app.acct.apps.test"

func ownFile(pointing bool) string {
	mark := "false"
	if pointing {
		mark = "true"
	}
	return `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"` + importPrimary + `":{"role":"home","platform":true},` +
		`"` + importHost + `":{"role":"home","alias":true,"target_host":"` + importPrimary + `","dns_pointing":` + mark + `}}}`
}

// importIssuer is the issuer as the imported name's home box: its route table
// holds the alias, it holds the gate, its home map reads its own file.
func importIssuer(t *testing.T, s release.Store) (*Edge, *homeMap) {
	t.Helper()
	e := testIssuerEdge(importPrimary, importHost)
	e.staticStore = s
	e.issuer = func() (context.Context, bool) { return context.Background(), true }
	homes := newHomeMap(s, "annie")
	refreshHomeMap(t, homes)
	e.homes.Store(homes)
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	e.certs.Store(m)
	return e, homes
}

// The issuer as home box refuses to order an imported name before any box
// publishes it pointing: for an incompatible hello that falls past the
// import layer, and with an ordinary cached entry autocert would otherwise
// load (arming a renewal timer). Published pointing, it is allowed.
func TestHostPolicyRefusesAnImportedNameBeforePointing(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putJSON(t, s, "control/edges/annie.json", ownFile(false))
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, false))
	e, homes := importIssuer(t, s)
	if !e.Allowed(importHost) {
		t.Fatal("test bug: the issuer must be the name's home")
	}
	pol := e.issuerHostPolicy()
	if err := pol(context.Background(), importHost); !errors.Is(err, errImportNotPointing) {
		t.Fatalf("HostPolicy = %v; want the not-pointing refusal", err)
	}
	if err := pol(context.Background(), importPrimary); err != nil {
		t.Fatalf("a name with no import is unaffected: %v", err)
	}

	cache := newCountingCache(t)
	if err := cache.Put(context.Background(), importHost, hostCertPEM(t, importHost, time.Now().Add(20*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	fake := newFakeACME(t)
	mgr := offlineManager(t, cache, pol)
	mgr.Client.DirectoryURL = fake.directoryURL()
	for _, h := range []*tls.ClientHelloInfo{rsaOnlyHello(importHost), modernHello(importHost)} {
		if _, err := mgr.GetCertificate(h); err == nil {
			t.Fatal("autocert answered an imported name before it points")
		}
	}
	if n := cache.count(importHost) + cache.count(importHost+"+rsa"); n != 0 {
		t.Fatalf("autocert read its cache %d time(s); the refusal must come first", n)
	}
	if accounts, orders := fake.counts(); accounts+orders != 0 {
		t.Fatalf("the CA saw %d accounts, %d orders", accounts, orders)
	}

	putJSON(t, s, "control/edges/annie.json", ownFile(true))
	refreshHomeMap(t, homes)
	if err := pol(context.Background(), importHost); err != nil {
		t.Fatalf("published pointing by this box, HostPolicy = %v; want allowed", err)
	}
}

// Another box publishing the name pointing lifts the refusal as well, and an
// expired import is no reason to refuse.
func TestHostPolicyImportOtherBoxPointingAndExpired(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putJSON(t, s, "control/edges/annie.json", ownFile(false))
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"`+importHost+`":{"role":"home","alias":true,"target_host":"x.acct.apps.test","dns_pointing":true}}}`)
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, false))
	e, _ := importIssuer(t, s)
	if err := e.issuerHostPolicy()(context.Background(), importHost); err != nil {
		t.Fatalf("published pointing by another box, HostPolicy = %v", err)
	}

	s2 := release.NewDirStore(t.TempDir())
	putJSON(t, s2, "control/edges/annie.json", ownFile(false))
	now := time.Now()
	putBucket(t, s2, domains.ImportName(importHost), importPEM(t, ca, importBinding(importHost), importHost, false, now.Add(-48*time.Hour), now.Add(-time.Hour)))
	e2, _ := importIssuer(t, s2)
	if err := e2.issuerHostPolicy()(context.Background(), importHost); err != nil {
		t.Fatalf("with only an expired import, HostPolicy = %v; want today's behaviour", err)
	}
}

// ---- the issuer's reconcile -------------------------------------------------

func putClaim(t *testing.T, s release.Store, host, account, app, created string, pending bool) {
	t.Helper()
	p := ""
	if pending {
		p = `,"pending":true`
	}
	putJSON(t, s, domains.ClaimKey(host), `{"schema":1,"host":"`+host+`","account":"`+account+`","app":"`+app+`","created_at":"`+created+`"`+p+`}`)
}

func reconcilerFor(s release.Store, m *certMirror, issuing bool) *importReconciler {
	e := &Edge{staticStore: s}
	e.issuer = func() (context.Context, bool) { return context.Background(), issuing }
	return e.newImportReconciler(m)
}

func importPresent(t *testing.T, s release.Store, host string) bool {
	t.Helper()
	_, err := certStoreGet(t, s, certKey(domains.ImportName(host)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestImportReconcileDeletesStaleBindings(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	cases := map[string]bool{ // host -> kept
		"keep.import.test":      true,
		"gone.import.test":      false,
		"otheracct.import.test": false,
		"otherapp.import.test":  false,
		"reacq.import.test":     false,
		"pending.import.test":   false,
		"nobinding.import.test": false,
	}
	putClaim(t, s, "keep.import.test", importAccount, importApp, importCreated, false)
	putClaim(t, s, "otheracct.import.test", "zzz", importApp, importCreated, false)
	putClaim(t, s, "otherapp.import.test", importAccount, "other", importCreated, false)
	putClaim(t, s, "reacq.import.test", importAccount, importApp, "2026-11-25T11:00:00Z", false)
	putClaim(t, s, "pending.import.test", importAccount, importApp, importCreated, true)
	putClaim(t, s, "nobinding.import.test", importAccount, importApp, importCreated, false)
	for host := range cases {
		body := goodImport(t, ca, host, false)
		if host == "nobinding.import.test" {
			body = hostCertPEM(t, host, time.Now().Add(24*time.Hour))
		}
		putBucket(t, s, domains.ImportName(host), body)
	}
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	r := reconcilerFor(s, m, true)
	r.pass(context.Background()) // six stale: five this pass (the cap)
	refreshMirror(t, m)
	r.pass(context.Background()) // and the sixth
	r.pass(context.Background()) // nothing left: no second log line for any
	for host, kept := range cases {
		if got := importPresent(t, s, host); got != kept {
			t.Errorf("%s: present %v, want %v", host, got, kept)
		}
	}
	if n := strings.Count(buf.String(), "removed the imported certificate"); n != 6 {
		t.Errorf("logged %d removals, want 6:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), "BEGIN") {
		t.Error("a log line carries PEM bytes")
	}
}

// Nothing is deleted by a non-issuer, on a failed claims listing, for a claim
// that was listed but could not be read, or when the store cannot delete
// conditionally.
func TestImportReconcileDeletesNothingWhenItCannotDecide(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	setup := func(t *testing.T) (*release.DirStore, *certMirror) {
		s := release.NewDirStore(t.TempDir())
		putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, false)) // no claim at all
		m := newCertMirror(s, nil)
		refreshMirror(t, m)
		return s, m
	}
	t.Run("non-issuer", func(t *testing.T) {
		s, m := setup(t)
		reconcilerFor(s, m, false).pass(context.Background())
		if !importPresent(t, s, importHost) {
			t.Fatal("a non-issuer deleted an import")
		}
	})
	t.Run("ungated hand-run edge", func(t *testing.T) {
		s, m := setup(t)
		e := &Edge{staticStore: s}
		e.newImportReconciler(m).pass(context.Background())
		if !importPresent(t, s, importHost) {
			t.Fatal("an edge with no issuer gate deleted an import")
		}
	})
	t.Run("claims listing failed", func(t *testing.T) {
		s, m := setup(t)
		r := reconcilerFor(s, m, true)
		r.claims = func(context.Context) ([]domains.Claim, []domains.UnreadClaim, error) {
			return nil, nil, errors.New("bucket down")
		}
		r.pass(context.Background())
		if !importPresent(t, s, importHost) {
			t.Fatal("a failed claims listing was read as no claims")
		}
	})
	t.Run("claim unreadable", func(t *testing.T) {
		// The claim exists, held by another account, but every read of its
		// body fails: in the cached listing (unread, so a candidate) and in
		// ReconcileImport's fresh read (so the entry stays).
		s, _ := setup(t)
		putClaim(t, s, importHost, "zzz", importApp, importCreated, false)
		fs := &claimGetFailStore{DirStore: s, key: domains.ClaimKey(importHost)}
		m := newCertMirror(fs, nil)
		refreshMirror(t, m)
		reconcilerFor(fs, m, true).pass(context.Background())
		if !importPresent(t, s, importHost) {
			t.Fatal("an unreadable claim was read as gone")
		}
		if fs.claimReads() < 2 {
			t.Fatalf("claim reads = %d; want the listing's and ReconcileImport's", fs.claimReads())
		}
	})
	t.Run("store without conditional delete", func(t *testing.T) {
		s, m := setup(t)
		r := reconcilerFor(plainStore{s}, m, true)
		r.pass(context.Background())
		if !importPresent(t, s, importHost) {
			t.Fatal("a store without DeleteIfMatch deleted an import")
		}
	})
	t.Run("replaced since the mirror read it", func(t *testing.T) {
		// The mirror holds an import bound to an earlier acquisition; the
		// claim has been acquired again and a new import bound to it written
		// since. The cached view suggests stale; the fresh read keeps it.
		s, m := setup(t)
		const again = "2026-11-25T11:00:00Z"
		putClaim(t, s, importHost, importAccount, importApp, again, false)
		b := importBinding(importHost)
		b.ClaimCreated = again
		fresh := importPEM(t, ca, b, importHost, false, time.Now().Add(-time.Hour), time.Now().Add(60*24*time.Hour))
		putBucket(t, s, domains.ImportName(importHost), fresh)
		reconcilerFor(s, m, true).pass(context.Background())
		got, err := certStoreGet(t, s, certKey(domains.ImportName(importHost)))
		if err != nil || !bytes.Equal(got, fresh) {
			t.Fatalf("an import bound to the current claim was deleted on the mirror's stale view (%v)", err)
		}
	})
}

// claimGetFailStore fails every Get of one claim key and counts them. It
// embeds the DirStore so the listing (ModLister) and the conditional delete
// stay available.
type claimGetFailStore struct {
	*release.DirStore
	key   string
	mu    sync.Mutex
	reads int
}

func (c *claimGetFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == c.key {
		c.mu.Lock()
		c.reads++
		c.mu.Unlock()
		return nil, "", errors.New("bucket blip")
	}
	return c.DirStore.Get(ctx, key)
}

func (c *claimGetFailStore) claimReads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// importGetCounter counts Gets of import entries: what a ReconcileImport
// call costs beyond the pass's listing.
type importGetCounter struct {
	*release.DirStore
	mu   sync.Mutex
	gets int
}

func (c *importGetCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, domains.ImportSuffix) {
		c.mu.Lock()
		c.gets++
		c.mu.Unlock()
	}
	return c.DirStore.Get(ctx, key)
}

func (c *importGetCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets
}

// The cached view is a prefilter: an import that matches its claim costs no
// ReconcileImport call, pass after pass; a stale one does, and is deleted.
func TestImportReconcilePrefilterSpendsNoReadsOnCurrentImports(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	ds := release.NewDirStore(t.TempDir())
	putClaim(t, ds, importHost, importAccount, importApp, importCreated, false)
	putBucket(t, ds, domains.ImportName(importHost), goodImport(t, ca, importHost, false))
	s := &importGetCounter{DirStore: ds}
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	r := reconcilerFor(s, m, true)
	before := s.count()
	for range 3 {
		r.pass(context.Background())
	}
	if n := s.count() - before; n != 0 {
		t.Fatalf("%d import reads over three passes for a current import; want none", n)
	}
	if !importPresent(t, ds, importHost) {
		t.Fatal("a current import was deleted")
	}
	putClaim(t, ds, importHost, "zzz", importApp, importCreated, false)
	r.pass(context.Background())
	if importPresent(t, ds, importHost) {
		t.Fatal("an import whose claim moved to another account survived")
	}
	if n := s.count() - before; n != 1 {
		t.Fatalf("%d import reads; want the one ReconcileImport made", n)
	}
}

// plainStore hides every optional interface of the store it wraps.
type plainStore struct{ release.Store }

func TestImportReconcileDeletesAtMostFivePerPass(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	var hosts []string
	for _, l := range "abcdefg" {
		h := string(l) + ".import.test"
		hosts = append(hosts, h)
		putBucket(t, s, domains.ImportName(h), goodImport(t, ca, h, false))
	}
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	r := reconcilerFor(s, m, true)
	r.pass(context.Background())
	left := 0
	for _, h := range hosts {
		if importPresent(t, s, h) {
			left++
		}
	}
	if left != 2 {
		t.Fatalf("%d imports left after one pass, want 2", left)
	}
	refreshMirror(t, m)
	r.pass(context.Background())
	for _, h := range hosts {
		if importPresent(t, s, h) {
			t.Fatalf("%s still present after the second pass", h)
		}
	}
}

// Astra spec R2 P1-4, through the whole chain on a non-issuer. A TLS
// 1.3-only ECDSA client offers no TLS 1.2 ECDSA suite, so the mirror's
// helloSupportsECDSA reads it as wanting RSA and the inner chain returns the
// +rsa entry the client cannot use. For an imported name the inner chain is
// not consulted: the client gets a certificate it supports, CARLOS's ECDSA
// one first.
func TestImportTLS13OnlyECDSAClientGetsASupportedCertificate(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	ecdsaImport := goodImport(t, ca, importHost, false)
	carlosECDSA := hostCertPEM(t, importHost, time.Now().Add(80*24*time.Hour))
	putBucket(t, s, domains.ImportName(importHost), ecdsaImport)
	putBucket(t, s, importHost, carlosECDSA)
	putBucket(t, s, importHost+"+rsa", carlosRSAPEM(t, ca, importHost))

	m := newCertMirror(s, nil)
	inner, _ := gatedChain(t, m, autocert.DirCache(t.TempDir()), importHost)
	refreshMirror(t, m)
	get := m.wrapImported(inner, deployedOnly(importHost), nil, nil)

	tls13ECDSA := &tls.ClientHelloInfo{
		ServerName:        importHost,
		SupportedVersions: []uint16{tls.VersionTLS13},
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:   []tls.CurveID{tls.X25519, tls.CurveP256},
		CipherSuites:      []uint16{tls.TLS_AES_128_GCM_SHA256},
	}
	if c, err := inner(tls13ECDSA); err != nil || tls13ECDSA.SupportsCertificate(c) == nil {
		t.Fatal("test bug: the inner chain must return a certificate this hello cannot use")
	}
	c, err := get(tls13ECDSA)
	if err != nil || c == nil || tls13ECDSA.SupportsCertificate(c) != nil {
		t.Fatalf("got %v; want a certificate the hello supports", err)
	}
	if !c.Leaf.Equal(entryLeaf(t, carlosECDSA)) {
		t.Fatal("want CARLOS's ECDSA certificate, preferred over the import")
	}
}

// The chain the warm calls (perHostCert, below the import layer) still
// reaches autocert for an imported name once it points: that call is what
// loads the cached certificate and arms the issuer's renewal timer, which
// handshakes no longer do for such a name.
func TestImportWarmPathStillReachesAutocert(t *testing.T) {
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putJSON(t, s, "control/edges/annie.json", ownFile(true))
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, true))
	e, _ := importIssuer(t, s)
	m := e.certs.Load()
	local := newCountingCache(t)
	carlos := hostCertPEM(t, importHost, time.Now().Add(80*24*time.Hour))
	if err := local.Put(context.Background(), importHost, carlos); err != nil {
		t.Fatal(err)
	}
	m.gated = func() bool { return false } // the issuer
	perHost := m.wrapGetCertificate(offlineManager(t, local, e.issuerHostPolicy()).GetCertificate)
	c, err := perHost(ecdsaHello(importHost))
	if err != nil || !c.Leaf.Equal(entryLeaf(t, carlos)) {
		t.Fatalf("the warm's call: %v; want CARLOS's cached certificate through autocert", err)
	}
	if local.count(importHost) == 0 {
		t.Fatal("the warm's call never reached autocert's cache")
	}
}

// The selection invariant, checked over randomized hellos and candidate
// sets: TLS 1.2 and 1.3, TLS 1.3-only suites, ECDSA-only and RSA-PSS-only
// signature schemes, P-384 offered or not; ECDSA P-256 and P-384 and RSA
// CARLOS entries present, absent or expired; an ECDSA or RSA wildcard
// covering the name, present, absent or expired; an RSA or ECDSA import.
func TestChooseCertInvariant(t *testing.T) {
	ca := newE2ECA(t)
	now := time.Now()
	mk := func(rsaKey bool, curve elliptic.Curve, notAfter time.Time, names ...string) *tls.Certificate {
		if len(names) == 0 {
			names = []string{importHost}
		}
		var priv crypto.Signer
		if rsaKey {
			priv = testImportRSAKey(t)
		} else {
			k, err := ecdsa.GenerateKey(curve, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			priv = k
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(len(importHost))), Subject: pkix.Name{CommonName: names[0]},
			DNSNames: names, NotBefore: now.Add(-72 * time.Hour), NotAfter: notAfter,
			KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.root, priv.Public(), ca.key)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf}
	}
	live, dead := now.Add(60*24*time.Hour), now.Add(-time.Hour)
	ecdsaChoices := []*tls.Certificate{nil, mk(false, elliptic.P256(), live), mk(false, elliptic.P384(), live), mk(false, elliptic.P256(), dead)}
	const wild = "*.import.test"
	wildChoices := []*tls.Certificate{nil, mk(false, elliptic.P256(), live, wild), mk(true, nil, live, wild), mk(false, elliptic.P256(), dead, wild)}
	rsaChoices := []*tls.Certificate{nil, mk(true, nil, live), mk(true, nil, dead)}
	imports := []*tls.Certificate{mk(true, nil, live), mk(false, elliptic.P256(), live), mk(false, elliptic.P384(), live)}

	versions := [][]uint16{{tls.VersionTLS12}, {tls.VersionTLS13}, {tls.VersionTLS13, tls.VersionTLS12}}
	suites := [][]uint16{
		{tls.TLS_AES_128_GCM_SHA256},
		{tls.TLS_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		{tls.TLS_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		{tls.TLS_RSA_WITH_AES_128_GCM_SHA256},
	}
	schemes := [][]tls.SignatureScheme{
		{tls.ECDSAWithP256AndSHA256},
		{tls.ECDSAWithP384AndSHA384},
		{tls.ECDSAWithP256AndSHA256, tls.ECDSAWithP384AndSHA384},
		{tls.PSSWithSHA256},
		{tls.PKCS1WithSHA256},
		{tls.PSSWithSHA256, tls.PKCS1WithSHA256},
		{tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256, tls.PKCS1WithSHA256},
		nil,
	}
	curves := [][]tls.CurveID{{tls.X25519}, {tls.X25519, tls.CurveP256}, {tls.CurveP256, tls.CurveP384}, {tls.X25519, tls.CurveP256, tls.CurveP384}}

	rng := mrand.New(mrand.NewPCG(1429, 2026))
	pick := func(n int) int { return rng.IntN(n) }
	var chose [2]int // CARLOS, import
	none := 0
	const cases = 6000
	for i := range cases {
		hello := &tls.ClientHelloInfo{
			ServerName:        importHost,
			SupportedVersions: versions[pick(len(versions))],
			CipherSuites:      suites[pick(len(suites))],
			SignatureSchemes:  schemes[pick(len(schemes))],
			SupportedCurves:   curves[pick(len(curves))],
			SupportedPoints:   []uint8{0},
		}
		carlos := []*tls.Certificate{wildChoices[pick(len(wildChoices))], ecdsaChoices[pick(len(ecdsaChoices))], rsaChoices[pick(len(rsaChoices))]}
		imp := imports[pick(len(imports))]
		got := chooseCert(hello, carlos, imp, now, importHost)

		var okCarlos, okAny []*tls.Certificate
		for _, c := range carlos {
			if c != nil && now.Before(c.Leaf.NotAfter) && hello.SupportsCertificate(c) == nil {
				okCarlos = append(okCarlos, c)
			}
		}
		okAny = append(okAny, okCarlos...)
		if hello.SupportsCertificate(imp) == nil {
			okAny = append(okAny, imp)
		}
		switch {
		case len(okAny) == 0 && got != nil:
			t.Fatalf("case %d: nothing usable is supported, yet a certificate was returned (hello %+v)", i, hello)
		case len(okAny) > 0 && got == nil:
			t.Fatalf("case %d: a usable candidate is supported, yet nil was returned (hello %+v)", i, hello)
		case got != nil && hello.SupportsCertificate(got) != nil:
			t.Fatalf("case %d: returned a certificate the hello does not support (hello %+v)", i, hello)
		case got != nil && !now.Before(got.Leaf.NotAfter):
			t.Fatalf("case %d: returned an expired certificate", i)
		case len(okCarlos) > 0 && got == imp:
			t.Fatalf("case %d: the import was preferred over a supported CARLOS certificate (hello %+v)", i, hello)
		}
		switch {
		case got == nil:
			none++
		case got == imp:
			chose[1]++
		default:
			chose[0]++
		}
	}
	// The generator must exercise every outcome of the invariant.
	t.Logf("%d cases: CARLOS %d, import %d, none %d", cases, chose[0], chose[1], none)
	if chose[0] == 0 || chose[1] == 0 || none == 0 {
		t.Fatalf("CARLOS %d, import %d, none %d: the generator is degenerate", chose[0], chose[1], none)
	}
}

// ---- expiry: the reconcile's, never the generic sweep's (Astra spec R2 P1-3)

// The cert sweep leaves an import alone, however long expired and however
// old its object: its delete is unconditional, and an import can be replaced
// under the same key at any time.
func TestSweepLeavesImportsAlone(t *testing.T) {
	ca := newE2ECA(t)
	dir := t.TempDir()
	s := release.NewDirStore(dir)
	now := time.Now()
	dead := importPEM(t, ca, importBinding(importHost), importHost, false, now.Add(-200*24*time.Hour), now.Add(-certSweepGrace-48*time.Hour))
	seedCertEntry(t, dir, s, domains.ImportName(importHost), dead, certSweepParseAge+24*time.Hour)
	seedCertEntry(t, dir, s, "dead.customer.test", expiredPEM(t, "dead.customer.test", certSweepGrace+24*time.Hour), certSweepParseAge+24*time.Hour)
	sweepWarm(t, s).sweep(context.Background(), now)
	if certGone(t, s, domains.ImportName(importHost)) {
		t.Fatal("the cert sweep deleted an imported certificate")
	}
	if !certGone(t, s, "dead.customer.test") {
		t.Fatal("test bug: the sweep must still take an ordinary long-expired entry")
	}
}

// The reconcile removes an import whose leaf expired more than the sweep's
// grace ago, even with its claim intact; one expired more recently stays.
func TestImportReconcileDeletesALongExpiredImport(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	now := time.Now()
	for host, expiredAgo := range map[string]time.Duration{
		"dead.import.test":   certSweepGrace + 24*time.Hour,
		"recent.import.test": certSweepGrace - 24*time.Hour,
	} {
		putClaim(t, s, host, importAccount, importApp, importCreated, false)
		putBucket(t, s, domains.ImportName(host), importPEM(t, ca, importBinding(host), host, false, now.Add(-200*24*time.Hour), now.Add(-expiredAgo)))
	}
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	reconcilerFor(s, m, true).pass(context.Background())
	if importPresent(t, s, "dead.import.test") {
		t.Error("a long-expired import survived the reconcile")
	}
	if !importPresent(t, s, "recent.import.test") {
		t.Error("an import expired inside the grace was deleted")
	}
}

// replacingStore replaces the import just before a conditional delete
// reaches the bucket: an operator's re-import landing between the
// reconcile's read and its delete.
type replacingStore struct {
	*release.DirStore
	replace func()
}

func (r replacingStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	r.replace()
	return r.DirStore.DeleteIfMatch(ctx, key, etag)
}

func TestImportReconcileReplacedBetweenReadAndDeleteDeletesNothing(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	ds := release.NewDirStore(t.TempDir())
	now := time.Now()
	putClaim(t, ds, importHost, importAccount, importApp, importCreated, false)
	putBucket(t, ds, domains.ImportName(importHost), importPEM(t, ca, importBinding(importHost), importHost, false, now.Add(-200*24*time.Hour), now.Add(-certSweepGrace-24*time.Hour)))
	m := newCertMirror(ds, nil)
	refreshMirror(t, m)
	fresh := goodImport(t, ca, importHost, false)
	s := replacingStore{DirStore: ds, replace: func() { putBucket(t, ds, domains.ImportName(importHost), fresh) }}
	reconcilerFor(s, m, true).pass(context.Background())
	got, err := certStoreGet(t, ds, certKey(domains.ImportName(importHost)))
	if err != nil || !bytes.Equal(got, fresh) {
		t.Fatalf("the replacement was deleted with its expired predecessor (%v)", err)
	}
}

// A claim the listing named but could not read is not a reason to keep an
// import forever: ReconcileImport reads it afresh, and deletes when that read
// shows the binding no longer holds.
func TestImportReconcileUnreadListingStillGetsAFreshLook(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	putClaim(t, s, importHost, "zzz", importApp, importCreated, false)
	putBucket(t, s, domains.ImportName(importHost), goodImport(t, ca, importHost, false))
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	r := reconcilerFor(s, m, true)
	r.claims = func(context.Context) ([]domains.Claim, []domains.UnreadClaim, error) {
		return nil, []domains.UnreadClaim{{Host: importHost}}, nil
	}
	r.pass(context.Background())
	if importPresent(t, s, importHost) {
		t.Fatal("an import whose claim the fresh read shows held by another account survived")
	}
}

// manyClaimGetFailStore fails every Get of a set of claim keys.
type manyClaimGetFailStore struct {
	*release.DirStore
	keys map[string]bool
}

func (c manyClaimGetFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if c.keys[key] {
		return nil, "", errors.New("bucket blip")
	}
	return c.DirStore.Get(ctx, key)
}

// Names that keep failing cannot starve the rest (Astra R3 P2-4, Fable R3
// P3-1): five suspects whose claims never read sort ahead of a deletable
// sixth, and the sixth is still deleted within two passes, five calls each.
func TestImportReconcileRotatesPastPersistentFailures(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	ds := release.NewDirStore(t.TempDir())
	fail := map[string]bool{}
	for _, l := range "abcde" {
		h := string(l) + ".import.test"
		putClaim(t, ds, h, "zzz", importApp, importCreated, false)
		fail[domains.ClaimKey(h)] = true
		putBucket(t, ds, domains.ImportName(h), goodImport(t, ca, h, false))
	}
	const last = "f.import.test" // no claim: deletable
	putBucket(t, ds, domains.ImportName(last), goodImport(t, ca, last, false))
	s := manyClaimGetFailStore{DirStore: ds, keys: fail}
	m := newCertMirror(s, nil)
	refreshMirror(t, m)
	r := reconcilerFor(s, m, true)
	r.pass(context.Background())
	r.pass(context.Background())
	if importPresent(t, ds, last) {
		t.Fatal("five failing names ahead of it starved a deletable import")
	}
	for h := range fail {
		host := strings.TrimSuffix(strings.TrimPrefix(h, domains.ClaimsPrefix), ".json")
		if !importPresent(t, ds, host) {
			t.Fatalf("%s was deleted on an unreadable claim", host)
		}
	}
}

// Astra R3 P1, deterministic and through the whole chain on a non-issuer:
// the wildcard layer over the import layer over the mirror over a gated
// autocert, as edge.go composes it. An exact name with a usable RSA import
// under an ECDSA CARLOS wildcard: an RSA-only hello gets the import, an
// ECDSA hello gets the wildcard. A name with no import under the same
// wildcard is answered by the wildcard exactly as before, for both hellos.
func TestImportUnderAWildcardThroughTheWholeChain(t *testing.T) {
	const parent, plain = "import.test", "plain.import.test"
	ca := newE2ECA(t)
	s := release.NewDirStore(t.TempDir())
	rsaImport := goodImport(t, ca, importHost, true)
	putBucket(t, s, domains.ImportName(importHost), rsaImport)
	m := newCertMirror(s, nil)
	inner, _ := gatedChain(t, m, autocert.DirCache(t.TempDir()), importHost, plain)
	refreshMirror(t, m)

	w := newWildcardManager([]string{parent}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), &fakeDNS{})
	wildcard, _ := selfSignedWildcard(t, parent, time.Now().Add(80*24*time.Hour))
	w.refresh()
	w.mu.Lock()
	w.certs[parent] = wildcard
	w.mu.Unlock()

	deployed := deployedOnly(importHost, plain)
	chain := m.wrapImported(inner, deployed, w.certFor, nil)
	chain = wrapGetCertificateImports(w, chain, m.importFor(deployed), exactFor(m, nil))

	c, err := chain(rsaOnlyHello(importHost))
	if err != nil || c == nil || !c.Leaf.Equal(leafOfImport(t, rsaImport)) {
		t.Fatalf("RSA-only hello for the imported name: %v; want the RSA import", err)
	}
	if c, err := chain(modernHello(importHost)); err != nil || c != wildcard {
		t.Fatalf("ECDSA hello for the imported name: %v; want the wildcard", err)
	}
	for _, h := range []*tls.ClientHelloInfo{modernHello(plain), rsaOnlyHello(plain), ecdsaHello(plain)} {
		if c, err := chain(h); err != nil || c != wildcard {
			t.Fatalf("a name with no import (%v): want the wildcard, as before", err)
		}
	}
}
