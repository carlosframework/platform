package edge

import (
	"context"
	"crypto/tls"
	"log"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// edgeServerTLSConfig builds the edge's server TLS config and the autocert
// manager behind it: the handshake chain (autocert, the cert mirror, imports,
// the wildcard), plus the cert warm, the pre-issuer and the import reconciler
// it registers to start once the edge serves. Run calls it with the raw local
// cache (localCerts) beside the publishing one (certCache), and keeps m for
// its HTTP-01 handler.
//
// perHostClient, when non-nil, replaces autocert's default ACME client. Run
// passes nil; tests pass a client whose transport refuses every request at
// once and counts it, so a handshake there cannot start an order and each
// test asserts the count stayed zero.
func (e *Edge) edgeServerTLSConfig(certCache, localCerts autocert.Cache, mirror *certMirror, perHostClient *acme.Client) (*tls.Config, *autocert.Manager) {
	m := &autocert.Manager{
		Prompt: autocert.AcceptTOS,
		Cache:  certCache,
		// Registry membership AND the issuance gate — see issuerHostPolicy
		// (certsync.go) for why the gate cannot be relaxed for cached names,
		// and for why a transient double-holder is deliberately not fenced.
		HostPolicy: e.issuerHostPolicy(),
	}
	if perHostClient != nil {
		m.Client = perHostClient
	}
	tlsCfg := m.TLSConfig()
	// The handshake chain, built inside out: autocert, then the mirror (which
	// also carries the direct local-cache last resort behind it), then the
	// wildcard. See certMirror.wrapGetCertificate for why the mirror sits in
	// FRONT of autocert rather than behind it.
	getCert := tlsCfg.GetCertificate
	if mirror != nil {
		getCert = mirror.wrapGetCertificate(getCert)
	}
	// The per-host path, captured before the wildcard wrap goes on top of it:
	// this is what the cert warm below calls. Calling the WRAPPED chain would
	// let the wildcard answer for a covered name and order nothing.
	perHostCert := getCert
	// Imported certificates (#1429, certimport.go): above the mirror, below
	// the wildcard, and after perHostCert is captured, so the warm never
	// sees an import and still orders CARLOS's own certificate. Served only
	// to a hello no usable CARLOS certificate suits, for a deployment host.
	// wm is read by the import layer only once handshakes start, after the
	// wildcard manager below is built.
	var wm *wildcardManager
	// One exact lookup for both layers: a covered name is answered by
	// coveredCert (wildcardfit.go) whichever layer it reaches, over this
	// box's snapshot and the raw local handle, as every serving read does
	// (certMirror.local), never the publishing wrapper.
	exact := exactFor(mirror, localCerts)
	// The wildcard layer's import, one snapshot per covered hello and the
	// import layer's own eligibility rule (certSnapshot.eligibleImport).
	// nil with no mirror: no import is ever eligible.
	imports := mirror.importFor(e.deploymentHost)
	if mirror != nil {
		wildcardFor := func(name string) *tls.Certificate {
			if wm == nil {
				return nil
			}
			return wm.certFor(name)
		}
		getCert = mirror.wrapImported(getCert, e.deploymentHost, wildcardFor, exact)
	}
	// Wildcard certs (wildcard.go, ACME DNS-01): covered names — one label
	// under a per-account or configured parent — are served the wildcard;
	// everything else (custom domains, canary hosts, parents not yet
	// obtained) stays on autocert's per-host HTTP-01 above. nil = not
	// configured = exactly the pre-wildcard edge.
	// Timed from before the manager is built: deriving the parents reads
	// the registry (#1734 R10).
	endStep := e.preBind.step("wildcard certs from disk")
	if w := newWildcardFromEnv(e, certCache); w != nil {
		wm = w
		// A covered name never reaches the inner chain (the import layer,
		// the mirror, autocert) except in a tls-alpn-01 hello: this layer
		// answers it with coveredCert, the same exact lookup, and the import
		// eligible in one snapshot (Astra branch R3 P1). Uncovered names go
		// down as before.
		getCert = wrapGetCertificateImports(w, getCert, imports, exact)
		e.OnReload(w.refresh)
		attachWildcardToMirror(mirror, w)
		// A remote box's edges file landing (or leaving) can add or drop a
		// parent (#300): re-derive on the home map's poll, not the 12h tick.
		e.homes.Load().setHostsWake(w.refresh)
		w.refresh()
		// Every current parent's wildcard from this box's cache on disk,
		// before the bind (#1734): its run's first pass would load them
		// too, after the first handshakes. Ordering stays the loop's, once
		// the edge serves, behind the order gate.
		w.loadCachedParents()
		w.orders = e.orders
		e.OnServing(w.run)
		log.Printf("edge: wildcard certs on (static %v, apps domain %q, delegation zone %q)",
			demoWildcardDomains(os.Getenv), os.Getenv("PLATFORM_APPS_DOMAIN"), w.delegationZone)
	}
	endStep()
	// Cert warm (#299 stage 3, certwarm.go): the platform ORDERS and RENEWS
	// custom domains' certs instead of waiting for a visitor's handshake.
	//
	// It calls perHostCert — the chain as it stood BEFORE the wildcard wrap —
	// because the warm's set already excludes every wildcard-covered name,
	// and a wrapped call would be answered by the wildcard and order nothing.
	//
	// Armed only with a deployment store: an agent-less `carlos edge` is
	// ungated (issuerGate nil means yes), and would otherwise start placing
	// proactive ACME orders on a hobbyist's box.
	if e.staticStore != nil {
		appsDomain := strings.ToLower(strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN")))
		parents := func() []string { return nil }
		if wm != nil {
			parents = wm.currentParents
		}
		envIPs := splitDomains(os.Getenv("PLATFORM_EDGE_IPS"))
		store := e.staticStore
		edgeIPs := func() []string {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return edgesfile.EdgeIPs(ctx, store, envIPs, time.Now())
		}
		// The set, the DNS gate and the wakes are newIssuerWarm's
		// (certwarm.go). Like every loop here that reads the store, it
		// starts once the edge serves (#1734).
		warm := e.newIssuerWarm(appsDomain, parents, perHostCert, warmResolver, edgeIPs, store)
		e.OnServing(func() { e.orders.Wait(); warm.run() })
		log.Printf("edge: cert warm on (%s pass) — custom domains are ordered and renewed proactively, not on first handshake", warmInterval)
		// Certificates before DNS moves (precert.go, #1293): attached names
		// in the operator's CARLOS_DNS01_ZONES are issued over DNS-01 from
		// the claim, before they point here. nil = not configured.
		if p := e.newPreIssuerFromEnv(certCache, mirror, wm); p != nil {
			e.OnServing(func() { e.orders.Wait(); p.run() })
			log.Printf("edge: certificates before DNS moves on for %v (DNS-01, %s pass, issuer only)", p.scope.Zones, preIssueInterval)
		}
		// Imported certificates (#1429, certimport.go): the issuer removes
		// every import whose claim binding no longer holds.
		if r := e.newImportReconciler(mirror); r != nil {
			e.OnServing(func() { e.orders.Wait(); r.run() })
		}
	}
	tlsCfg.GetCertificate = getCert
	return tlsCfg, m
}
