package edge

// Imported certificates for custom domains (#1429; spec
// docs/superpowers/specs/2026-11-25-cert-import-1429-design.md). An operator
// imports a certificate and key for an attached name whose zone we do not
// control, so every edge can serve it before the name's DNS moves here. The
// console writes control/certs/<host>+import (domains.EncodeImport); this
// file is the edge's half:
//
//   - the mirror keeps every +import entry in its own snapshot map
//     (certSnapshot.imports), never in certs, so the ordinary serving layers
//     (certificate, localCertificate, autocert) can never hand one out;
//   - wrapImported serves an import, from mirror memory only, to a hello no
//     usable CARLOS certificate suits, for a deployment host;
//   - pruneLocalImports keeps this box's disk copies identical to the
//     bucket's listing (the edges-file writer reads them to publish early);
//   - importReconciler, on the issuer, deletes every import whose claim
//     binding no longer holds.
//
// The issuer's HostPolicy half (no order before some box publishes the name
// pointing) is in issuerHostPolicyAt.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// importEntry is one mirrored import: its binding and key pair (cert nil when
// the entry does not parse, binding then zero) and the ETag the mirror read
// it at ("" = unknown: a failed read carried an older copy forward).
type importEntry struct {
	binding domains.ImportBinding
	cert    *tls.Certificate
	etag    string
}

// importCacheName reports whether a cache name is an imported certificate's.
func importCacheName(name string) bool { return strings.HasSuffix(name, domains.ImportSuffix) }

// parseImportEntry parses one +import body for the snapshot. A body that does
// not parse is kept with a nil cert, so the issuer's reconcile can see it and
// remove it; the log line names the entry, never its bytes.
func parseImportEntry(name string, body []byte) importEntry {
	b, cert, err := domains.ParseImport(body)
	if err != nil {
		log.Printf("certsync: imported certificate entry %q does not parse — not served; the issuer's reconcile removes it", name)
		return importEntry{}
	}
	return importEntry{binding: b, cert: cert}
}

// usableImport returns the import that would serve host right now, or nil.
func (s *certSnapshot) usableImport(host string, now time.Time) *tls.Certificate {
	if s == nil || host == "" {
		return nil
	}
	e, ok := s.imports[domains.ImportName(host)]
	if !ok || !domains.ImportUsable(e.binding, e.cert, host, now) {
		return nil
	}
	return e.cert
}

// eligibleImport is the import the import layer may serve host from this
// one snapshot at now: a usable import (usableImport) for a deployment host
// (deployed). nil otherwise, and always nil when deployed is nil. Both the
// import layer (wrapImported) and the wildcard layer (through
// certMirror.importFor) decide with it, so they cannot disagree about which
// import is eligible. Nil-safe.
func (s *certSnapshot) eligibleImport(host string, now time.Time, deployed func(string) bool) *tls.Certificate {
	if deployed == nil {
		return nil
	}
	imp := s.usableImport(host, now)
	if imp == nil || !deployed(host) {
		return nil
	}
	return imp
}

// importLookup returns the import eligible for name at now, from one
// snapshot, or nil. The wildcard layer (wrapGetCertificateImports) calls it
// once per covered hello.
type importLookup func(name string, now time.Time) *tls.Certificate

// importFor is the wildcard layer's importLookup: each call takes ONE
// snapshot and returns eligibleImport from it, so the import a covered name
// is answered with comes from a single observation, never one snapshot for
// "is there an import" and another for "which one" (Astra branch R3 P1).
// A nil mirror returns nil: no import is ever eligible.
func (m *certMirror) importFor(deployed func(string) bool) importLookup {
	if m == nil {
		return nil
	}
	return func(name string, now time.Time) *tls.Certificate {
		return m.snapshot().eligibleImport(name, now, deployed)
	}
}

// holdsUsableImport reports whether the mirror's snapshot holds an import
// that would serve host right now. Nil-safe.
func (m *certMirror) holdsUsableImport(host string, now time.Time) bool {
	if m == nil {
		return false
	}
	return m.snapshot().usableImport(host, now) != nil
}

// wrapImported is the import layer of the handshake chain. edge.go puts it
// above the mirror's wrapGetCertificate and below the wildcard wrapper, and
// AFTER capturing perHostCert, so the cert warm (which calls perHostCert)
// never sees an import and keeps ordering CARLOS's own certificate.
//
// In order:
//
//   - a hello offering only acme-tls/1 goes to the inner chain: a
//     tls-alpn-01 validation must reach its token certificate;
//   - a name with no eligible import in this hello's one snapshot
//     (certSnapshot.eligibleImport: a usable import, for a deployment host,
//     meaning this box routes it or some box's edges file homes it exactly)
//     goes to the inner chain: every other name is served exactly as
//     before;
//   - a name a wildcard covers is answered by coveredCert (wildcardfit.go),
//     the one selection the wildcard layer uses too: the wildcard if the
//     hello accepts it, else exact's answer (snapshot then disk, <host> then
//     <host>+rsa), else the import if the hello accepts it, else the
//     wildcard. The answer is terminal (Astra branch R1 P1, R2 P1). The
//     wildcard layer above already answers every name it finds covered,
//     without coming here (Astra branch R3 P1), so this branch is only
//     reached when that layer found no wildcard a moment earlier;
//   - an uncovered name gets chooseCert's answer, over the mirror's CARLOS
//     entries (<host>, <host>+rsa) and the import, returned directly. The
//     inner chain is NOT consulted while a candidate suits, so no choice of
//     its own (helloSupportsECDSA, its RSA preference) can disagree with the
//     invariant chooseCert keeps (Astra spec R2 P1-4);
//   - only for an uncovered name, when chooseCert finds nothing the hello
//     supports, does the hello go to the inner chain, where the issuer's
//     HostPolicy refuses an imported name until some box publishes it
//     pointing.
//
// Because hellos for an imported name stop here, autocert does not arm the
// issuer's renewal timer for it from a handshake. The cert warm does: it
// calls perHostCert, below this layer, for every name in its set on every
// pass, and that call loads the cached certificate and re-arms the timer.
//
// Imports come from mirror memory only, never the local disk, so a box that
// restarts never resurrects a removed import from its disk; a running box
// stops serving one once a listing no longer returns it. deployed nil serves
// no import at all. wildcard is the wildcard certificate covering a name
// (wildcardManager.certFor), nil when there is no wildcard manager. exact is
// the exactFit coveredCert consults for a covered name; edgeServerTLSConfig
// passes the wildcard layer's own, exactFor(mirror, localCerts). exact nil
// is exactFor(m, nil): the snapshot's <host> and <host>+rsa, as before.
func (m *certMirror) wrapImported(inner func(*tls.ClientHelloInfo) (*tls.Certificate, error), deployed func(string) bool, wildcard func(string) *tls.Certificate, exact exactFit) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if exact == nil {
		exact = exactFor(m, nil)
	}
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto {
			return inner(hello)
		}
		name := serverName(hello.ServerName)
		now := time.Now()
		snap := m.snapshot()
		imp := snap.eligibleImport(name, now, deployed)
		if imp == nil {
			return inner(hello)
		}
		// Covered: the wildcard layer above answers every name it finds
		// covered itself (wrapGetCertificateImports), so a covered name gets
		// here only when that layer's check a moment earlier found no
		// wildcard. The answer is coveredCert's, the same one that layer
		// gives, and it is terminal: falling through would let autocert
		// order.
		if wildcard != nil {
			if wild := wildcard(name); wild != nil {
				return coveredCert(hello, name, now, wild, exact, imp), nil
			}
		}
		carlos := []*tls.Certificate{snap.certs[name], snap.certs[name+"+rsa"]}
		if c := chooseCert(hello, carlos, imp, now, name); c != nil {
			return c, nil
		}
		return inner(hello)
	}
}

// chooseCert picks the certificate for an imported name from its CARLOS
// entries (most preferred first; nil entries allowed) and its import.
//
// For a name with a usable import, the certificate returned is one the hello supports (hello.SupportsCertificate) whenever any usable candidate is; a supported CARLOS certificate is preferred over the import; nil only when no usable candidate is supported.
//
// Usable is: a leaf, in date at now, naming host. The caller has already
// checked the import's binding (domains.ImportUsable).
func chooseCert(hello *tls.ClientHelloInfo, carlos []*tls.Certificate, imported *tls.Certificate, now time.Time, host string) *tls.Certificate {
	for _, c := range carlos {
		if usableAt(c, host, now) && hello.SupportsCertificate(c) == nil {
			return c
		}
	}
	if usableAt(imported, host, now) && hello.SupportsCertificate(imported) == nil {
		return imported
	}
	return nil
}

// usableAt reports whether cert has a leaf that is in date at now and names
// host.
func usableAt(cert *tls.Certificate, host string, now time.Time) bool {
	return cert != nil && cert.Leaf != nil && !now.Before(cert.Leaf.NotBefore) &&
		now.Before(cert.Leaf.NotAfter) && cert.Leaf.VerifyHostname(host) == nil
}

// pruneLocalImports deletes every regular *+import file in this box's cert
// cache directory whose key the last SUCCESSFUL listing did not return
// (listed holds the listed cache names). A key that was listed but could not
// be read is in listed, so its disk copy stays; a failed listing never
// reaches here. Only a DirCache can be enumerated; any other cache is left
// alone. Under refreshMu.
func (m *certMirror) pruneLocalImports(listed map[string]bool) {
	dir, ok := m.local.(autocert.DirCache)
	if !ok {
		return
	}
	entries, err := os.ReadDir(string(dir))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("certsync: cannot read the local cert cache to remove withdrawn imports: %v", err)
		}
		return
	}
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	for _, ent := range entries {
		name := ent.Name()
		if !ent.Type().IsRegular() || !importCacheName(name) || listed[name] {
			continue
		}
		if err := os.Remove(filepath.Join(string(dir), name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("certsync: removing the withdrawn import %q from the local cert cache failed: %v — retried on the next listing", name, err)
			continue
		}
		delete(m.synced, name)
		log.Printf("certsync: removed the withdrawn import %q from the local cert cache", name)
	}
}

// reconcileLocalImport writes one import into the local cache by IDENTITY,
// whatever the expiry dates say. syncLocal calls it only for bytes this
// process has not yet reconciled (its synced memo: a new or changed bucket
// entry, or the first pass after a start), so it writes unconditionally and
// never reads the local entry at all: nothing here can follow a symlink or
// block on a FIFO someone left in the cache directory (Astra R3 P2-3).
//
// A local entry that is not a regular file is removed first (os.Remove
// takes the link or the FIFO itself, never its target), then the bucket's
// bytes are written through the cache's Put: autocert.DirCache writes a 0600
// temp file and renames it over the name. The one cost of not comparing is a
// rewrite of each import's unchanged file once per process start.
func (m *certMirror) reconcileLocalImport(ctx context.Context, name string, body []byte) error {
	if dir, ok := m.local.(autocert.DirCache); ok {
		p := filepath.Join(string(dir), name)
		if fi, err := os.Lstat(p); err == nil && !fi.Mode().IsRegular() {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove the non-regular %q: %w", name, err)
			}
		}
	}
	if err := m.local.Put(ctx, name, body); err != nil {
		return fmt.Errorf("write %q: %w", name, err)
	}
	return nil
}

// ---- the issuer's reconcile -------------------------------------------------

const (
	// importReconcileInterval is the reconcile's cadence: the longest an
	// import can outlive the claim acquisition it was made for.
	importReconcileInterval = time.Minute
	// importReconcileDeletesPerPass bounds one pass's deletes, attempts
	// included: a bug here removes at most this many before the log says so.
	importReconcileDeletesPerPass = 5
)

// importReconciler is the issuer's cleanup of imports (#1429). It decides
// and deletes nothing itself: every decision and every delete is
// domains.ReconcileImport's, which reads the entry's revision, then the
// claim, judges with domains.StaleImport (the binding does not parse or
// names another host, the leaf expired more than certSweepGrace ago, or the
// claim was read and is absent or does not match), and deletes only that
// revision. It is the one cleanup for every detach path, and the only expiry
// path for imports: the generic cert sweep skips them, because its delete is
// not conditional and an import can be replaced under the same key at any
// time.
//
// What this type adds is the cost bound. A ReconcileImport call is two GETs,
// so a pass does not make one per import every minute: the mirror's copy of
// each entry and one ClaimCache listing (made after that copy was read) are
// a PREFILTER, and ReconcileImport runs only for a name that view suggests
// is stale (StaleImport over the cached copies says so; a claim listed but
// not read counts as missing there). The cached view never deletes
// anything. Issuer only; at most
// importReconcileDeletesPerPass ReconcileImport calls a pass; nothing on a
// failed listing.
type importReconciler struct {
	store  release.Store
	issuer IssuerGate
	// claims is one listing of the deployment's claims, plus the ones it
	// listed but could not read (domains.ClaimCache.ListWithUnread).
	claims func(context.Context) ([]domains.Claim, []domains.UnreadClaim, error)
	// snapshot is the mirror's current snapshot: each import's bytes and the
	// ETag they were read at.
	snapshot func() *certSnapshot
	// now is the pass's clock (nil is time.Now; tests inject one).
	now func() time.Time

	mu sync.Mutex
	// removed is the mirror's ETag for each name this box deleted, so a
	// mirror that has not listed since does not spend another
	// ReconcileImport call on it.
	removed map[string]string
	// cursor is the last name a pass tried: the next pass starts after it.
	cursor  string
	lastLog time.Time
}

// newImportReconciler arms the reconcile on a box with a deployment store
// and a mirror. Its gate is STRICT: an edge with no issuer gate handed down
// (a hand-run `carlos edge` with a bucket) is ungated for serving but is not
// the deployment's issuer, and deletes nothing.
func (e *Edge) newImportReconciler(mirror *certMirror) *importReconciler {
	if e.staticStore == nil || mirror == nil {
		return nil
	}
	store := e.staticStore
	cc := &domains.ClaimCache{}
	return &importReconciler{
		store: store,
		issuer: func() (context.Context, bool) {
			if e.issuer == nil {
				return nil, false
			}
			return e.issuer()
		},
		claims: func(ctx context.Context) ([]domains.Claim, []domains.UnreadClaim, error) {
			return cc.ListWithUnread(ctx, store)
		},
		snapshot: mirror.snapshot,
		removed:  map[string]string{},
	}
}

func (r *importReconciler) run() {
	for {
		r.pass(context.Background())
		time.Sleep(importReconcileInterval)
	}
}

// pass is one reconcile: nothing unless this box is the issuer and the
// mirror holds an import, then one claims listing and at most
// importReconcileDeletesPerPass ReconcileImport calls.
func (r *importReconciler) pass(ctx context.Context) {
	held, ok := r.issuer()
	if !ok {
		return
	}
	// The cached view: the mirror's entries, then one claims listing.
	snap := r.snapshot()
	imports := snap.imports
	r.forget(imports)
	if len(imports) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(held, time.Minute)
	claims, _, err := r.claims(cctx)
	cancel()
	if err != nil {
		// A failed listing is not "no claims": nothing is looked at.
		r.logFailure("edge: import reconcile: reading the domain claims failed: %v — no import is removed until it reads again", err)
		return
	}
	byHost := make(map[string]*domains.Claim, len(claims))
	for i := range claims {
		byHost[claims[i].Host] = &claims[i]
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	// The prefilter. A claim the listing named but could not read is absent
	// from claims, so it is a suspect like a missing one: ReconcileImport
	// reads it afresh, and keeps the entry if that read fails as well.
	var suspects []string
	for name := range imports {
		host := strings.TrimSuffix(name, domains.ImportSuffix)
		if r.alreadyRemoved(name, imports[name].etag) {
			continue
		}
		if _, suspect := domains.StaleImport(host, snap.entries[name], byHost[host], false, now, certSweepGrace); suspect {
			suspects = append(suspects, name)
		}
	}
	slices.Sort(suspects)
	// Rotated through the sorted suspects from just after the last name the
	// previous pass tried, so names that keep failing (an unreadable claim, a
	// refused delete) cannot spend every pass's budget ahead of the rest.
	r.mu.Lock()
	start, _ := slices.BinarySearch(suspects, r.cursor+"\x00")
	r.mu.Unlock()
	for i := range min(len(suspects), importReconcileDeletesPerPass) {
		name := suspects[(start+i)%len(suspects)]
		host := strings.TrimSuffix(name, domains.ImportSuffix)
		r.mu.Lock()
		r.cursor = name
		r.mu.Unlock()
		dctx, cancel := context.WithTimeout(held, certPublishTimeout)
		deleted, reason, err := domains.ReconcileImport(dctx, r.store, host, now, certSweepGrace)
		cancel()
		if err != nil {
			// A failed read, a store that cannot delete conditionally, or a
			// store error: nothing was deleted; the next pass looks again.
			r.logFailure("edge: import reconcile: the import for %s was left in place: %v — retried next pass", host, err)
			continue
		}
		if !deleted {
			// The fresh read found it current, or it was replaced or removed
			// since: the next pass judges whatever is there then.
			continue
		}
		r.mu.Lock()
		r.removed[name] = imports[name].etag
		r.mu.Unlock()
		log.Printf("edge: import reconcile: removed the imported certificate for %s: %s", host, reason)
	}
}

func (r *importReconciler) alreadyRemoved(name, etag string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	was, ok := r.removed[name]
	return ok && was == etag
}

// forget drops the removed memo for names the mirror no longer holds.
func (r *importReconciler) forget(imports map[string]importEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name := range r.removed {
		if _, ok := imports[name]; !ok {
			delete(r.removed, name)
		}
	}
}

// logFailure says a failure at most hourly: it would otherwise repeat every
// minute for as long as the bucket or the condition holds.
func (r *importReconciler) logFailure(format string, args ...any) {
	r.mu.Lock()
	quiet := !r.lastLog.IsZero() && time.Since(r.lastLog) < time.Hour
	if !quiet {
		r.lastLog = time.Now()
	}
	r.mu.Unlock()
	if !quiet {
		log.Printf(format, args...)
	}
}
