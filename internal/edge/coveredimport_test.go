package edge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

// Astra branch R3 P1, Paul's R3 ruling 1: a covered name never reaches the
// inner chain except in a tls-alpn-01 hello. The import is withdrawn, or
// replaced by an expired copy, right after the wildcard layer has looked at
// it: the mirror publishes a new snapshot between that observation and
// anything below. The wildcard layer must still answer from what it saw,
// here the wildcard, and the inner chain (the import layer over a counting
// probe, standing in for the mirror and autocert) must see no call at all.
//
// The change is injected by wrapping the production importLookup
// (certMirror.importFor) in the test; production code has no seam.
func TestCoveredImportChangesMidHello(t *testing.T) {
	for _, change := range []string{"withdrawn", "expired"} {
		t.Run(change, func(t *testing.T) {
			f := newFitFixture(t)
			ca := &e2eCA{root: f.ca.root, key: f.ca.rootKey, pool: f.ca.rootPool()}
			key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			live := importPEMKey(t, ca, importBinding(fitHost), fitHost, key, now.Add(-time.Hour), now.Add(60*24*time.Hour))
			stale := importPEMKey(t, ca, importBinding(fitHost), fitHost, key, now.Add(-48*time.Hour), now.Add(-time.Hour))
			deployed := deployedOnly(fitHost)
			exact := exactFor(f.m, f.local)

			publish := func() {
				t.Helper()
				putBucket(t, f.s, domains.ImportName(fitHost), live)
				refreshMirror(t, f.m)
				if f.m.snapshot().usableImport(fitHost, time.Now()) == nil {
					t.Fatal("premise: the published import is not usable")
				}
			}
			// The snapshot change, made once per hello, right after the
			// wildcard layer's import observation.
			changes := 0
			mutate := func() {
				t.Helper()
				changes++
				switch change {
				case "withdrawn":
					if err := f.s.Delete(context.Background(), certKey(domains.ImportName(fitHost))); err != nil {
						t.Fatal(err)
					}
				case "expired":
					putBucket(t, f.s, domains.ImportName(fitHost), stale)
				}
				refreshMirror(t, f.m)
				if f.m.snapshot().usableImport(fitHost, time.Now()) != nil {
					t.Fatal("premise: the import is still usable after the change")
				}
			}

			probe := &innerProbe{}
			impLayer := f.m.wrapImported(probe.get, deployed, f.w.certFor, exact)
			chain := coveredImportSeamChain(f, impLayer, deployed, exact, mutate)

			for _, hc := range []struct {
				name  string
				hello func(string) *tls.ClientHelloInfo
			}{
				{"default", fitDefaultHello},
				{"modern", modernHello},
			} {
				publish()
				before := changes
				c, err := chain(hc.hello(fitHost))
				if changes != before+1 {
					t.Fatalf("%s: the snapshot changed %d times during the hello, want once", hc.name, changes-before)
				}
				if n := probe.count(); n != 0 {
					t.Fatalf("%s: the inner chain was reached %d times for a covered name, want 0", hc.name, n)
				}
				wantWildcard(t, f, hc.name, c, err)
			}
		})
	}
}

// coveredImportSeamChain is the wildcard layer over impLayer, wired as
// edgeServerTLSConfig wires it (certMirror.importFor and the shared exact
// lookup), with mutate run right after each import observation.
func coveredImportSeamChain(f *fitFixture, impLayer func(*tls.ClientHelloInfo) (*tls.Certificate, error), deployed func(string) bool, exact exactFit, mutate func()) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	imports := f.m.importFor(deployed)
	return wrapGetCertificateImports(f.w, impLayer, func(name string, now time.Time) *tls.Certificate {
		imp := imports(name, now)
		mutate()
		return imp
	}, exact)
}
