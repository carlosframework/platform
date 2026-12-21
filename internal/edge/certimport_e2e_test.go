package edge

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// #1429, end to end across an issuer that is the imported name's home box
// (edge A, annie) and a second edge that does not route the name (edge B,
// betty), on one bucket, each wired as RunWithActivatorReady wires it: the
// import layer above the mirror over autocert, perHostCert captured below it.
//
// Import -> both edges serve it before the name points, the issuer refuses
// to order; the home box publishes it pointing -> the issuer allows it and
// the warm's order lands a CARLOS ECDSA certificate (validated through edge
// B); CARLOS's certificate then serves every client it suits while the RSA
// import still serves an RSA-only client; removal -> edge B stops serving the
// import after its next listing and its disk copy is gone.
func TestImportE2EServeBeforePointingThenCarlosThenRemoval(t *testing.T) {
	e2eQuietLogs(t)
	bucket := t.TempDir()
	fake := newFakeACME(t)
	importCA := newE2ECA(t)
	shared := release.NewDirStore(bucket)

	edgeB := newE2EEdge(t, bucket, false, fake.directoryURL(), "other.acct.apps.test")
	fake.validateAgainst(edgeB.serveHTTP(t))
	edgeA := newE2EEdge(t, bucket, true, fake.directoryURL(), importPrimary, importHost)
	edgeA.serveHTTP(t)

	// The home box's own edges file: the alias published early, not pointing
	// (what internal/host's writer does for an alias with a usable import).
	putJSON(t, shared, "control/edges/annie.json", ownFile(false))
	homesA, homesB := newHomeMap(shared, "annie"), newHomeMap(shared, "betty")
	refreshHomeMap(t, homesA)
	refreshHomeMap(t, homesB)
	edgeA.edge.homes.Store(homesA)
	edgeB.edge.homes.Store(homesB)

	// The import layer, as edge.go composes it.
	full := map[*e2eEdge]func(*tls.ClientHelloInfo) (*tls.Certificate, error){}
	perHost := map[*e2eEdge]func(*tls.ClientHelloInfo) (*tls.Certificate, error){}
	for _, b := range []*e2eEdge{edgeA, edgeB} {
		perHost[b] = b.getCert
		full[b] = b.mirror.wrapImported(b.getCert, b.edge.deploymentHost, nil, nil)
		b.tlsConfig.GetCertificate = full[b]
	}
	lnA, lnB := edgeA.serveTLS(t), edgeB.serveTLS(t)

	rsaImport := goodImport(t, importCA, importHost, true)
	importLeaf := leafOfImport(t, rsaImport)
	putBucket(t, shared, domains.ImportName(importHost), rsaImport)
	for _, b := range []*e2eEdge{edgeA, edgeB} {
		refreshMirror(t, b.mirror)
	}

	roots := x509.NewCertPool()
	roots.AddCert(fake.root)
	roots.AddCert(importCA.root)
	modern := func(ln net.Listener) (*x509.Certificate, error) {
		st, err := e2eDial(ln, importHost, roots)
		if err != nil {
			return nil, err
		}
		return st.PeerCertificates[0], nil
	}
	rsaOnly := func(ln net.Listener) (*x509.Certificate, error) {
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{ServerName: importHost, RootCAs: roots,
			MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
			CipherSuites: []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256}})
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0], nil
	}
	mustServe := func(t *testing.T, label string, dial func(net.Listener) (*x509.Certificate, error), ln net.Listener, want *x509.Certificate) {
		t.Helper()
		got, err := dial(ln)
		if err != nil {
			t.Fatalf("%s: handshake failed: %v", label, err)
		}
		if !got.Equal(want) {
			t.Fatalf("%s: served %q (issuer %q), want the other certificate", label, got.Subject.CommonName, got.Issuer.CommonName)
		}
	}

	t.Run("before pointing both edges serve the import and nothing orders", func(t *testing.T) {
		if edgeB.edge.Allowed(importHost) || !edgeB.edge.deploymentHost(importHost) {
			t.Fatal("test bug: edge B must know the name only from the home box's edges file")
		}
		mustServe(t, "B modern", modern, lnB, importLeaf)
		mustServe(t, "B RSA-only", rsaOnly, lnB, importLeaf)
		mustServe(t, "A modern", modern, lnA, importLeaf)
		mustServe(t, "A RSA-only", rsaOnly, lnA, importLeaf)
		if err := edgeA.edge.issuerHostPolicy()(context.Background(), importHost); !errors.Is(err, errImportNotPointing) {
			t.Fatalf("issuer HostPolicy before pointing = %v; want the refusal", err)
		}
		if accounts, orders := fake.counts(); accounts+orders != 0 {
			t.Fatalf("the CA saw %d accounts and %d orders before the name points", accounts, orders)
		}
	})

	t.Run("the disk copy is on the non-issuer, mode 0600", func(t *testing.T) {
		p := filepath.Join(localDir(t, edgeB), domains.ImportName(importHost))
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Fatalf("disk copy: %v, %v", fi, err)
		}
	})

	t.Run("an acme-tls/1 hello passes through", func(t *testing.T) {
		if c, _ := full[edgeB](alpnHello(importHost)); c != nil && bytes.Equal(c.Certificate[0], importLeaf.Raw) {
			t.Fatal("a tls-alpn-01 hello was served the import")
		}
	})

	// The DNS sweep stamps the alias pointing on the home box.
	putJSON(t, shared, "control/edges/annie.json", ownFile(true))
	refreshHomeMap(t, homesA)
	refreshHomeMap(t, homesB)

	var minted *tls.Certificate
	t.Run("after pointing the warm's order lands CARLOS's certificate", func(t *testing.T) {
		if err := edgeA.edge.issuerHostPolicy()(context.Background(), importHost); err != nil {
			t.Fatalf("issuer HostPolicy after pointing = %v; want allowed", err)
		}
		c, err := perHost[edgeA](ecdsaHello(importHost))
		if err != nil {
			t.Fatalf("the warm's order failed: %v", err)
		}
		fake.checkFaults(t)
		if c.Leaf == nil || c.Leaf.CheckSignatureFrom(fake.root) != nil {
			t.Fatal("the warm's call did not return CARLOS's own certificate")
		}
		minted = c
	})
	if minted == nil {
		t.FailNow()
	}
	for _, b := range []*e2eEdge{edgeA, edgeB} {
		refreshMirror(t, b.mirror)
	}

	t.Run("CARLOS preferred where it suits, the RSA import for RSA-only clients", func(t *testing.T) {
		mustServe(t, "B modern", modern, lnB, minted.Leaf)
		mustServe(t, "A modern", modern, lnA, minted.Leaf)
		mustServe(t, "B RSA-only", rsaOnly, lnB, importLeaf)
		mustServe(t, "A RSA-only", rsaOnly, lnA, importLeaf)
	})

	t.Run("removal stops serving after the next listing and removes the disk copy", func(t *testing.T) {
		if err := shared.Delete(context.Background(), certKey(domains.ImportName(importHost))); err != nil {
			t.Fatal(err)
		}
		refreshMirror(t, edgeB.mirror)
		if got, err := rsaOnly(lnB); err == nil && got.Equal(importLeaf) {
			t.Fatal("edge B still serves a removed import")
		}
		mustServe(t, "B modern", modern, lnB, minted.Leaf)
		if _, err := os.Lstat(filepath.Join(localDir(t, edgeB), domains.ImportName(importHost))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the disk copy survived the removal: %v", err)
		}
		_, wrote := edgeB.store.snapshot()
		if len(wrote) != 0 {
			t.Fatalf("the non-issuer wrote %v to the bucket", wrote)
		}
	})
}

// localDir is an e2e edge's local cert cache directory.
func localDir(t *testing.T, b *e2eEdge) string {
	t.Helper()
	d, ok := b.local.(autocert.DirCache)
	if !ok {
		t.Fatal("test bug: the e2e edge's local cache is a DirCache")
	}
	return string(d)
}
