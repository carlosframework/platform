package edge

import (
	"crypto/tls"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
)

// exactFit returns an existing exact CARLOS certificate for name that is
// usable at now (usableAt) and that hello accepts (SupportsCertificate), or
// nil. It is the wildcard layer's answer for a hello the wildcard does not
// suit, such as a P-256-only client under a P-384 wildcard (pq-cert-keys
// spec §1). It never orders, never enters autocert, and remembers nothing.
type exactFit func(hello *tls.ClientHelloInfo, name string, now time.Time) *tls.Certificate

// exactFor builds the exactFit over the mirror's snapshot and this box's own
// cert cache. Either may be nil; both nil returns nil (no exact lookup).
//
// Candidates are checked lazily, in this order, stopping at the first fit:
// snapshot <host>, local <host>, snapshot <host>+rsa, local <host>+rsa. A
// local candidate is read straight from local.Get on every call, with no
// memo, so a certificate just written to disk is seen at once: the snapshot
// can hold an expired or superseded entry while disk holds its replacement.
//
// name must already be in canonical form (domains.NormalizeAliasHost leaves
// it unchanged): anything else reads nothing and returns nil, so a hello
// cannot steer the cache key. A name whose <host> or <host>+rsa key is a
// reserved cache name (accountKeyName, wildcardPEMName) also reads nothing:
// some of them pass as hostnames, and account keys and wildcard PEMs are
// not exact certificates (Astra branch R1 P2 #5).
func exactFor(m *certMirror, local autocert.Cache) exactFit {
	if m == nil && local == nil {
		return nil
	}
	return func(hello *tls.ClientHelloInfo, name string, now time.Time) *tls.Certificate {
		if h, ok := domains.NormalizeAliasHost(name); !ok || h != name {
			return nil
		}
		for _, key := range [2]string{name, name + "+rsa"} {
			if accountKeyName(key) || wildcardPEMName(key) {
				return nil
			}
		}
		fits := func(c *tls.Certificate) bool {
			return usableAt(c, name, now) && hello.SupportsCertificate(c) == nil
		}
		var snap *certSnapshot
		if m != nil {
			snap = m.snapshot()
		}
		for _, key := range [2]string{name, name + "+rsa"} {
			if snap != nil {
				if c := snap.certs[key]; fits(c) {
					return c
				}
			}
			if local != nil {
				raw, err := local.Get(helloContext(hello), key)
				if err != nil {
					continue
				}
				if c, err := parseCertEntry(raw); err == nil && fits(c) {
					return c
				}
			}
		}
		return nil
	}
}

// coveredCert is the one answer for a name a wildcard covers. Both the
// wildcard layer (wrapGetCertificateImports) and the import layer
// ((*certMirror).wrapImported) call it, so the two cannot disagree (Astra
// branch R2 P1). The invariant it keeps: a covered hello gets a certificate
// it accepts whenever one already exists on this box, and a covered name
// never reaches autocert from a handshake.
//
// In order, stopping at the first:
//
//   - wild, when it is usable at now for name and hello accepts it;
//   - exact's answer (exactFor: snapshot then disk, <host> then
//     <host>+rsa, read lazily, nothing remembered), when exact is non-nil;
//   - imp, when it is usable and hello accepts it (nil when the name has no
//     usable import);
//   - wild, whatever the hello thinks of it: nothing on the box suits this
//     hello, and the answer is still terminal.
//
// wild must be non-nil: the caller has already found the wildcard covering
// name. Nothing here orders, and the only reads are exactFor's, at most two
// local entries.
func coveredCert(hello *tls.ClientHelloInfo, name string, now time.Time, wild *tls.Certificate, exact exactFit, imp *tls.Certificate) *tls.Certificate {
	if usableAt(wild, name, now) && hello.SupportsCertificate(wild) == nil {
		return wild
	}
	if exact != nil {
		if fit := exact(hello, name, now); fit != nil {
			return fit
		}
	}
	if usableAt(imp, name, now) && hello.SupportsCertificate(imp) == nil {
		return imp
	}
	return wild
}
