package domains

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"os"
	"path/filepath"
	"time"
)

// maxCertEntry bounds one cache entry read: a key and a chain are a few KB.
const maxCertEntry = 64 << 10

// UsablePerHostCert reports whether acmeDir holds a per-host certificate
// entry for host that would serve right now: a regular file (a symlink is
// not followed) named exactly host, whose private key matches its leaf, whose
// leaf names host and is inside its validity window. It is the readiness test
// for publishing an alias before its DNS points here (#1293): unlike the
// cert_expires_at stamp (hostCertExpiry), which reads the first certificate
// in a file by name, this proves the material is usable for the name.
//
// Read in the same place, and by the same process, as hostCertExpiry's
// existing read of this directory; host must already have a hostname's
// shape, so it names one file directly under acmeDir and nothing else.
func UsablePerHostCert(acmeDir, host string, now time.Time) bool {
	_, leaf := readPerHostCert(acmeDir, host)
	return leaf != nil && servesNow(leaf, host, now)
}

// ExactHostCert returns the cache entry for host, the private key and then
// the chain in PEM, when it would serve right now (UsablePerHostCert) AND
// its certificate names host and nothing else. It is the test for handing the
// material to the app that owns host (the tls-cert grant): a certificate that
// also covered a sibling, or a wildcard, would give that app the sibling's
// key. Nil means there is no such entry.
func ExactHostCert(acmeDir, host string, now time.Time) []byte {
	raw, leaf := readPerHostCert(acmeDir, host)
	if leaf == nil || !servesNow(leaf, host, now) {
		return nil
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != host ||
		len(leaf.IPAddresses)+len(leaf.EmailAddresses)+len(leaf.URIs) != 0 {
		return nil
	}
	return raw
}

func servesNow(leaf *x509.Certificate, host string, now time.Time) bool {
	return !now.Before(leaf.NotBefore) && now.Before(leaf.NotAfter) && leaf.VerifyHostname(host) == nil
}

// readPerHostCert reads the entry named exactly host and returns its bytes
// and leaf, or a nil leaf when there is no entry, it is not a regular file,
// or its key does not match its certificate.
func readPerHostCert(acmeDir, host string) ([]byte, *x509.Certificate) {
	if acmeDir == "" || !validHostShape(host) {
		return nil, nil
	}
	p := filepath.Join(acmeDir, host)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxCertEntry {
		return nil, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxCertEntry))
	if err != nil {
		return nil, nil
	}
	pair, err := tls.X509KeyPair(raw, raw)
	if err != nil || len(pair.Certificate) == 0 {
		return nil, nil
	}
	leaf := pair.Leaf
	if leaf == nil {
		if leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return nil, nil
		}
	}
	return raw, leaf
}
