package edge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// Task 4 of pq-cert-keys: the whole server TLS chain, as edgeServerTLSConfig
// builds it for Run, behind a real 127.0.0.1 listener, dialled by real
// crypto/tls clients that verify against the fake ACME CA's P-384 root.

const (
	pqParent = "pq.example.com"
	// pqWild is covered by the wildcard and has no exact entry.
	pqWild = "w." + pqParent
	// pqExact is covered by the wildcard and holds a P-256 exact entry
	// issued over DNS-01 (preIssueKeyCurve).
	pqExact = "exact." + pqParent
	// pqSolo is outside every wildcard parent, with a genuine P-256 exact
	// entry: no wildcard can answer for it.
	pqSolo = "solo.example.com"
	// pqHost is per-host, with genuine P-256 <host> and RSA <host>+rsa.
	pqHost = "host.example.com"
	// pqImp has an imported certificate and nothing else.
	pqImp = "imp.example.com"
	// pqImpW is covered by the wildcard and has a P-384 import, no exact
	// CARLOS entry, and this box's edges file publishes it pointing, so the
	// issuer's HostPolicy would let autocert order it (seed.coveredImport).
	pqImpW = "impw." + pqParent
)

// pqBox is one store-backed edge wired as RunWithActivatorReady wires it:
// the raw local cache kept aside, the publishing wrapper over it, the mirror
// over the raw handle, and edgeServerTLSConfig given both. Autocert's ACME
// client is the refusing one (pqRefusingTransport): no handshake here can
// start an order or wait on a CA. Issuance the tests do on purpose (the
// wildcard obtain, the DNS-01 exact entry) uses its own clients against
// the fake CA, outside the handshake path.
type pqBox struct {
	ca     *fakeACME
	dns    *liveDNS
	edge   *Edge
	store  release.Store
	local  autocert.Cache
	cache  autocert.Cache
	mirror *certMirror
	cfg    *tls.Config
	ln     net.Listener
	// acme is the transport of every ACME client a handshake could use.
	acme *pqRefusingTransport

	// The leaves seeded or obtained before (or after) the config was built.
	hostP256, hostRSA, solo, exact, wildcard, imported, importedW *x509.Certificate
	importedWBody                                                 []byte
}

type pqSeed struct {
	wildcard bool // obtain the P-384 wildcard before the config is built
	exact    bool // issue the P-256 exact entry for pqExact over DNS-01
	imported bool // publish an import for pqImp
	// wildcardP256 obtains a P-256 wildcard (as before this branch) before
	// the config is built.
	wildcardP256 bool
	// coveredImport publishes a P-384 import for pqImpW and this box's
	// edges file marking pqImpW home and pointing.
	coveredImport bool
}

func newPQBox(t *testing.T, seed pqSeed) *pqBox {
	t.Helper()
	e2eQuietLogs(t)
	noTXTWait(t)
	b := &pqBox{dns: newLiveDNS("example.com"), ca: newFakeACME(t)}
	b.ca.dns01TXT = b.dns.lookup

	// Every variable newWildcardFromEnv and the rest of edgeServerTLSConfig
	// read. One static parent; a DNS provider with no token, so the edge's
	// own wildcard manager is serve-only on this issuer box and never orders
	// by itself. The wildcard is ordered explicitly (obtainWildcard).
	for k, v := range map[string]string{
		"CARLOS_WILDCARD_DOMAINS":     pqParent,
		"CARLOS_DEMO_DOMAIN":          "",
		"PLATFORM_APPS_DOMAIN":        "",
		"CARLOS_STEERING_ZONE_ID":     "",
		"CARLOS_DNS_PROVIDER":         "dnsimple",
		"CARLOS_DNSIMPLE_TOKEN":       "",
		"CARLOS_ACME_DELEGATION_ZONE": "",
		"CARLOS_ACME_DIRECTORY":       b.ca.directoryURL(),
		"CARLOS_DNS01_ZONES":          "",
		"CARLOS_DNS01_ACCOUNTS":       "",
		"CARLOS_CERT_CACHE":           "",
		"PLATFORM_EDGE_IPS":           "",
	} {
		t.Setenv(k, v)
	}

	b.edge = testIssuerEdge(pqExact, pqSolo, pqHost, pqImp, pqImpW)
	// The wildcard manager's refresh reads the registry (delegated parents).
	reg := openReg(t)
	t.Cleanup(func() { reg.Close() })
	b.edge.reg = reg
	b.store = release.NewDirStore(t.TempDir())
	b.edge.staticStore = b.store
	b.edge.issuer = func() (context.Context, bool) { return context.Background(), true }

	// edge.go: localCerts := certCache; certCache = e.armCertIssuance(...);
	// mirror := e.newCertMirror(localCerts).
	b.local = autocert.DirCache(t.TempDir())
	b.cache = b.edge.armCertIssuance(b.local)
	if _, ok := b.cache.(*publishingCache); !ok {
		t.Fatal("a store-backed edge must publish every issuance artifact")
	}
	b.mirror = b.edge.newCertMirror(b.local)
	if b.mirror == nil {
		t.Fatal("a store-backed edge must have a mirror")
	}

	// Genuine fake-CA leaves in autocert's PEM layout, through the
	// publishing cache, so they reach both the bucket and this disk.
	put := func(name string, raw []byte) {
		if err := b.cache.Put(context.Background(), name, raw); err != nil {
			t.Fatal(err)
		}
	}
	var raw []byte
	raw, b.hostP256 = liveLeaf(t, b.ca, pqHost, fitP256)
	put(pqHost, raw)
	raw, b.hostRSA = liveLeaf(t, b.ca, pqHost, fitRSA)
	put(pqHost+"+rsa", raw)
	raw, b.solo = liveLeaf(t, b.ca, pqSolo, fitP256)
	put(pqSolo, raw)
	if seed.exact {
		order := dns01OrderFunc(b.cache, b.ca.directoryURL(), b.dns, "", cnames(nil))
		cert, key, err := order(context.Background(), pqExact)
		if err != nil {
			t.Fatal(err)
		}
		b.ca.checkFaults(t)
		wantCurve(t, "exact entry", cert.Leaf, elliptic.P256())
		raw, err := encodeWildcardPEM(cert, key)
		if err != nil {
			t.Fatal(err)
		}
		put(pqExact, raw)
		b.exact = cert.Leaf
	}
	if seed.imported {
		// The import's CA is the fake ACME root, so it verifies against
		// ca.rootPool() like everything else here.
		importCA := &e2eCA{root: b.ca.root, key: b.ca.rootKey, pool: b.ca.rootPool()}
		body := goodImport(t, importCA, pqImp, false)
		b.imported = leafOfImport(t, body)
		putBucket(t, b.store, domains.ImportName(pqImp), body)
	}
	if seed.coveredImport {
		importCA := &e2eCA{root: b.ca.root, key: b.ca.rootKey, pool: b.ca.rootPool()}
		k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		body := importPEMKey(t, importCA, importBinding(pqImpW), pqImpW, k, now.Add(-time.Hour), now.Add(60*24*time.Hour))
		b.importedW, b.importedWBody = leafOfImport(t, body), body
		putBucket(t, b.store, domains.ImportName(pqImpW), body)
		// Published home and pointing by this box: importNotPointing no
		// longer refuses, so only the chain stands between a hello and an
		// order.
		putJSON(t, b.store, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"`+
			pqImpW+`":{"role":"home","dns_pointing":true}}}`)
		homes := newHomeMap(b.store, "annie")
		refreshHomeMap(t, homes)
		b.edge.homes.Store(homes)
	}
	switch {
	case seed.wildcard && seed.wildcardP256:
		t.Fatal("test bug: one wildcard seed at a time")
	case seed.wildcard:
		// Before the config: the edge loads it from disk at startup
		// (loadCachedParents), as a restarted issuer does.
		b.wildcard = b.orderWildcard(t)
	case seed.wildcardP256:
		b.wildcard = b.orderWildcardCurve(t, elliptic.P256())
	}
	refreshMirror(t, b.mirror)

	// Registered before pqServe, so it runs after pqServe's cleanup has
	// joined every handler: no handshake is still able to make a request.
	b.acme = &pqRefusingTransport{}
	t.Cleanup(func() {
		if n := b.acme.count(); n != 0 {
			t.Errorf("a handshake path made %d ACME request(s); every one was refused, and none may be made", n)
		}
	})
	b.cfg, _ = b.edge.edgeServerTLSConfig(b.cache, b.local, b.mirror, b.acmeClient())
	b.ln = pqServe(t, b.cfg)
	return b
}

// errPQNoACME is what pqRefusingTransport answers every request with.
var errPQNoACME = errors.New("pq test: ACME request refused; no handshake may reach a CA")

// pqRefusingTransport fails every request at once and counts them. The
// handshake paths' ACME clients use it (Paul's ruling 3 after Astra branch
// R2): a request is never sent, so nothing waits on a CA, and the count
// says whether a handshake tried.
//
// This bound does not come from the handshake's context. autocert's
// GetCertificate does its work under its own context.WithTimeout of
// context.Background() and five minutes (x/crypto v0.62.0,
// acme/autocert/autocert.go:274), not the hello's. What ends a stray order
// here is that acme.Client returns a transport error straight away, without
// retrying (acme/http.go:135-138 for get, 175-177 for post).
type pqRefusingTransport struct {
	mu sync.Mutex
	n  int
}

func (r *pqRefusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.n++
	r.mu.Unlock()
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return nil, errPQNoACME
}

func (r *pqRefusingTransport) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

// acmeClient is an ACME client for a handshake path: its directory is the
// fake CA's, but its transport refuses every request (b.acme).
func (b *pqBox) acmeClient() *acme.Client {
	return &acme.Client{DirectoryURL: b.ca.directoryURL(), HTTPClient: &http.Client{Transport: b.acme}}
}

// orderWildcard runs one explicit DNS-01 order for *.pqParent through the
// fake CA, with a wildcard manager over the same publishing cache, and
// returns the leaf. The edge's own manager sees it on disk.
func (b *pqBox) orderWildcard(t *testing.T) *x509.Certificate {
	t.Helper()
	w := b.wildcardManager(t)
	if err := w.obtain(context.Background(), pqParent); err != nil {
		t.Fatal(err)
	}
	b.ca.checkFaults(t)
	c := w.certFor(pqWild)
	if c == nil {
		t.Fatal("no wildcard after obtain")
	}
	// No curve check here: each test asserts the curve on what it was
	// served, so a wrong wildcardKeyCurve fails there, end to end.
	return c.Leaf
}

// orderWildcardCurve is orderWildcard with the key curve given, for a
// wildcard as a box held it before this branch (P-256). It stores the PEM
// where obtain does.
func (b *pqBox) orderWildcardCurve(t *testing.T, curve elliptic.Curve) *x509.Certificate {
	t.Helper()
	w := b.wildcardManager(t)
	cert, key, err := dns01Order(context.Background(), w.cache, w.directory, w.dns, "*."+pqParent, w.challengeFQDN(pqParent), "wildcard *."+pqParent, curve)
	if err != nil {
		t.Fatal(err)
	}
	b.ca.checkFaults(t)
	raw, err := encodeWildcardPEM(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.cache.Put(context.Background(), wildcardPEMKey(pqParent), raw); err != nil {
		t.Fatal(err)
	}
	wantCurve(t, "seeded wildcard", cert.Leaf, curve)
	return cert.Leaf
}

func (b *pqBox) wildcardManager(t *testing.T) *wildcardManager {
	t.Helper()
	w := newWildcardManager([]string{pqParent}, "", func() []string { return nil }, nil, "", b.cache, b.dns)
	if w.directory != b.ca.directoryURL() {
		t.Fatalf("wildcard directory %q, want the fake CA", w.directory)
	}
	w.refresh()
	return w
}

func (b *pqBox) orders() int {
	_, n := b.ca.counts()
	return n
}

// get runs the edge's full GetCertificate chain on hello, for the hellos a
// crypto/tls client cannot be made to send (modernHello offers no P-384
// signature scheme; a Go client always does).
//
// The leaf is parsed into a local and returned beside the certificate: the
// served *tls.Certificate is shared with the edge's own state and is never
// written to here.
func (b *pqBox) get(t *testing.T, hello *tls.ClientHelloInfo) (*tls.Certificate, *x509.Certificate) {
	t.Helper()
	c, err := b.cfg.GetCertificate(hello)
	if err != nil || c == nil {
		t.Fatalf("GetCertificate(%s) = %v, %v", hello.ServerName, c, err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return c, leaf
}

func (b *pqBox) dial(name string, cfg *tls.Config) (tls.ConnectionState, error) {
	cfg = cfg.Clone()
	cfg.ServerName = name
	cfg.RootCAs = b.ca.rootPool()
	return pqDial(b.ln.Addr().String(), cfg)
}

// pqHandshakeTimeout bounds every handshake in these tests, client and
// server side, so a stall fails one test instead of the shard's timeout.
const pqHandshakeTimeout = 10 * time.Second

func pqDial(addr string, cfg *tls.Config) (tls.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pqHandshakeTimeout)
	defer cancel()
	d := &tls.Dialer{Config: cfg}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState(), nil
}

// pqServe puts cfg on a 127.0.0.1 listener. Raw tls.Server: what is under
// test is the handshake and nothing above it. Each server handshake is
// bounded by pqHandshakeTimeout; cleanup closes the listener and every
// connection still open, then waits for the accept loop and every handler.
func pqServe(t *testing.T, cfg *tls.Config) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns = map[net.Conn]struct{}{}
	)
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns[conn] = struct{}{}
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					mu.Lock()
					delete(conns, conn)
					mu.Unlock()
				}()
				ctx, cancel := context.WithTimeout(context.Background(), pqHandshakeTimeout)
				defer cancel()
				tc := tls.Server(conn, cfg)
				_ = tc.HandshakeContext(ctx)
				_ = tc.Close()
			}()
		}
	}()
	return ln
}

func wantCurve(t *testing.T, what string, leaf *x509.Certificate, curve elliptic.Curve) {
	t.Helper()
	k, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || k.Curve != curve {
		t.Fatalf("%s: key %s, want ECDSA %s", what, pqKeyName(leaf), curve.Params().Name)
	}
}

func pqKeyName(leaf *x509.Certificate) string {
	switch k := leaf.PublicKey.(type) {
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case *rsa.PublicKey:
		return "RSA"
	}
	return "unknown"
}

// The groups of spec §3's table, each dialled on a wildcard-covered name.
// Every leaf is the P-384 wildcard.
func TestEdgeTLSNegotiatesHybrid(t *testing.T) {
	b := newPQBox(t, pqSeed{wildcard: true})
	before := b.orders()
	for _, row := range []struct {
		name   string
		curves []tls.CurveID
		min    uint16
		want   tls.CurveID
	}{
		{"default", nil, 0, tls.X25519MLKEM768},
		{"X25519MLKEM768", []tls.CurveID{tls.X25519MLKEM768}, 0, tls.X25519MLKEM768},
		{"SecP256r1MLKEM768", []tls.CurveID{tls.SecP256r1MLKEM768}, 0, tls.SecP256r1MLKEM768},
		{"SecP384r1MLKEM1024", []tls.CurveID{tls.SecP384r1MLKEM1024}, 0, tls.SecP384r1MLKEM1024},
		{"CurveP384 TLS 1.3", []tls.CurveID{tls.CurveP384}, tls.VersionTLS13, tls.CurveP384},
	} {
		t.Run(row.name, func(t *testing.T) {
			st, err := b.dial(pqWild, &tls.Config{CurvePreferences: row.curves, MinVersion: row.min})
			if err != nil {
				t.Fatalf("handshake: %v", err)
			}
			if st.CurveID != row.want {
				t.Errorf("group %v, want %v", st.CurveID, row.want)
			}
			leaf := st.PeerCertificates[0]
			wantCurve(t, "leaf", leaf, elliptic.P384())
			if !leaf.Equal(b.wildcard) {
				t.Errorf("leaf %q is not the wildcard", leaf.Subject.CommonName)
			}
		})
	}
	if n := b.orders(); n != before {
		t.Errorf("CA saw %d orders during the handshakes, want %d", n, before)
	}
}

// The per-host path as it is today: autocert, and the mirror ported from it,
// pick "<host>" only for a hello that offers P-256 (supportsECDSA,
// autocert.go:327-371 in x/crypto v0.62.0), so a client offering only
// hybrid or P-384 groups gets the RSA entry. The per-host bump branch
// changes this table: update it there, not here.
func TestEdgeTLSPerHostToday(t *testing.T) {
	b := newPQBox(t, pqSeed{})
	before := b.orders()
	for _, row := range []struct {
		name   string
		curves []tls.CurveID
		want   *x509.Certificate
	}{
		{"default", nil, b.hostP256},
		{"X25519MLKEM768", []tls.CurveID{tls.X25519MLKEM768}, b.hostRSA},
		{"SecP384r1MLKEM1024", []tls.CurveID{tls.SecP384r1MLKEM1024}, b.hostRSA},
		{"CurveP384", []tls.CurveID{tls.CurveP384}, b.hostRSA},
		{"CurveP256", []tls.CurveID{tls.CurveP256}, b.hostP256},
	} {
		t.Run(row.name, func(t *testing.T) {
			st, err := b.dial(pqHost, &tls.Config{CurvePreferences: row.curves})
			if err != nil {
				t.Fatalf("handshake: %v", err)
			}
			if leaf := st.PeerCertificates[0]; !leaf.Equal(row.want) {
				t.Errorf("leaf %s, want %s", pqKeyName(leaf), pqKeyName(row.want))
			}
		})
	}
	if n := b.orders(); n != before {
		t.Errorf("CA saw %d orders during the handshakes, want %d", n, before)
	}
}

// An imported name goes through the same chain: the import layer serves the
// import, and nothing orders.
func TestEdgeTLSServesImport(t *testing.T) {
	b := newPQBox(t, pqSeed{imported: true})
	before := b.orders()
	st, err := b.dial(pqImp, &tls.Config{})
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if leaf := st.PeerCertificates[0]; !leaf.Equal(b.imported) {
		t.Fatalf("leaf %q (%s) is not the import", leaf.Subject.CommonName, pqKeyName(leaf))
	}
	if n := b.orders(); n != before {
		t.Errorf("CA saw %d orders, want %d", n, before)
	}
}

// Spec §1: a name with a P-256 exact entry keeps serving it to a client the
// P-384 wildcard does not suit, before and after the wildcard exists, and
// the wildcard layer never orders for it.
func TestEdgeTLSWildcardOverlap(t *testing.T) {
	b := newPQBox(t, pqSeed{exact: true})

	modern := func(phase string) {
		t.Helper()
		before := b.orders()
		hello := modernHello(pqExact)
		c, leaf := b.get(t, hello)
		if !leaf.Equal(b.exact) {
			t.Fatalf("%s: modernHello got %s, want the P-256 exact leaf", phase, pqKeyName(leaf))
		}
		if err := hello.SupportsCertificate(c); err != nil {
			t.Fatalf("%s: modernHello does not support what it was served: %v", phase, err)
		}
		if n := b.orders(); n != before {
			t.Fatalf("%s: CA saw %d orders around the modernHello handshake, want %d", phase, n, before)
		}
	}
	dflt := func(phase string, want *x509.Certificate) {
		t.Helper()
		before := b.orders()
		st, err := b.dial(pqExact, &tls.Config{})
		if err != nil {
			t.Fatalf("%s: default client: %v", phase, err)
		}
		if leaf := st.PeerCertificates[0]; !leaf.Equal(want) {
			t.Fatalf("%s: default client got %s, want %s", phase, pqKeyName(leaf), pqKeyName(want))
		}
		if n := b.orders(); n != before {
			t.Fatalf("%s: CA saw %d orders around the default handshake, want %d", phase, n, before)
		}
	}

	modern("before the wildcard")
	dflt("before the wildcard", b.exact)

	before := b.orders()
	b.wildcard = b.orderWildcard(t)
	if n := b.orders(); n != before+1 {
		t.Fatalf("CA saw %d orders across the wildcard obtain, want %d", n, before+1)
	}
	// The mirror's poll lands it in the edge's own manager (its wake).
	refreshMirror(t, b.mirror)

	// The premise of the second phase: modernHello cannot take the
	// wildcard, so serving it the exact leaf is the wildcard layer's choice.
	wantCurve(t, "wildcard", b.wildcard, elliptic.P384())
	modern("after the wildcard")
	dflt("after the wildcard", b.wildcard)
}

// A name with no exact entry: a client the wildcard does not suit still
// gets the wildcard (there is nothing better), and it does not support it.
func TestEdgeTLSWildcardOnlyBoundary(t *testing.T) {
	b := newPQBox(t, pqSeed{wildcard: true})
	before := b.orders()
	hello := modernHello(pqWild)
	c, leaf := b.get(t, hello)
	if !leaf.Equal(b.wildcard) {
		t.Fatalf("modernHello on %s got %s, want the P-384 wildcard", pqWild, pqKeyName(leaf))
	}
	wantCurve(t, "leaf", leaf, elliptic.P384())
	if hello.SupportsCertificate(c) == nil {
		t.Fatal("modernHello supports the P-384 wildcard; the boundary is not where it should be")
	}
	if n := b.orders(); n != before {
		t.Errorf("CA saw %d orders, want %d", n, before)
	}
}

// Astra branch R1 P1: a covered name with a usable P-384 import and no exact
// CARLOS entry, on a pointing issuer. Under a P-256 wildcard, modernHello
// takes the wildcard. Once the wildcard renews to P-384, modernHello suits
// neither it nor the import, and the import layer must still answer with
// the wildcard: falling through to autocert would order on this issuer.
func TestEdgeTLSCoveredImportNeverOrders(t *testing.T) {
	b := newPQBox(t, pqSeed{wildcardP256: true, coveredImport: true})
	if err := b.edge.issuerHostPolicy()(context.Background(), pqImpW); err != nil {
		t.Fatalf("premise: the issuer's HostPolicy must allow %s, got %v", pqImpW, err)
	}
	wantCurve(t, "import", b.importedW, elliptic.P384())

	phase := func(name string, wantWild *x509.Certificate) *tls.Certificate {
		t.Helper()
		before := b.orders()
		hello := modernHello(pqImpW)
		c, err := b.cfg.GetCertificate(hello)
		if n := b.orders(); n != before {
			t.Fatalf("%s: CA saw %d orders around the modernHello handshake, want %d", name, n, before)
		}
		if err != nil || c == nil {
			t.Fatalf("%s: GetCertificate = %v, %v; want a certificate", name, c, err)
		}
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if !leaf.Equal(wantWild) {
			t.Fatalf("%s: modernHello got %s, want the wildcard", name, pqKeyName(leaf))
		}
		return c
	}

	phase("P-256 wildcard", b.wildcard)

	// Renewal: the edge's own manager picks the P-384 wildcard up from the
	// mirror's poll, as in TestEdgeTLSWildcardOverlap.
	before := b.orders()
	b.wildcard = b.orderWildcard(t)
	if n := b.orders(); n != before+1 {
		t.Fatalf("CA saw %d orders across the wildcard renewal, want %d", n, before+1)
	}
	refreshMirror(t, b.mirror)
	wantCurve(t, "renewed wildcard", b.wildcard, elliptic.P384())
	// The premise of the second phase: modernHello suits neither the import
	// nor (checked on what is served) the P-384 wildcard.
	_, imp, err := domains.ParseImport(b.importedWBody)
	if err != nil {
		t.Fatal(err)
	}
	if modernHello(pqImpW).SupportsCertificate(imp) == nil {
		t.Fatal("premise: modernHello supports the P-384 import")
	}
	if c := phase("P-384 wildcard", b.wildcard); modernHello(pqImpW).SupportsCertificate(c) == nil {
		t.Fatal("premise: modernHello supports the P-384 wildcard")
	}
}

// Astra branch R2 P1: a covered name with a P-384 import keeps a compatible
// exact certificate that exists only on this box's disk. The mirror's
// snapshot lacks it, or holds an expired copy (publishing writes locally
// first, and a bucket failure leaves that copy live). Under a P-256
// wildcard, then once it renews to P-384, every hello gets a certificate it
// accepts, chosen through the production chain (edgeServerTLSConfig), and
// nothing orders.
func TestEdgeTLSCoveredImportKeepsLocalExact(t *testing.T) {
	for _, tc := range []struct {
		name string
		// expiredSnapshot puts an expired copy of the entry in the bucket
		// (and so the snapshot); otherwise the bucket has none.
		expiredSnapshot bool
		rsa             bool
	}{
		{"P-256 on disk, snapshot missing", false, false},
		{"P-256 on disk, snapshot expired", true, false},
		{"RSA on disk, snapshot missing", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newPQBox(t, pqSeed{wildcardP256: true, coveredImport: true})
			if err := b.edge.issuerHostPolicy()(context.Background(), pqImpW); err != nil {
				t.Fatalf("premise: the issuer's HostPolicy must allow %s, got %v", pqImpW, err)
			}
			wantCurve(t, "import", b.importedW, elliptic.P384())

			key, kind, hello := pqImpW, fitP256, modernHello
			if tc.rsa {
				key, kind, hello = pqImpW+"+rsa", fitRSA, rsaOnlyHello
			}
			if tc.expiredSnapshot {
				stale, _ := expiredLeaf(t, b.ca, pqImpW, kind)
				putBucket(t, b.store, key, stale)
			}
			// The raw local cache, not the publishing one: disk only.
			body, want := liveLeaf(t, b.ca, pqImpW, kind)
			if err := b.local.Put(context.Background(), key, body); err != nil {
				t.Fatal(err)
			}
			refreshMirror(t, b.mirror)
			premise := func() {
				t.Helper()
				if c := b.mirror.snapshot().certs[key]; usableAt(c, pqImpW, time.Now()) {
					t.Fatalf("premise: the snapshot holds a usable %s", key)
				}
				if tc.expiredSnapshot && b.mirror.snapshot().certs[key] == nil {
					t.Fatalf("premise: the snapshot holds no expired %s", key)
				}
			}
			premise()

			check := func(phase string, want *x509.Certificate) {
				t.Helper()
				before := b.orders()
				h := hello(pqImpW)
				c, err := b.cfg.GetCertificate(h)
				if n := b.orders(); n != before {
					t.Fatalf("%s: CA saw %d orders around the handshake, want %d", phase, n, before)
				}
				if err != nil || c == nil {
					t.Fatalf("%s: GetCertificate = %v, %v; want a certificate", phase, c, err)
				}
				leaf, err := x509.ParseCertificate(c.Certificate[0])
				if err != nil {
					t.Fatal(err)
				}
				if !leaf.Equal(want) {
					t.Fatalf("%s: served %s (serial %v), want %s (serial %v)", phase, pqKeyName(leaf), leaf.SerialNumber, pqKeyName(want), want.SerialNumber)
				}
				if err := h.SupportsCertificate(c); err != nil {
					t.Fatalf("%s: the hello does not support what it was served: %v", phase, err)
				}
			}

			// P-256 wildcard: modernHello takes the wildcard itself; an
			// RSA-only hello takes neither it nor the import.
			if tc.rsa {
				check("P-256 wildcard", want)
			} else {
				check("P-256 wildcard", b.wildcard)
			}

			before := b.orders()
			b.wildcard = b.orderWildcard(t)
			if n := b.orders(); n != before+1 {
				t.Fatalf("CA saw %d orders across the wildcard renewal, want %d", n, before+1)
			}
			refreshMirror(t, b.mirror)
			wantCurve(t, "renewed wildcard", b.wildcard, elliptic.P384())
			premise()
			// The premise of the second phase: the hello suits neither the
			// import nor the P-384 wildcard, so only the disk entry fits.
			_, imp, err := domains.ParseImport(b.importedWBody)
			if err != nil {
				t.Fatal(err)
			}
			if hello(pqImpW).SupportsCertificate(imp) == nil {
				t.Fatal("premise: the hello supports the P-384 import")
			}
			wc, wleaf := b.get(t, fitDefaultHello(pqImpW))
			if !wleaf.Equal(b.wildcard) {
				t.Fatalf("premise: a default hello got %s, want the renewed wildcard", pqKeyName(wleaf))
			}
			if hello(pqImpW).SupportsCertificate(wc) == nil {
				t.Fatal("premise: the hello supports the P-384 wildcard")
			}
			check("P-384 wildcard", want)
		})
	}
}

// pqStrictSoloConfig is the TLS 1.2 client both sides of the strict-client
// test dial pqSolo with.
func pqStrictSoloConfig(roots *x509.CertPool) *tls.Config {
	return &tls.Config{ServerName: pqSolo, RootCAs: roots, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
}

// A client that refuses P-256 certificates (GODEBUG tlsauth=no256ecc, in a
// child process: the setting is read once at startup) completes a handshake
// to a wildcard-covered name, and is refused the P-256 exact certificate of
// a name no wildcard covers: the negative control.
func TestEdgeTLSStrictClient(t *testing.T) {
	b := newPQBox(t, pqSeed{wildcard: true})
	st, err := pqDial(b.ln.Addr().String(), pqStrictSoloConfig(b.ca.rootPool()))
	if err != nil {
		t.Fatalf("ordinary TLS 1.2 client to %s: %v", pqSolo, err)
	}
	if leaf := st.PeerCertificates[0]; !leaf.Equal(b.solo) {
		t.Fatalf("ordinary client got %s, want the P-256 solo leaf", pqKeyName(leaf))
	}
	wantCurve(t, "solo leaf", b.solo, elliptic.P256())

	rootPath := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(rootPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.ca.root.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pqStrictChildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEdgeTLSStrictClientChild$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(),
		"GODEBUG=tlsauth=no256ecc",
		"PQ_STRICT_ADDR="+b.ln.Addr().String(),
		"PQ_STRICT_ROOT="+rootPath,
		"PQ_STRICT_NAMES="+pqWild+","+pqSolo,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("strict child failed (it needs go1.26.12+ for the tlsauth GODEBUG; timeout %s): %v\n%s", pqStrictChildTimeout, err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestEdgeTLSStrictClientChild") {
		t.Fatalf("strict child did not run:\n%s", out)
	}
}

// pqStrictChildTimeout bounds the strict child process.
const pqStrictChildTimeout = 60 * time.Second

// The child half of TestEdgeTLSStrictClient.
func TestEdgeTLSStrictClientChild(t *testing.T) {
	addr := os.Getenv("PQ_STRICT_ADDR")
	if addr == "" {
		t.Skip("run by TestEdgeTLSStrictClient")
	}
	names := strings.Split(os.Getenv("PQ_STRICT_NAMES"), ",")
	if len(names) != 2 {
		t.Fatalf("PQ_STRICT_NAMES = %q", os.Getenv("PQ_STRICT_NAMES"))
	}
	wild, solo := names[0], names[1]
	if solo != pqSolo {
		t.Fatalf("solo name %q, want %q", solo, pqSolo)
	}
	pemBytes, err := os.ReadFile(os.Getenv("PQ_STRICT_ROOT"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		t.Fatal("no root in PQ_STRICT_ROOT")
	}

	st, err := pqDial(addr, &tls.Config{ServerName: wild, RootCAs: roots, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("TLS 1.3 to %s: %v", wild, err)
	}
	wantCurve(t, "wildcard leaf", st.PeerCertificates[0], elliptic.P384())

	_, err = pqDial(addr, pqStrictSoloConfig(roots))
	var verr *tls.CertificateVerificationError
	if !errors.As(err, &verr) {
		t.Fatalf("TLS 1.2 to %s = %v, want a certificate verification error", solo, err)
	}
	if len(verr.UnverifiedCertificates) == 0 {
		t.Fatal("verification error carries no certificates")
	}
	wantCurve(t, "refused leaf", verr.UnverifiedCertificates[0], elliptic.P256())
}

// Spec §3: the mirror looks under the cache name autocert would choose, for
// every hello shape that matters to the bump. Nothing orders: the manager's
// ACME client is the box's (pqBox.acmeClient), whose pqRefusingTransport
// refuses every request at once and counts it, and newPQBox's cleanup fails
// the test unless that count is zero.
func TestMirrorAgreesWithAutocert(t *testing.T) {
	b := newPQBox(t, pqSeed{})
	tls13Suites := []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256}
	for _, row := range []struct {
		name  string
		hello *tls.ClientHelloInfo
	}{
		{"hybrid only, TLS 1.2 and 1.3", &tls.ClientHelloInfo{
			ServerName:        pqHost,
			SupportedVersions: []uint16{tls.VersionTLS13, tls.VersionTLS12},
			SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.ECDSAWithP384AndSHA384,
				tls.PSSWithSHA256, tls.PKCS1WithSHA256},
			SupportedCurves: []tls.CurveID{tls.X25519MLKEM768},
			CipherSuites: append(append([]uint16(nil), tls13Suites...),
				tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256),
		}},
		{"TLS 1.3 only, ECDSA P-384 scheme only", &tls.ClientHelloInfo{
			ServerName:        pqHost,
			SupportedVersions: []uint16{tls.VersionTLS13},
			SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP384AndSHA384},
			SupportedCurves:   []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384},
			CipherSuites:      tls13Suites,
		}},
		{"TLS 1.2, CurveP384 only", &tls.ClientHelloInfo{
			ServerName:        pqHost,
			SupportedVersions: []uint16{tls.VersionTLS12},
			SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP384AndSHA384, tls.ECDSAWithP256AndSHA256,
				tls.PSSWithSHA256, tls.PKCS1WithSHA256},
			SupportedCurves: []tls.CurveID{tls.CurveP384},
			CipherSuites:    []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		}},
		{"RSA only, TLS 1.2", rsaOnlyHello(pqHost)},
		{"TLS 1.3 without ecdsa_secp384r1_sha384", &tls.ClientHelloInfo{
			ServerName:        pqHost,
			SupportedVersions: []uint16{tls.VersionTLS13},
			SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256, tls.PKCS1WithSHA256},
			SupportedCurves:   []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256},
			CipherSuites:      tls13Suites,
		}},
		{"warmHello", warmHello(pqHost)},
	} {
		t.Run(row.name, func(t *testing.T) {
			key, want := pqHost+"+rsa", b.hostRSA
			if helloSupportsECDSA(row.hello) {
				key, want = pqHost, b.hostP256
			}
			if c := b.mirror.snapshot().certs[key]; c == nil || !c.Leaf.Equal(want) {
				t.Fatalf("mirror snapshot has no %s matching the seeded leaf", key)
			}
			// autocert itself, over the same cache, with the box's refusing
			// client: a cache miss would send a request, which the
			// transport refuses and counts, and the cleanup's zero-count
			// assertion would fail.
			m := &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: b.local, Client: b.acmeClient()}
			c, err := m.GetCertificate(row.hello)
			if err != nil {
				t.Fatalf("autocert: %v", err)
			}
			leaf, err := x509.ParseCertificate(c.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			if !leaf.Equal(want) {
				t.Fatalf("mirror picks %s (%s), autocert served %s", key, pqKeyName(want), pqKeyName(leaf))
			}
		})
	}
}
