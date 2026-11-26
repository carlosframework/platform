package domains

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"time"
)

// Imported certificates (#1429). An operator imports a certificate and key
// for an attached custom domain so every edge can serve it before the
// name's DNS points at the deployment. The entry lives at
// control/certs/<host>+import, beside the issuer's own entries, under a
// name autocert never reads and the backfill never republishes.
//
// The entry is the console's re-encoding of what it verified, in this
// order: one binding block, the private key as PKCS#8, then the leaf and
// the intermediates. tls.X509KeyPair skips the binding block, so the
// entry parses like any autocert entry.

// ImportSuffix is the cache-name suffix of an imported certificate.
const ImportSuffix = "+import"

// importBindingType is the PEM type of the binding block. It must not end
// in " PRIVATE KEY", or tls.X509KeyPair would take it for the key.
const importBindingType = "CARLOS IMPORT BINDING"

// ImportName is host's imported-certificate cache name.
func ImportName(host string) string { return host + ImportSuffix }

// ImportHost returns the host an imported-certificate cache name is for.
func ImportHost(name string) (string, bool) {
	host, ok := strings.CutSuffix(name, ImportSuffix)
	if !ok || !validHostShape(host) {
		return "", false
	}
	return host, true
}

// ImportBinding ties an import to the claim acquisition that authorized
// it: the claim's host, account, app and created_at. A detach and
// re-attach changes ClaimCreated, so an import never outlives the claim it
// was made for.
type ImportBinding struct {
	Host         string
	Account      string
	App          string
	ClaimCreated string
}

// Matches reports whether c is the claim acquisition b was made for, and
// still a claim an import may be bound to (claimHoldsImports,
// certimport_invariant.go): exact, proven, not a catch-all, not
// quarantined.
func (b ImportBinding) Matches(c Claim) bool {
	return c.Host == b.Host && c.Account == b.Account && c.App == b.App &&
		c.CreatedAt == b.ClaimCreated && b.ClaimCreated != "" && claimHoldsImports(c)
}

// EncodeImport builds an import entry from a binding, a PKCS#8 key DER and
// the chain's DERs (leaf first).
func EncodeImport(b ImportBinding, pkcs8 []byte, chain [][]byte) []byte {
	var buf bytes.Buffer
	_ = pem.Encode(&buf, &pem.Block{Type: importBindingType, Headers: map[string]string{
		"Host": b.Host, "Account": b.Account, "App": b.App, "Claim-Created": b.ClaimCreated,
	}})
	_ = pem.Encode(&buf, &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	for _, der := range chain {
		_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	return buf.Bytes()
}

// ErrImportEntry is ParseImport's one error. It never carries entry bytes.
var ErrImportEntry = errors.New("imported certificate entry does not parse")

// ParseImport reads an import entry: the binding (the first block, which
// must be the binding block, with every header present) and the key pair.
// The leaf is parsed into cert.Leaf.
func ParseImport(raw []byte) (ImportBinding, *tls.Certificate, error) {
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != importBindingType {
		return ImportBinding{}, nil, ErrImportEntry
	}
	b := ImportBinding{
		Host: block.Headers["Host"], Account: block.Headers["Account"],
		App: block.Headers["App"], ClaimCreated: block.Headers["Claim-Created"],
	}
	if b.Host == "" || b.Account == "" || b.App == "" || b.ClaimCreated == "" {
		return ImportBinding{}, nil, ErrImportEntry
	}
	pair, err := tls.X509KeyPair(raw, raw)
	if err != nil || len(pair.Certificate) == 0 {
		return ImportBinding{}, nil, ErrImportEntry
	}
	if pair.Leaf == nil {
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return ImportBinding{}, nil, ErrImportEntry
		}
		pair.Leaf = leaf
	}
	return b, &pair, nil
}

// ImportUsable reports whether an import entry would serve host right now:
// its binding names host, its key matches, its leaf names host and is in
// date.
func ImportUsable(b ImportBinding, cert *tls.Certificate, host string, now time.Time) bool {
	if cert == nil || cert.Leaf == nil || b.Host != host {
		return false
	}
	leaf := cert.Leaf
	return !now.Before(leaf.NotBefore) && now.Before(leaf.NotAfter) && leaf.VerifyHostname(host) == nil
}

// UsableImportedCert reports whether acmeDir holds an imported certificate
// for host, bound to account, that would serve right now. It is
// ReadImportedCert's one read with the account checked on the binding it
// returned: the edges-file writer's readiness test for publishing an alias
// before its DNS points here (#1429), the import counterpart of
// UsablePerHostCert.
func UsableImportedCert(acmeDir, host, account string, now time.Time) bool {
	b, _, ok := ReadImportedCert(acmeDir, host, now)
	return ok && account != "" && b.Account == account
}
