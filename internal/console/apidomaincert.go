package console

// Imported certificates for custom domains (#1429, design
// docs/superpowers/specs/2026-11-25-cert-import-1429-design.md). A
// platform operator who already holds a valid certificate and key for an
// attached hostname imports them, so every edge serves the name before its
// DNS points here. The door validates everything before it writes, and
// writes only what it verified, re-encoded: a binding block that ties the
// import to this claim acquisition, the key as PKCS #8, the leaf and the
// intermediates Verify used. The operator's own bytes are never stored,
// logged, audited or echoed: every refusal is a fixed sentence
// (domaincert_copy.go).

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"golang.org/x/crypto/x509roots/fallback/bundle"
)

// certImportMaxBody caps the request: two PEM texts, a chain of at most
// five certificates and one key, fit in a fraction of it.
const certImportMaxBody = 64 << 10

// certImportMaxChain is the most CERTIFICATE blocks the certificate text
// may hold, leaf included.
const certImportMaxChain = 5

// certImportMinLife is how long the leaf must still have to run: an import
// that expires within the week is not worth a DNS move.
const certImportMinLife = 7 * 24 * time.Hour

// The refusals, one per check, so callers and tests branch with errors.Is.
var (
	errCertKeyMissing      = errors.New(certKeyMissing)
	errCertKeyEncrypted    = errors.New(certKeyEncrypted)
	errCertKeyExtra        = errors.New(certKeyExtra)
	errCertKeyUnreadable   = errors.New(certKeyUnreadable)
	errCertKeyAlgorithm    = errors.New(certKeyAlgorithm)
	errCertChainMissing    = errors.New(certChainMissing)
	errCertChainTooLong    = errors.New(certChainTooLong)
	errCertChainExtra      = errors.New(certChainExtra)
	errCertChainUnreadable = errors.New(certChainUnreadable)
	errCertKeyMismatch     = errors.New(certKeyMismatch)
	errCertLeafIsCA        = errors.New(certLeafIsCA)
	errCertNotYetValid     = errors.New(certNotYetValid)
	errCertExpiresSoon     = errors.New(certExpiresSoon)
	errCertWrongName       = errors.New(certWrongName)
	errCertWrongUsage      = errors.New(certWrongUsage)
	errCertChainExpired    = errors.New(certChainExpired)
	errCertNotTrusted      = errors.New(certNotTrusted)
	errCertWildcardOnly    = errors.New(certWildcardOnly)
)

// importRoots is the Mozilla root set from x509roots/fallback/bundle, not
// the console host's store: what a browser trusts is the bar, whatever the
// console's own machine happens to carry. Built once.
var importRoots = sync.OnceValue(func() *x509.CertPool {
	pool := x509.NewCertPool()
	for r := range bundle.Roots() {
		c, err := x509.ParseCertificate(r.Certificate)
		if err != nil {
			continue
		}
		pool.AddCertWithConstraint(c, r.Constraint)
	}
	return pool
})

// certImportRootPool is the door's root set: the server's test seam when
// set, else the public roots.
func (s *Server) certImportRootPool() *x509.CertPool {
	if s.certImportRoots != nil {
		return s.certImportRoots
	}
	return importRoots()
}

// importVerified is what validateImport proved and what the door stores.
type importVerified struct {
	leaf     *x509.Certificate
	pkcs8    []byte   // the key, re-encoded
	chain    [][]byte // leaf first, then the intermediates Verify used; never the root
	wildcard bool     // the host is covered only through a wildcard SAN
}

// validateImport runs every check of the spec's Validation section, in
// order, before anything is written. It returns one of the errCert*
// sentences and nothing else: no error carries input bytes.
func validateImport(host string, certPEM, keyPEM []byte, allowWildcard bool, roots *x509.CertPool, now time.Time) (importVerified, error) {
	key, err := parseImportKey(keyPEM)
	if err != nil {
		return importVerified{}, err
	}
	if err := checkKeyAlgorithm(key.Public()); err != nil {
		return importVerified{}, err
	}
	certs, err := parseImportChain(certPEM)
	if err != nil {
		return importVerified{}, err
	}
	leaf := certs[0]
	pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(key.Public()) {
		return importVerified{}, errCertKeyMismatch
	}
	if leaf.IsCA {
		return importVerified{}, errCertLeafIsCA
	}
	if now.Before(leaf.NotBefore) {
		return importVerified{}, errCertNotYetValid
	}
	if !leaf.NotAfter.After(now.Add(certImportMinLife)) {
		return importVerified{}, errCertExpiresSoon
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	chains, err := leaf.Verify(x509.VerifyOptions{
		DNSName: host, Intermediates: inter, Roots: roots, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		return importVerified{}, verifyRefusal(err)
	}
	// The shortest chain Verify found, minus its anchor. A chain of one is
	// the leaf as its own root: nothing a public authority issued.
	best := chains[0]
	for _, c := range chains[1:] {
		if len(c) < len(best) {
			best = c
		}
	}
	if len(best) < 2 {
		return importVerified{}, errCertNotTrusted
	}
	chain := make([][]byte, 0, len(best)-1)
	for _, c := range best[:len(best)-1] {
		chain = append(chain, c.Raw)
	}
	wildcard := !exactSAN(leaf, host)
	if wildcard && !allowWildcard {
		return importVerified{}, errCertWildcardOnly
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return importVerified{}, errCertKeyUnreadable
	}
	return importVerified{leaf: leaf, pkcs8: pkcs8, chain: chain, wildcard: wildcard}, nil
}

// parseImportKey reads the key text: exactly one unencrypted private key
// block (PKCS #8, PKCS #1 RSA or SEC 1 EC) and no other block. Text
// outside the blocks is ignored.
func parseImportKey(keyPEM []byte) (crypto.Signer, error) {
	var keys []*pem.Block
	others := 0
	for rest := keyPEM; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(b.Headers["Proc-Type"], "ENCRYPTED") {
			return nil, errCertKeyEncrypted
		}
		if strings.HasSuffix(b.Type, "PRIVATE KEY") {
			keys = append(keys, b)
		} else {
			others++
		}
	}
	if len(keys) == 0 {
		return nil, errCertKeyMissing
	}
	if len(keys) > 1 || others > 0 {
		return nil, errCertKeyExtra
	}
	var key any
	var err error
	switch keys[0].Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(keys[0].Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(keys[0].Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(keys[0].Bytes)
	default:
		return nil, errCertKeyUnreadable
	}
	if err != nil {
		return nil, errCertKeyUnreadable
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, errCertKeyAlgorithm
	}
	return signer, nil
}

// checkKeyAlgorithm admits RSA of 2048 to 4096 bits and ECDSA on P-256
// or P-384, the keys every edge's TLS stack serves well, and nothing else.
func checkKeyAlgorithm(pub crypto.PublicKey) error {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		if bits := k.N.BitLen(); bits >= 2048 && bits <= 4096 {
			return nil
		}
	case *ecdsa.PublicKey:
		if k.Curve == elliptic.P256() || k.Curve == elliptic.P384() {
			return nil
		}
	}
	return errCertKeyAlgorithm
}

// parseImportChain reads the certificate text: one to five CERTIFICATE
// blocks, leaf first, and no other block.
func parseImportChain(certPEM []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := certPEM
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" || len(b.Headers) != 0 {
			return nil, errCertChainExtra
		}
		if len(certs) == certImportMaxChain {
			return nil, errCertChainTooLong
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, errCertChainUnreadable
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errCertChainMissing
	}
	return certs, nil
}

// verifyRefusal maps a Verify failure to the sentence for its kind.
func verifyRefusal(err error) error {
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return errCertWrongName
	}
	var invalid x509.CertificateInvalidError
	if errors.As(err, &invalid) {
		switch invalid.Reason {
		case x509.IncompatibleUsage:
			return errCertWrongUsage
		case x509.Expired:
			return errCertChainExpired
		}
	}
	return errCertNotTrusted
}

// exactSAN reports whether a DNS SAN of leaf names host itself, not
// through a wildcard.
func exactSAN(leaf *x509.Certificate, host string) bool {
	for _, n := range leaf.DNSNames {
		if strings.EqualFold(strings.TrimSuffix(n, "."), host) {
			return true
		}
	}
	return false
}

// certSummary is what an answer, and the per-host read, say about an
// import: never key or certificate bytes.
type certSummary struct {
	Host     string `json:"host"`
	SHA256   string `json:"sha256"`
	Issuer   string `json:"issuer"`
	SANs     int    `json:"sans"`
	NotAfter string `json:"not_after"`
	Wildcard bool   `json:"wildcard"`
}

func summarizeCert(host string, leaf *x509.Certificate) certSummary {
	sum := sha256.Sum256(leaf.Raw)
	return certSummary{
		Host: host, SHA256: hex.EncodeToString(sum[:]), Issuer: leaf.Issuer.CommonName,
		SANs: len(leaf.DNSNames), NotAfter: leaf.NotAfter.UTC().Format(time.RFC3339),
		Wildcard: !exactSAN(leaf, host),
	}
}

// certDoorGate is gates 1 to 3 of both verbs: the domains family's gate,
// a platform operator, and a live exact claim this app holds. ok is false
// once it has answered.
func (s *Server) certDoorGate(w http.ResponseWriter, r *http.Request) (p Principal, acct *Account, app, host string, claim *domains.Claim, ctx context.Context, cancel context.CancelFunc, ok bool) {
	p, acct, app, ok = s.domainsGate(w, r)
	if !ok {
		return
	}
	ok = false
	if !s.principalPlatformOperator(p) {
		jsonError(w, http.StatusForbidden, certOperatorOnly)
		return
	}
	// Shape-checked before any key is built from it, as detach does: a
	// {host} arrives percent-decoded.
	host, valid := domains.NormalizeAliasHost(r.PathValue("host"))
	if !valid || strings.HasPrefix(host, "*.") {
		jsonError(w, http.StatusBadRequest, "invalid hostname")
		return
	}
	ctx, cancel = context.WithTimeout(r.Context(), instanceStoreTimeout)
	c, err := domains.GetClaim(ctx, s.cfg.Releases, host)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		cancel()
		log.Printf("console: domain cert %s/%s %s: claim: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, certReadFailed)
		return
	}
	// created_at is the acquisition stamp an import is bound to: a claim
	// without one cannot hold an import, and answers before validation.
	if err != nil || c == nil || c.Account != acct.Sqid || c.App != app || c.Pending || c.Instances ||
		strings.HasPrefix(c.Host, "*.") || c.CreatedAt == "" {
		cancel()
		jsonError(w, http.StatusNotFound, certNoSuchHost)
		return
	}
	return p, acct, app, host, c, ctx, cancel, true
}

// handleAPIDomainCertImport is PUT .../domains/{host}/cert.
func (s *Server) handleAPIDomainCertImport(w http.ResponseWriter, r *http.Request) {
	p, acct, app, host, _, ctx, cancel, ok := s.certDoorGate(w, r)
	if !ok {
		return
	}
	defer cancel()
	// A name a wildcard already covers is served the wildcard, so an import
	// for it would never be served (Fable R3 P3-5). Before the body is read.
	covered, err := s.certWildcardCovered(ctx, host)
	if err != nil {
		log.Printf("console: domain cert import %s/%s %s: wildcard parent: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, certReadFailed)
		return
	}
	if covered {
		jsonError(w, http.StatusConflict, certWildcardCovered)
		return
	}
	// The body is never logged, and no refusal below repeats any of it.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, certImportMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			jsonError(w, http.StatusRequestEntityTooLarge, certBodyTooLarge)
			return
		}
		jsonError(w, http.StatusBadRequest, certBodyUnreadable)
		return
	}
	var in struct {
		Cert          string `json:"cert"`
		Key           string `json:"key"`
		AllowWildcard bool   `json:"allow_wildcard"`
	}
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, certBodyUnreadable)
		return
	}
	v, err := validateImport(host, []byte(in.Cert), []byte(in.Key), in.AllowWildcard, s.certImportRootPool(), time.Now())
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The write, its claim check and its confirmation are WriteImport's
	// (internal/domains/certimport_invariant.go), the one writer: the
	// entry is bound to the claim it reads, not the one the gate read.
	_, err = domains.WriteImport(ctx, s.cfg.Releases, host, acct.Sqid, app, func(c domains.Claim) []byte {
		return domains.EncodeImport(domains.ImportBinding{
			Host: host, Account: acct.Sqid, App: app, ClaimCreated: c.CreatedAt,
		}, v.pkcs8, v.chain)
	})
	switch {
	case errors.Is(err, domains.ErrImportStoreUnsupported):
		log.Printf("console: domain cert import %s/%s %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, certStoreUnsupported)
		return
	case errors.Is(err, domains.ErrImportWithdrawFailed):
		// One line: the host and why, never the entry. The issuer's
		// reconcile deletes the entry once it reads the claim.
		log.Printf("console: domain cert import %s/%s %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusInternalServerError, certWithdrawFailed)
		return
	case errors.Is(err, domains.ErrImportNoClaim):
		jsonError(w, http.StatusNotFound, certNoSuchHost)
		return
	case err != nil:
		log.Printf("console: domain cert import %s/%s %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, certWriteFailed)
		return
	}
	sum := summarizeCert(host, v.leaf)
	detail := fmt.Sprintf(certAuditImport, host, sum.SHA256, sum.Issuer, sum.NotAfter)
	if in.AllowWildcard {
		detail += certAuditWildcard
	}
	s.audit(acct, app, auditActor(p, acct), "domain-cert-import", detail)
	writeJSON(w, http.StatusOK, sum)
}

// handleAPIDomainCertRemove is DELETE .../domains/{host}/cert. A missing
// import is 200 with removed false and no Activity row.
func (s *Server) handleAPIDomainCertRemove(w http.ResponseWriter, r *http.Request) {
	p, acct, app, host, _, ctx, cancel, ok := s.certDoorGate(w, r)
	if !ok {
		return
	}
	defer cancel()
	// RemoveImport (certimport_invariant.go) is the one operator delete:
	// it deletes only the revision it read, and only while account and
	// app still hold the claim.
	removed, _, cert, err := domains.RemoveImport(ctx, s.cfg.Releases, host, acct.Sqid, app)
	if errors.Is(err, domains.ErrImportNoClaim) {
		jsonError(w, http.StatusNotFound, certNoSuchHost)
		return
	}
	if err != nil {
		log.Printf("console: domain cert remove %s/%s %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, certRemoveFailed)
		return
	}
	if !removed {
		writeJSON(w, http.StatusOK, map[string]any{"host": host, "removed": false})
		return
	}
	detail := fmt.Sprintf(certAuditRemoveUnknown, host)
	if cert != nil && cert.Leaf != nil {
		sum := summarizeCert(host, cert.Leaf)
		detail = fmt.Sprintf(certAuditRemove, host, sum.SHA256, sum.Issuer, sum.NotAfter)
	}
	s.audit(acct, app, auditActor(p, acct), "domain-cert-remove", detail)
	writeJSON(w, http.StatusOK, map[string]any{"host": host, "removed": true})
}

// importedCertSummary is the per-host read's imported_cert: the import
// for c's host when one exists, parses and is bound to this very claim
// acquisition; nil otherwise, a read failure included (the read answers
// without it rather than failing).
func (s *Server) importedCertSummary(ctx context.Context, c domains.Claim) *certSummary {
	raw, _, err := s.cfg.Releases.Get(ctx, domains.ImportKey(c.Host))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: api domain get %s: imported cert: %v", c.Host, err)
		}
		return nil
	}
	b, pair, err := domains.ParseImport(raw)
	if err != nil || !b.Matches(c) {
		return nil
	}
	sum := summarizeCert(c.Host, pair.Leaf)
	return &sum
}

// certWildcardCovered reports whether a wildcard the console knows of
// covers host, the edge's rule (wildcard.go certFor): host is exactly one
// label under a parent. The parents the console can see are a claim on the
// parent with Wildcard set, and every name under the apps domain (account
// namespaces, whose wildcards the edge derives). Static wildcard domains
// are the edge's own environment and are not seen here.
func (s *Server) certWildcardCovered(ctx context.Context, host string) (bool, error) {
	if apps := strings.ToLower(strings.TrimSuffix(s.cfg.AppsDomain, ".")); apps != "" &&
		(host == apps || strings.HasSuffix(host, "."+apps)) {
		return true, nil
	}
	_, parent, ok := strings.Cut(host, ".")
	if !ok || !strings.Contains(parent, ".") {
		return false, nil
	}
	c, err := domains.GetClaim(ctx, s.cfg.Releases, parent)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return c.Wildcard, nil
}
